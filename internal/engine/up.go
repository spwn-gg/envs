package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/hooks"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/ports"
	"github.com/spwn-gg/envs/internal/probe"
	"github.com/spwn-gg/envs/internal/registry"
)

// maxRestarts is how many times an on-failure service is restarted before the env is degraded (spec).
const maxRestarts = 3

// Session is an env brought up by this process. The foreground CLI calls Supervise on it; later the daemon does.
type Session struct {
	e    *Engine
	spec *config.Spec
	wc   *worldContext
	log  io.Writer

	mu      sync.Mutex
	env     *registry.Env
	started []string // service names in start order
	svcs    map[string]drivers.Service
}

// Env returns a copy of the env record.
func (s *Session) Env() registry.Env {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *cloneEnv(s.env)
}

// URLs returns the env's preview URLs by route.
func (s *Session) URLs() map[string]string { return urls(s.spec, s.env, s.e) }

// CheckSupported reports the first spec feature this build cannot run (PRD 002 FR-22), naming its requirement.
func CheckSupported(spec *config.Spec, profile string) error {
	if profile != "" {
		return fmt.Errorf("--profile: %w (arrives with R22)", ErrUnsupported)
	}
	for _, name := range spec.ServiceNames() {
		switch spec.Services[name].Driver {
		case config.DriverContainer:
			return fmt.Errorf("services.%s: container services %w (arrive with R16)", name, ErrUnsupported)
		case config.DriverCompose:
			return fmt.Errorf("services.%s: compose services %w (arrive with R4)", name, ErrUnsupported)
		}
	}
	if len(spec.Data) > 0 {
		return fmt.Errorf("data entries %w (arrive with R5)", ErrUnsupported)
	}
	for _, point := range config.HookPoints {
		for _, h := range spec.Hooks[point] {
			if h.In != "" {
				return fmt.Errorf("hooks.%s %q: running a hook inside a service %w (arrives with R16)", point, h.Name, ErrUnsupported)
			}
		}
	}
	if (len(spec.Secrets.Refs) > 0 || len(spec.Secrets.Generate) > 0) && spec.Secrets.Provider != "env" {
		return fmt.Errorf("secrets provider %q %w (arrives with R20)", spec.Secrets.Provider, ErrUnsupported)
	}
	return nil
}

// Up creates or resumes the env for opts.Spec.Root and brings it to running. On failure the env is left failed with
// its logs, nothing is torn down, and the returned error is a *StepError where a step failed.
func (e *Engine) Up(ctx context.Context, opts UpOptions) (*Session, error) {
	spec := opts.Spec
	if spec == nil {
		return nil, errors.New("up: no spec")
	}
	if err := CheckSupported(spec, opts.Profile); err != nil {
		return nil, err
	}
	env, err := e.allocate(ctx, spec)
	if err != nil {
		return nil, err
	}
	s := &Session{e: e, spec: spec, log: opts.Log, env: env, svcs: map[string]drivers.Service{}}
	logf(s.log, "env %s (%s) ports %d-%d", env.ID, env.Slug, env.PortBase, env.PortBase+env.PortCount-1)

	if err := s.bringUp(ctx, opts.Caller); err != nil {
		if ctx.Err() != nil {
			// Interrupted (PRD 002 edge case): stop what started and leave the env stopped, not failed.
			_ = s.Stop(context.Background())
			return s, ctx.Err()
		}
		s.fail(err)
		return s, err
	}
	return s, nil
}

// allocate finds or creates the env record for the worktree under the machine-wide lock and claims it for Self.
func (e *Engine) allocate(ctx context.Context, spec *config.Spec) (*registry.Env, error) {
	release, err := e.deps.Store.Lock(ctx)
	if err != nil {
		return nil, fmt.Errorf("locking registry: %w", err)
	}
	defer release()

	all, err := e.deps.Store.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading registry: %w", err)
	}
	var env *registry.Env
	id, err := e.deps.Store.ByWorktree(ctx, spec.Root)
	if err != nil {
		return nil, fmt.Errorf("reading worktree index: %w", err)
	}
	if id != "" {
		for _, x := range all {
			if x.ID == id {
				env = x
			}
		}
	}
	now := e.deps.Clock.Now()
	if env != nil && env.Owner != nil && env.Owner.PID != e.deps.Self.PID {
		alive, _ := osproc.Alive(ctx, osproc.Identity{PID: env.Owner.PID, StartTime: env.Owner.StartTime})
		if alive {
			return nil, fmt.Errorf("env %s is already up (pid %d): %w", env.Slug, env.Owner.PID, ErrAlreadyUp)
		}
	}
	if env == nil {
		slugTaken := map[string]bool{}
		for _, x := range all {
			slugTaken[x.Slug] = true
		}
		env = &registry.Env{
			ID:        registry.NewID(now),
			Slug:      registry.NewSlug(func(s string) bool { return slugTaken[s] }),
			Project:   spec.Name,
			Worktree:  spec.Root,
			Services:  map[string]registry.ServiceRecord{},
			CreatedAt: now,
		}
	}

	var taken []ports.Block
	for _, x := range all {
		if x.ID != env.ID && x.PortCount > 0 {
			taken = append(taken, ports.Block{Base: x.PortBase, Size: x.PortCount})
		}
	}
	alloc := ports.New(e.deps.PortRange, spec.BlockSize())
	if e.deps.PortProbe != nil {
		alloc.Probe = e.deps.PortProbe
	}
	prefer := ports.Block{Base: env.PortBase, Size: env.PortCount}
	if prefer.Size != spec.BlockSize() {
		prefer = ports.Block{}
	}
	// Ports the env itself still holds would fail the bind test; they are free once its services are gone.
	block, err := alloc.Allocate(ctx, env.ID, prefer, taken)
	if err != nil {
		return nil, fmt.Errorf("allocating ports: %w", err)
	}
	env.PortBase, env.PortCount = block.Base, block.Size
	env.Ports = map[string]int{}
	for _, p := range spec.Ports {
		env.Ports[p.Name] = block.Port(p.Offset)
	}
	env.Project = spec.Name
	env.State = registry.StateAllocating
	env.Failure = ""
	self := e.deps.Self
	env.Owner = &self
	env.UpdatedAt = now
	if env.Services == nil {
		env.Services = map[string]registry.ServiceRecord{}
	}
	if err := e.deps.Store.Put(ctx, env); err != nil {
		return nil, fmt.Errorf("writing env record: %w", err)
	}
	if err := e.deps.Store.Index(ctx, spec.Root, env.ID); err != nil {
		return nil, fmt.Errorf("indexing worktree: %w", err)
	}
	return env, nil
}

func (s *Session) bringUp(ctx context.Context, caller Caller) error {
	spec := s.spec
	if err := prepareStateDir(spec.Root); err != nil {
		return &StepError{Step: "allocate", Err: err}
	}
	wc, err := s.e.newWorldContext(ctx, spec, s.env, caller)
	if err != nil {
		return &StepError{Step: "allocate", Err: err}
	}
	s.wc = wc
	if err := wc.writeContextFile(); err != nil {
		return &StepError{Step: "allocate", Err: err}
	}

	s.setState(ctx, registry.StateCreating)
	if err := s.runHooks(ctx, config.HookCreate); err != nil {
		return err
	}
	if err := s.startStage(ctx, config.StageInfra); err != nil {
		return err
	}
	s.setState(ctx, registry.StateProvisioning)
	if err := s.runHooks(ctx, config.HookProvision); err != nil {
		return err
	}
	s.setState(ctx, registry.StateStarting)
	if err := s.startStage(ctx, config.StageApp); err != nil {
		return err
	}
	if err := s.runHooks(ctx, config.HookReady); err != nil {
		return err
	}
	s.setState(ctx, registry.StateRunning)
	logf(s.log, "ready    %s running", s.env.Slug)
	return nil
}

func (s *Session) setState(ctx context.Context, st registry.State) {
	s.mu.Lock()
	s.env.State = st
	s.env.UpdatedAt = s.e.deps.Clock.Now()
	cp := cloneEnv(s.env)
	s.mu.Unlock()
	if err := s.e.deps.Store.Put(ctx, cp); err != nil {
		logf(s.log, "warning: writing env record: %v", err)
	}
}

func (s *Session) fail(err error) {
	s.mu.Lock()
	s.env.State = registry.StateFailed
	s.env.Failure = err.Error()
	s.env.UpdatedAt = s.e.deps.Clock.Now()
	cp := cloneEnv(s.env)
	s.mu.Unlock()
	// The record must be written even when ctx is cancelled.
	if perr := s.e.deps.Store.Put(context.Background(), cp); perr != nil {
		logf(s.log, "warning: writing env record: %v", perr)
	}
}

// runHooks runs every hook at point with rendered fields and the env's environment.
func (s *Session) runHooks(ctx context.Context, point config.HookPoint) error {
	list, err := s.e.renderHooks(s.spec, s.wc, point)
	if err != nil {
		return &StepError{Step: string(point), Err: err}
	}
	if len(list) == 0 {
		return nil
	}
	return s.e.execHooks(ctx, s.spec, s.wc, point, list, s.log)
}

func (e *Engine) renderHooks(spec *config.Spec, wc *worldContext, point config.HookPoint) ([]hooks.Hook, error) {
	var out []hooks.Hook
	for _, h := range spec.Hooks[point] {
		if h.Disabled {
			continue
		}
		run, err := wc.render(h.Run, h.Secrets)
		if err != nil {
			return nil, fmt.Errorf("hook %q run: %w", h.Name, err)
		}
		cwd, err := wc.render(h.Cwd, false)
		if err != nil {
			return nil, fmt.Errorf("hook %q cwd: %w", h.Name, err)
		}
		if cwd != "" && !filepath.IsAbs(cwd) {
			cwd = filepath.Join(spec.Root, cwd)
		}
		var extra []string
		for _, k := range sortedKeys(h.Env) {
			v, err := wc.render(h.Env[k], h.Secrets)
			if err != nil {
				return nil, fmt.Errorf("hook %q env.%s: %w", h.Name, k, err)
			}
			extra = append(extra, k+"="+v)
		}
		if h.Secrets {
			for _, k := range sortedKeys(wc.secrets) {
				extra = append(extra, k+"="+wc.secrets[k])
			}
		}
		out = append(out, hooks.Hook{
			Name: h.Name, Run: run, Dir: cwd, Env: extra, Inputs: h.Inputs,
			Timeout: h.Timeout, OnFail: hooks.OnFail(h.OnFail), Secrets: h.Secrets,
		})
	}
	return out, nil
}

func (e *Engine) execHooks(ctx context.Context, spec *config.Spec, wc *worldContext, point config.HookPoint, list []hooks.Hook, logw io.Writer) error {
	hookLog, err := os.OpenFile(filepath.Join(stateDir(spec.Root), "logs", "hooks.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return &StepError{Step: string(point), Err: err}
	}
	defer hookLog.Close()
	var w io.Writer = hookLog
	if logw != nil {
		w = io.MultiWriter(hookLog, logw)
	}
	_, err = e.deps.Hooks.Run(ctx, list, hooks.Options{
		Env: wc.base, Shell: spec.Shell, Worktree: spec.Root,
		HashDir: filepath.Join(stateDir(spec.Root), "hooks"), Phase: string(point), Log: w,
		Report: func(r hooks.Result) {
			switch {
			case r.Skipped:
				logf(logw, "%-9s%s skipped (inputs unchanged)", point, r.Name)
			case r.Warned:
				logf(logw, "%-9s%s failed with exit %d (on_fail = warn, continuing)", point, r.Name, r.ExitCode)
			case r.ExitCode == 0:
				logf(logw, "%-9s%s done in %s", point, r.Name, r.Duration.Round(time.Millisecond))
			}
		},
	})
	if err != nil {
		var he *hooks.Error
		if errors.As(err, &he) {
			return &StepError{Step: string(point) + " hook " + strconv.Quote(he.Hook), Err: err, Tail: he.Tail}
		}
		return &StepError{Step: string(point), Err: err}
	}
	return nil
}

// startStage starts every process service in stage, honouring depends_on, and waits for readiness. Services whose
// dependencies are ready start together.
func (s *Session) startStage(ctx context.Context, stage config.Stage) error {
	pending := map[string]*config.Service{}
	for _, name := range s.spec.ServiceNames() {
		svc := s.spec.Services[name]
		if svc.Stage == stage && svc.Driver == config.DriverProcess {
			pending[name] = svc
		}
	}
	ready := map[string]bool{}
	for name, svc := range s.spec.Services {
		if svc.Stage != stage || svc.Driver == config.DriverExternal {
			ready[name] = true // earlier stages are ready by now; external services are never started
		}
	}
	for len(pending) > 0 {
		var batch []*config.Service
		for _, name := range sortedKeys(pending) {
			svc := pending[name]
			ok := true
			for _, dep := range svc.DependsOn {
				if !ready[dep] {
					ok = false
				}
			}
			if ok {
				batch = append(batch, svc)
			}
		}
		if len(batch) == 0 {
			return &StepError{Step: "start " + string(stage), Err: errors.New("depends_on cycle")}
		}
		errs := make([]error, len(batch))
		var wg sync.WaitGroup
		for i, svc := range batch {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = s.startService(ctx, svc)
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return err
			}
		}
		for _, svc := range batch {
			ready[svc.Name] = true
			delete(pending, svc.Name)
		}
	}
	return nil
}

// buildService renders a process service into a driver service.
func (s *Session) buildService(svc *config.Service) (drivers.Service, error) {
	run, err := s.wc.render(svc.Run, svc.Secrets)
	if err != nil {
		return drivers.Service{}, fmt.Errorf("run: %w", err)
	}
	cwd, err := s.wc.render(svc.Cwd, false)
	if err != nil {
		return drivers.Service{}, fmt.Errorf("cwd: %w", err)
	}
	if cwd != "" && !filepath.IsAbs(cwd) {
		cwd = filepath.Join(s.spec.Root, cwd)
	}
	environ, err := s.wc.environ(svc.Env, svc.Secrets)
	if err != nil {
		return drivers.Service{}, err
	}
	argv := append(append([]string(nil), s.spec.Shell...), run)
	return drivers.Service{
		Name: svc.Name, EnvID: s.env.ID, Run: argv, Dir: cwd, Env: environ, Ports: s.env.Ports,
		LogPath:    filepath.Join(stateDir(s.spec.Root), "logs", svc.Name+".log"),
		StopSignal: svc.StopSignal, StopTimeout: svc.StopTimeout,
	}, nil
}

func (s *Session) startService(ctx context.Context, svc *config.Service) error {
	step := "start " + svc.Name
	ds, err := s.buildService(svc)
	if err != nil {
		return &StepError{Step: step, Err: err}
	}
	// Adopted-but-alive leftovers from a crashed run would hold the ports; stop them first.
	s.mu.Lock()
	prev, had := s.env.Services[svc.Name]
	s.mu.Unlock()
	if had && prev.PGID > 0 {
		old := ds
		old.ID = osproc.Identity{PID: prev.PID, PGID: prev.PGID, StartTime: prev.StartTime}
		if alive, _ := osproc.Alive(ctx, old.ID); alive {
			_ = s.e.deps.Process.Stop(ctx, old)
		}
	}
	offset := fileSize(ds.LogPath)
	begin := time.Now()
	st, err := s.e.deps.Process.Start(ctx, ds)
	if err != nil {
		return &StepError{Step: step, Err: err}
	}
	ds.ID = osproc.Identity{PID: st.PID, PGID: st.PGID, StartTime: st.StartTime}
	s.mu.Lock()
	s.svcs[svc.Name] = ds
	s.started = append(s.started, svc.Name)
	rec := s.env.Services[svc.Name]
	rec.PID, rec.PGID, rec.StartTime, rec.State, rec.Ready = st.PID, st.PGID, st.StartTime, string(drivers.ServiceStarting), false
	s.env.Services[svc.Name] = rec
	s.mu.Unlock()

	if err := s.waitReady(ctx, svc, ds, offset); err != nil {
		return &StepError{Step: step, Err: err, Tail: tailFile(ds.LogPath, 20)}
	}
	s.mu.Lock()
	rec = s.env.Services[svc.Name]
	rec.State, rec.Ready = string(drivers.ServiceRunning), true
	s.env.Services[svc.Name] = rec
	cp := cloneEnv(s.env)
	s.mu.Unlock()
	_ = s.e.deps.Store.Put(ctx, cp)
	logf(s.log, "start    %s ready in %s", svc.Name, time.Since(begin).Round(100*time.Millisecond))
	return nil
}

// waitReady runs every readiness check of svc concurrently and fails fast if the process exits first.
func (s *Session) waitReady(ctx context.Context, svc *config.Service, ds drivers.Service, logOffset int64) error {
	if svc.Ready == nil {
		return nil
	}
	checks, err := s.readyChecks(svc, ds, logOffset)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	exited := make(chan int, 1)
	go func() {
		code, err := s.e.deps.Process.Wait(cctx, ds)
		if err == nil {
			exited <- code
		}
	}()
	errs := make(chan error, len(checks))
	for _, c := range checks {
		go func() { errs <- probe.Wait(cctx, c) }()
	}
	for range checks {
		select {
		case err := <-errs:
			if err != nil {
				return err
			}
		case code := <-exited:
			return fmt.Errorf("exited with code %d before it was ready", code)
		}
	}
	return nil
}

func (s *Session) readyChecks(svc *config.Service, ds drivers.Service, logOffset int64) ([]probe.Check, error) {
	r := svc.Ready
	base := probe.Check{Env: ds.Env, Dir: ds.Dir, Interval: r.Interval, Timeout: r.Timeout}
	var out []probe.Check
	if r.HTTP != "" {
		target, err := s.wc.render(r.HTTP, false)
		if err != nil {
			return nil, fmt.Errorf("ready.http: %w", err)
		}
		if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
			port, ok := s.httpPortFor(svc.Name)
			if !ok {
				return nil, fmt.Errorf("ready.http %q: no http port for service %s", r.HTTP, svc.Name)
			}
			if !strings.HasPrefix(target, "/") {
				target = "/" + target
			}
			target = "http://127.0.0.1:" + strconv.Itoa(port) + target
		}
		c := base
		c.Kind, c.Target = probe.KindHTTP, target
		out = append(out, c)
	}
	if r.TCP != "" {
		c := base
		c.Kind, c.Target = probe.KindTCP, "127.0.0.1:"+strconv.Itoa(s.env.Ports[r.TCP])
		out = append(out, c)
	}
	if r.Cmd != "" {
		cmd, err := s.wc.render(r.Cmd, svc.Secrets)
		if err != nil {
			return nil, fmt.Errorf("ready.cmd: %w", err)
		}
		c := base
		c.Kind, c.Target = probe.KindCmd, cmd
		out = append(out, c)
	}
	if r.Log != "" {
		c := base
		c.Kind, c.Target, c.LogPath, c.LogOffset = probe.KindLog, r.Log, ds.LogPath, logOffset
		out = append(out, c)
	}
	return out, nil
}

// httpPortFor picks the port a path-only http check targets: the http port named like the service, else the first
// http port in declaration order. (PRD 002 decision.)
func (s *Session) httpPortFor(service string) (int, bool) {
	if p, ok := s.spec.Port(service); ok && p.Protocol == config.ProtocolHTTP {
		return s.env.Ports[p.Name], true
	}
	for _, p := range s.spec.Ports {
		if p.Protocol == config.ProtocolHTTP {
			return s.env.Ports[p.Name], true
		}
	}
	return 0, false
}

// Supervise keeps the env's services running until ctx is done, restarting on failure per their policy, then
// stops every service and leaves the env stopped with its id and port block kept (PRD 002 FR-17).
func (s *Session) Supervise(ctx context.Context) error {
	var wg sync.WaitGroup
	s.mu.Lock()
	names := append([]string(nil), s.started...)
	s.mu.Unlock()
	for _, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.watch(ctx, name)
		}()
	}
	<-ctx.Done()
	err := s.Stop(context.Background())
	wg.Wait()
	return err
}

func (s *Session) watch(ctx context.Context, name string) {
	svc := s.spec.Services[name]
	for {
		s.mu.Lock()
		ds := s.svcs[name]
		s.mu.Unlock()
		code, err := s.e.deps.Process.Wait(ctx, ds)
		if ctx.Err() != nil || err != nil {
			return
		}
		s.mu.Lock()
		rec := s.env.Services[name]
		rec.Ready = false
		canRestart := svc.Restart == config.RestartOnFailure && code != 0 && rec.Restarts < maxRestarts
		if canRestart {
			rec.Restarts++
			rec.State = string(drivers.ServiceStarting)
		} else {
			rec.State = string(drivers.ServiceFailed)
			s.env.State = registry.StateDegraded
		}
		s.env.Services[name] = rec
		cp := cloneEnv(s.env)
		s.mu.Unlock()
		_ = s.e.deps.Store.Put(ctx, cp)
		if !canRestart {
			logf(s.log, "service  %s exited with code %d; env %s is degraded", name, code, cp.Slug)
			return
		}
		logf(s.log, "service  %s exited with code %d; restart %d of %d", name, code, rec.Restarts, maxRestarts)
		offset := fileSize(ds.LogPath)
		st, err := s.e.deps.Process.Start(ctx, ds)
		if err != nil {
			s.markDegraded(ctx, name, err)
			return
		}
		ds.ID = osproc.Identity{PID: st.PID, PGID: st.PGID, StartTime: st.StartTime}
		s.mu.Lock()
		s.svcs[name] = ds
		rec = s.env.Services[name]
		rec.PID, rec.PGID, rec.StartTime = st.PID, st.PGID, st.StartTime
		s.env.Services[name] = rec
		s.mu.Unlock()
		if err := s.waitReady(ctx, svc, ds, offset); err != nil {
			if ctx.Err() != nil {
				return
			}
			logf(s.log, "service  %s not ready after restart: %v", name, err)
			continue // its exit, if any, is handled by the next Wait
		}
		s.mu.Lock()
		rec = s.env.Services[name]
		rec.State, rec.Ready = string(drivers.ServiceRunning), true
		s.env.Services[name] = rec
		cp = cloneEnv(s.env)
		s.mu.Unlock()
		_ = s.e.deps.Store.Put(ctx, cp)
	}
}

func (s *Session) markDegraded(ctx context.Context, name string, err error) {
	s.mu.Lock()
	rec := s.env.Services[name]
	rec.State = string(drivers.ServiceFailed)
	s.env.Services[name] = rec
	s.env.State = registry.StateDegraded
	cp := cloneEnv(s.env)
	s.mu.Unlock()
	_ = s.e.deps.Store.Put(ctx, cp)
	logf(s.log, "service  %s: %v; env %s is degraded", name, err, cp.Slug)
}

// Stop stops every service this session started, in reverse start order, and leaves the env stopped and
// ownerless. It is safe to call after a failed Up.
func (s *Session) Stop(ctx context.Context) error {
	s.mu.Lock()
	names := append([]string(nil), s.started...)
	s.mu.Unlock()
	var errs []error
	for i := len(names) - 1; i >= 0; i-- {
		s.mu.Lock()
		ds := s.svcs[names[i]]
		s.mu.Unlock()
		if err := s.e.deps.Process.Stop(ctx, ds); err != nil {
			errs = append(errs, fmt.Errorf("stopping %s: %w", names[i], err))
		}
		s.mu.Lock()
		rec := s.env.Services[names[i]]
		rec.State, rec.Ready = string(drivers.ServiceStopped), false
		s.env.Services[names[i]] = rec
		s.mu.Unlock()
	}
	s.mu.Lock()
	if s.env.State != registry.StateFailed {
		s.env.State = registry.StateStopped
	}
	s.env.Owner = nil
	s.env.UpdatedAt = s.e.deps.Clock.Now()
	cp := cloneEnv(s.env)
	s.mu.Unlock()
	if err := s.e.deps.Store.Put(ctx, cp); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		logf(s.log, "stopped  %s with errors", cp.Slug)
	} else {
		logf(s.log, "stopped  %s", cp.Slug)
	}
	return errors.Join(errs...)
}

func urls(spec *config.Spec, env *registry.Env, e *Engine) map[string]string {
	out := map[string]string{}
	if !spec.Proxy.Enabled {
		return out
	}
	for _, p := range spec.Ports {
		if p.Route != "" {
			out[p.Route] = e.proxyURL(spec, p.Route, env.Slug)
		}
	}
	return out
}

func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// tailFile returns up to n last lines of path.
func tailFile(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return lines
}

// sortServicesReverseDeps orders names so that dependents come before their dependencies.
func sortServicesReverseDeps(spec *config.Spec) []string {
	var order []string
	seen := map[string]bool{}
	var visit func(string)
	visit = func(n string) {
		if seen[n] {
			return
		}
		seen[n] = true
		svc, ok := spec.Services[n]
		if !ok {
			return
		}
		for _, d := range svc.DependsOn {
			visit(d)
		}
		order = append(order, n)
	}
	infra, app := []string{}, []string{}
	for _, n := range spec.ServiceNames() {
		if spec.Services[n].Stage == config.StageInfra {
			infra = append(infra, n)
		} else {
			app = append(app, n)
		}
	}
	for _, n := range append(infra, app...) {
		visit(n)
	}
	for i, j := 0, len(order)-1; i < j; i, j = i+1, j-1 {
		order[i], order[j] = order[j], order[i]
	}
	return order
}

// cloneEnv deep-copies an env record so it can be read or written outside the session lock.
func cloneEnv(env *registry.Env) *registry.Env {
	cp := *env
	cp.Ports = make(map[string]int, len(env.Ports))
	for k, v := range env.Ports {
		cp.Ports[k] = v
	}
	cp.Services = make(map[string]registry.ServiceRecord, len(env.Services))
	for k, v := range env.Services {
		cp.Services[k] = v
	}
	cp.Children = append([]string(nil), env.Children...)
	if env.Owner != nil {
		o := *env.Owner
		cp.Owner = &o
	}
	return &cp
}
