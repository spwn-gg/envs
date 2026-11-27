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
	"github.com/spwn-gg/envs/internal/logrotate"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/ports"
	"github.com/spwn-gg/envs/internal/probe"
	"github.com/spwn-gg/envs/internal/registry"
)

// maxRestarts is how many times an on-failure service is restarted before the env is degraded (spec).
const maxRestarts = 3

// Session is an env brought up by this process. The foreground CLI calls Supervise on it; later the daemon does.
type Session struct {
	e      *Engine
	spec   *config.Spec
	wc     *worldContext
	log    io.Writer
	caller Caller

	mu      sync.Mutex
	env     *registry.Env
	compose *composeState // the env's Compose project, once prepared (PRD 010)
	started []string      // service names in start order
	svcs    map[string]drivers.Service
	// held services were stopped on purpose; their channel closes when they are started again.
	held map[string]chan struct{}
	// gate, when set, takes a slot of the env lock before services start (PRD 013 FR-8); parked is set when the
	// env was left parked there instead of brought up.
	gate   func(ctx context.Context) error
	parked bool
}

// Parked reports whether up left the env parked, waiting for a slot of the env lock (PRD 013 FR-8).
func (s *Session) Parked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.parked
}

// Env returns a copy of the env record as this session knows it.
func (s *Session) Env() registry.Env {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *cloneEnv(s.env)
}

// URLs returns the env's preview URLs by route.
func (s *Session) URLs() map[string]string { return urls(s.spec, s.env, s.e) }

// CheckSupported reports the first spec feature this build cannot run, naming the requirement or milestone that
// adds it (PRD 002 FR-22).
func CheckSupported(spec *config.Spec) error {
	for _, name := range spec.VolumeNames() {
		if spec.Volumes[name].Kind == config.VolumeSQLite {
			return fmt.Errorf("volumes.%s: sqlite volumes %w (arrive with R18)", name, ErrUnsupported)
		}
	}
	for _, name := range sortedKeys(spec.Secrets) {
		if src := spec.Secrets[name].Source(); src == "file" || src == "ref" {
			return fmt.Errorf("secrets.%s: %s secrets %w (arrive with R20)", name, src, ErrUnsupported)
		}
	}
	return nil
}

// lifecycle selects the optional steps of bringing an env up.
type lifecycle struct {
	skipCreate bool // a cloned worktree already has its dependencies (PRD 005 FR-9)
	postFork   bool // post_fork hooks after data, before infra services (PRD 005 FR-3)
	postReset  bool // post_reset hooks after services are ready (PRD 004 FR-10)
}

// Up creates or resumes the env for opts.Spec.Root and brings it to running. On failure the env is left failed with
// its logs, nothing is torn down, and the returned error is a *StepError where a step failed.
func (e *Engine) Up(ctx context.Context, opts UpOptions) (*Session, error) {
	spec := opts.Spec
	if spec == nil {
		return nil, errors.New("up: no spec")
	}
	if err := CheckSupported(spec); err != nil {
		return nil, err
	}
	if err := e.checkRuntime(ctx, spec, opts.Caller); err != nil {
		return nil, err
	}
	// Idempotent under the daemon (PRD 007): an env this process already supervises and that is running is
	// returned as it is, not started a second time.
	if id, err := e.deps.Store.ByWorktree(ctx, spec.Root); err == nil && id != "" {
		if s := e.session(id); s != nil && s.Env().State == registry.StateRunning {
			logf(opts.Log, "env %s already running", s.Env().Slug)
			if opts.Lock != nil && lockOn(spec) {
				// Renew the lock it holds, or take a free slot; a running env is never queued.
				env := s.Env()
				if _, _, _, err := e.acquire(ctx, &env, spec, opts.Lock.Session, opts.Caller, false, false); err != nil {
					return nil, err
				}
			}
			return s, nil
		}
	}
	env, err := e.allocateFor(ctx, spec, "", opts.Profiles)
	if err != nil {
		return nil, err
	}
	s := e.newSession(spec, env, opts.Log)
	if opts.Lock != nil && lockOn(spec) {
		req := *opts.Lock
		s.gate = func(ctx context.Context) error { return e.gateUp(ctx, s, req, opts.Caller) }
	}
	logf(s.log, "env %s (%s) ports %d-%d", env.ID, env.Slug, env.PortBase, env.PortBase+env.PortCount-1)
	return s, s.run(ctx, opts.Caller, lifecycle{})
}

func (e *Engine) newSession(spec *config.Spec, env *registry.Env, log io.Writer) *Session {
	if env.Services == nil {
		env.Services = map[string]registry.ServiceRecord{}
	}
	return &Session{e: e, spec: spec, log: log, env: env, svcs: map[string]drivers.Service{}, held: map[string]chan struct{}{}}
}

// run brings the session's env up and records the outcome: running, failed, or stopped when interrupted.
func (s *Session) run(ctx context.Context, caller Caller, lc lifecycle) error {
	err := s.bringUp(ctx, caller, lc)
	if !s.Parked() {
		s.e.setResuming(s.env.ID, false)
	}
	if err != nil {
		if s.Parked() {
			return err // timed out waiting for the env lock: the env stays parked and queued
		}
		if ctx.Err() != nil {
			// Interrupted (PRD 002 edge case): stop what started and leave the env stopped, not failed.
			_ = s.Stop(context.Background())
			return ctx.Err()
		}
		s.fail(err)
		return err
	}
	return nil
}

// checkRuntime fails before anything is allocated when the spec needs a container runtime and none answers
// (PRD 006 FR-17), or compose services and docker compose does not answer (PRD 010 NFR-3), or the Compose files
// no longer load (FR-1).
func (e *Engine) checkRuntime(ctx context.Context, spec *config.Spec, caller Caller) error {
	if !hasContainers(spec) {
		return nil
	}
	if err := e.containers.Available(ctx, caller.Environ); err != nil {
		return fmt.Errorf("%w: %v", ErrNoRuntime, err)
	}
	if hasCompose(spec) {
		if err := e.compose.Available(ctx, caller.Environ); err != nil {
			return fmt.Errorf("%w: %v", ErrNoRuntime, err)
		}
		// spwn check read the Compose files with the spec; a file that does not load now is refused before anything
		// is allocated. The env's own load, named for it, happens in prepareCompose.
		if _, err := loadCompose(ctx, spec, caller, ""); err != nil {
			return fmt.Errorf("%w: %v", ErrCompose, err)
		}
	}
	return nil
}

// checkNotFrozen refuses to touch an env whose services were left stopped or paused by an interrupted fork
// (PRD 005 NFR-2).
func (e *Engine) checkNotFrozen(ctx context.Context, env *registry.Env, cliEnv []string) error {
	for _, name := range sortedKeys(env.Services) {
		rec := env.Services[name]
		if rec.PID > 0 && osproc.Stopped(rec.PID) {
			return fmt.Errorf("service %s (pid %d) of env %s: %w by an interrupted fork; continue it with `kill -CONT -%d`",
				name, rec.PID, env.Slug, ErrFrozen, rec.PGID)
		}
		if rec.ContainerID != "" {
			if _, paused := e.containerState(ctx, cliEnv, rec.ContainerID); paused {
				return fmt.Errorf("service %s (container %s) of env %s: %w by an interrupted fork; continue it with `docker unpause %s`",
					name, containerName(env, name), env.Slug, ErrFrozen, containerName(env, name))
			}
		}
	}
	return nil
}

// allocateFor finds or creates the env record for the worktree (or the env with id: a resumed child that shares its
// parent's worktree, PRD 013) under the machine-wide lock and claims it for Self. profiles is the selection the
// spec was loaded with; it is recorded, and a live env with another selection is refused (PRD 014 FR-20).
func (e *Engine) allocateFor(ctx context.Context, spec *config.Spec, id string, profiles []string) (*registry.Env, error) {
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
	byID := id != ""
	if !byID {
		if id, err = e.deps.Store.ByWorktree(ctx, spec.Root); err != nil {
			return nil, fmt.Errorf("reading worktree index: %w", err)
		}
	}
	if id != "" {
		for _, x := range all {
			if x.ID == id {
				env = x
			}
		}
	}
	if byID && env == nil {
		return nil, fmt.Errorf("env %s: %w", id, ErrNoEnv)
	}
	now := e.deps.Clock.Now()
	if env != nil {
		if err := e.claimable(ctx, env, nil); err != nil {
			return nil, err
		}
		if liveState(env.State) && !sameProfiles(env.Profiles, profiles) {
			return nil, fmt.Errorf("env %s is %s with profiles %s; this up selects %s (bring it down to change the selection)",
				env.Slug, env.State, describeProfiles(env.Profiles), describeProfiles(profiles))
		}
	}
	if env == nil {
		env = e.newEnv(spec, all, now)
	}
	env.Profiles = append([]string(nil), profiles...)
	if err := checkMaxEnvs(spec, all, env.ID); err != nil {
		return nil, err
	}
	if err := e.assignPorts(ctx, spec, env, all); err != nil {
		return nil, err
	}
	env.Project = spec.Name
	env.State = registry.StateAllocating
	env.Failure = ""
	env.StoppedReason = ""
	self := e.deps.Self
	env.Owner = &self
	env.UpdatedAt = now
	if err := e.deps.Store.Put(ctx, env); err != nil {
		return nil, fmt.Errorf("writing env record: %w", err)
	}
	if env.ForkMode != "shared" {
		if err := e.deps.Store.Index(ctx, spec.Root, env.ID); err != nil {
			return nil, fmt.Errorf("indexing worktree: %w", err)
		}
	}
	return env, nil
}

// claimable refuses an env owned by another live process or left frozen.
func (e *Engine) claimable(ctx context.Context, env *registry.Env, cliEnv []string) error {
	if env.Owner != nil && env.Owner.PID != e.deps.Self.PID {
		alive, _ := osproc.Alive(ctx, osproc.Identity{PID: env.Owner.PID, StartTime: env.Owner.StartTime})
		if alive {
			return fmt.Errorf("env %s is already up (pid %d): %w", env.Slug, env.Owner.PID, ErrAlreadyUp)
		}
	}
	return e.checkNotFrozen(ctx, env, cliEnv)
}

// newEnv makes a fresh record with a new id and slug. Caller holds the registry lock.
func (e *Engine) newEnv(spec *config.Spec, all []*registry.Env, now time.Time) *registry.Env {
	slugTaken := map[string]bool{}
	for _, x := range all {
		slugTaken[x.Slug] = true
	}
	id := registry.NewID(now)
	env := &registry.Env{
		ID:        id,
		Slug:      registry.NewSlug(func(s string) bool { return slugTaken[s] }),
		Project:   spec.Name,
		Worktree:  spec.Root,
		StateDir:  filepath.Join(spec.Root, stateDirName),
		Services:  map[string]registry.ServiceRecord{},
		CreatedAt: now,
	}
	if e.deps.DataRoot != "" {
		env.DataRoot = filepath.Join(e.deps.DataRoot, "envs", id)
	}
	return env
}

// assignPorts gives env a block, preferring the one it already has. Caller holds the registry lock.
func (e *Engine) assignPorts(ctx context.Context, spec *config.Spec, env *registry.Env, all []*registry.Env) error {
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
	block, err := alloc.Allocate(ctx, env.ID, prefer, taken)
	if err != nil {
		return fmt.Errorf("allocating ports: %w", err)
	}
	env.PortBase, env.PortCount = block.Base, block.Size
	env.Ports = map[string]int{}
	for _, p := range spec.Ports {
		env.Ports[p.Name] = block.Port(p.Offset)
	}
	return nil
}

func (s *Session) bringUp(ctx context.Context, caller Caller, lc lifecycle) error {
	s.caller = caller
	if err := prepareStateDir(s.env); err != nil {
		return &StepError{Step: "allocate", Err: err}
	}
	if err := s.planData(ctx); err != nil {
		return &StepError{Step: "data", Err: err}
	}
	wc, err := s.e.newWorldContext(ctx, s.spec, s.env, caller)
	if err != nil {
		return &StepError{Step: "allocate", Err: err}
	}
	s.wc = wc
	if err := wc.writeContextFile(); err != nil {
		return &StepError{Step: "allocate", Err: err}
	}
	if err := s.prepareCompose(ctx); err != nil {
		return &StepError{Step: "compose", Err: err}
	}

	s.setState(ctx, registry.StateCreating)
	if !lc.skipCreate {
		if err := s.runHooks(ctx, config.HookCreate); err != nil {
			return err
		}
	}
	if err := s.materialize(ctx, caller); err != nil {
		return err
	}
	if lc.postFork {
		if err := s.runHooks(ctx, config.HookPostFork); err != nil {
			return err
		}
	}
	if s.gate != nil {
		// The env lock: allocation and creation are done; services start only with a slot (PRD 013 FR-8).
		if err := s.gate(ctx); err != nil || s.Parked() {
			return err
		}
	}
	if err := s.startWorld(ctx); err != nil {
		return err
	}
	if lc.postReset {
		if err := s.runHooks(ctx, config.HookPostReset); err != nil {
			return err
		}
	}
	if err := s.runHooks(ctx, config.HookReady); err != nil {
		return err
	}
	if err := s.writeEnvFile(ctx); err != nil {
		return &StepError{Step: "env file", Err: err}
	}
	if err := s.writeAgentContext(ctx); err != nil {
		return &StepError{Step: "agent context", Err: err}
	}
	s.mu.Lock()
	s.env.PendingHooks = nil
	s.mu.Unlock()
	s.setState(ctx, registry.StateRunning)
	logf(s.log, "ready    %s running", s.env.Slug)
	return nil
}

// persist writes the fields this session owns (state, failure, services, owner, data, bases) into the stored record,
// leaving fields other processes own (children, parent, label) as they are. clearOwner drops ownership only if this
// process still holds it.
func (s *Session) persist(ctx context.Context, clearOwner bool) error {
	s.mu.Lock()
	mine := cloneEnv(s.env)
	s.mu.Unlock()
	self := s.e.deps.Self.PID
	_, err := s.e.update(ctx, mine.ID, func(rec *registry.Env) {
		rec.State, rec.Failure = mine.State, mine.Failure
		rec.StoppedReason, rec.PendingHooks = mine.StoppedReason, mine.PendingHooks
		rec.Services, rec.Data, rec.Bases = mine.Services, mine.Data, mine.Bases
		rec.Ports, rec.PortBase, rec.PortCount = mine.Ports, mine.PortBase, mine.PortCount
		rec.DataRoot, rec.StateDir = mine.DataRoot, mine.StateDir
		rec.EnvFile, rec.EnvFileFormat = mine.EnvFile, mine.EnvFileFormat
		switch {
		case clearOwner:
			if rec.Owner != nil && rec.Owner.PID == self {
				rec.Owner = nil
			}
		case mine.Owner != nil:
			rec.Owner = mine.Owner
		}
	})
	return err
}

func (s *Session) setState(ctx context.Context, st registry.State) {
	s.mu.Lock()
	s.env.State = st
	s.mu.Unlock()
	if err := s.persist(ctx, false); err != nil {
		logf(s.log, "warning: writing env record: %v", err)
	}
}

func (s *Session) fail(err error) {
	s.mu.Lock()
	s.env.State = registry.StateFailed
	s.env.Failure = err.Error()
	s.mu.Unlock()
	// The record must be written even when ctx is cancelled.
	if perr := s.persist(context.Background(), false); perr != nil {
		logf(s.log, "warning: writing env record: %v", perr)
	}
}

// runHooks runs every hook at point with rendered fields and the env's environment.
func (s *Session) runHooks(ctx context.Context, point config.HookPoint) error {
	list, err := s.e.renderHooks(s.spec, s.wc, point, s.spec.Hooks[point]...)
	if err != nil {
		return &StepError{Step: string(point), Err: err}
	}
	if len(list) == 0 {
		return nil
	}
	return s.e.execHooks(ctx, s.spec, s.wc, point, list, s.log)
}

// renderHooks renders the given hooks of point (all of them, for most callers) into runnable hooks.
func (e *Engine) renderHooks(spec *config.Spec, wc *worldContext, point config.HookPoint, list ...config.Hook) ([]hooks.Hook, error) {
	var out []hooks.Hook
	for _, h := range list {
		if h.Disabled {
			continue
		}
		run, err := wc.render(h.Run, h.Secrets)
		if err != nil {
			return nil, fmt.Errorf("hook %q run: %w", h.Name, err)
		}
		out = append(out, hooks.Hook{Name: h.Name, Run: run, HashKey: h.Run, Inputs: h.Inputs, Timeout: h.Timeout,
			OnFail: hooks.OnFail(h.OnFail), Secrets: len(h.Secrets) > 0})
		last := &out[len(out)-1]
		if last.Dir, err = wc.render(h.WorkingDir, nil); err != nil {
			return nil, fmt.Errorf("hook %q working_dir: %w", h.Name, err)
		}
		if last.Dir != "" && !filepath.IsAbs(last.Dir) {
			last.Dir = filepath.Join(spec.Root, last.Dir)
		}
		for _, k := range sortedKeys(h.Environment) {
			v, err := wc.render(h.Environment[k], h.Secrets)
			if err != nil {
				return nil, fmt.Errorf("hook %q environment.%s: %w", h.Name, k, err)
			}
			last.Env = append(last.Env, k+"="+v)
		}
		last.Env = append(last.Env, wc.secretEnv(h.Secrets)...)
	}
	return out, nil
}

// hashDir is where a hook point's inputs hashes live: provision and post_start hashes describe the data, so they
// live in the env's data root and travel with it (PRD 003 decision, PRD 014 FR-15); the rest live in the env's
// state directory.
func hashDir(env *registry.Env, point config.HookPoint) string {
	if (point == config.HookProvision || point == postStartPoint) && env.DataRoot != "" {
		return filepath.Join(env.DataRoot, ".hooks")
	}
	return filepath.Join(stateDirOf(env), "hooks")
}

func (e *Engine) execHooks(ctx context.Context, spec *config.Spec, wc *worldContext, point config.HookPoint, list []hooks.Hook, logw io.Writer) error {
	sd := stateDirOf(wc.env)
	if err := os.MkdirAll(filepath.Join(sd, "logs"), 0o755); err != nil {
		return &StepError{Step: string(point), Err: err}
	}
	hd := hashDir(wc.env, point)
	if err := os.MkdirAll(hd, 0o755); err != nil {
		return &StepError{Step: string(point), Err: err}
	}
	hookLog, err := os.OpenFile(filepath.Join(sd, "logs", "hooks.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return &StepError{Step: string(point), Err: err}
	}
	defer hookLog.Close()
	var w io.Writer = hookLog
	if logw != nil {
		w = io.MultiWriter(hookLog, logw)
	}
	_, err = e.deps.Hooks.Run(ctx, list, hooks.Options{
		Env: wc.base, Shell: spec.Shell, Worktree: spec.Root, HashDir: hd, Phase: string(point), Log: w,
		Report: func(r hooks.Result) {
			switch {
			case r.Skipped:
				logf(logw, "%-8s %s skipped (inputs unchanged)", point, r.Name)
			case r.Warned:
				logf(logw, "%-8s %s failed with exit %d (on_fail = warn, continuing)", point, r.Name, r.ExitCode)
			case r.ExitCode == 0:
				logf(logw, "%-8s %s done in %s", point, r.Name, r.Duration.Round(time.Millisecond))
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

// startWorld starts the env's services and runs its provision hooks in one dependency graph (PRD 014 FR-14): a
// node starts as soon as every node it depends on is done, independent nodes run together, a service is done once
// its health check has passed. The env is provisioning from the first provision hook to the last.
func (s *Session) startWorld(ctx context.Context) error {
	g := s.spec.StartGraph()
	type result struct {
		node string
		err  error
	}
	results := make(chan result)
	pending := map[string]bool{}
	done := map[string]bool{}
	hooksLeft := 0
	for _, n := range g.Nodes {
		pending[n] = true
		if config.IsHook(n) {
			hooksLeft++
		}
	}
	s.setState(ctx, registry.StateStarting)
	running := 0
	provisioning := false
	var firstErr error
	for len(pending) > 0 || running > 0 {
		if firstErr == nil {
			for _, n := range g.Nodes {
				if !pending[n] {
					continue
				}
				ready := true
				for _, d := range g.Deps[n] {
					if !done[d] {
						ready = false
						break
					}
				}
				if !ready {
					continue
				}
				delete(pending, n)
				running++
				if i := config.HookIndex(n); i >= 0 {
					if !provisioning {
						provisioning = true
						s.setState(ctx, registry.StateProvisioning)
					}
					go func() { results <- result{n, s.runProvisionHook(ctx, i)} }()
					continue
				}
				svc := s.spec.Services[n]
				go func() { results <- result{n, s.startService(ctx, svc)} }()
			}
			if running == 0 && len(pending) > 0 {
				return &StepError{Step: "start", Err: errors.New("depends_on cycle or unknown dependency")}
			}
		}
		if running == 0 {
			break
		}
		r := <-results
		running--
		done[r.node] = true
		if r.err != nil && firstErr == nil {
			firstErr = r.err
		}
		if config.IsHook(r.node) {
			if hooksLeft--; hooksLeft == 0 && firstErr == nil {
				provisioning = false
				s.setState(ctx, registry.StateStarting)
			}
		}
	}
	return firstErr
}

// runProvisionHook runs the i-th provision hook (skipping a disabled one) with the point's hashing and logging.
func (s *Session) runProvisionHook(ctx context.Context, i int) error {
	h := s.spec.Hooks[config.HookProvision][i]
	if h.Disabled {
		return nil
	}
	list, err := s.e.renderHooks(s.spec, s.wc, config.HookProvision, h)
	if err != nil {
		return &StepError{Step: string(config.HookProvision), Err: err}
	}
	return s.e.execHooks(ctx, s.spec, s.wc, config.HookProvision, list, s.log)
}

// buildService renders a service into a driver service.
func (s *Session) buildService(svc *config.Service) (drivers.Service, error) {
	if isCompose(svc) {
		return s.buildComposeService(svc)
	}
	if isContainer(svc) {
		return s.buildContainerService(svc)
	}
	run, err := s.wc.render(svc.Run, svc.Secrets)
	if err != nil {
		return drivers.Service{}, fmt.Errorf("run: %w", err)
	}
	cwd, err := s.wc.render(svc.WorkingDir, nil)
	if err != nil {
		return drivers.Service{}, fmt.Errorf("working_dir: %w", err)
	}
	if cwd != "" && !filepath.IsAbs(cwd) {
		cwd = filepath.Join(s.spec.Root, cwd)
	}
	environ, err := s.wc.environ(svc.Environment, svc.Secrets)
	if err != nil {
		return drivers.Service{}, err
	}
	argv := append(append([]string(nil), s.spec.Shell...), run)
	return drivers.Service{
		Name: svc.Name, EnvID: s.env.ID, Run: argv, Dir: cwd, Env: environ, Ports: s.env.Ports,
		LogPath:    filepath.Join(stateDirOf(s.env), "logs", svc.Name+".log"),
		StopSignal: svc.StopSignal, StopTimeout: svc.StopGracePeriod,
	}, nil
}

func (s *Session) startService(ctx context.Context, svc *config.Service) error {
	step := "start " + svc.Name
	ds, err := s.buildService(svc)
	if err != nil {
		return &StepError{Step: step, Err: err}
	}
	// Leftovers from a crashed run would hold the ports; stop them first. (A container of the same name is
	// replaced by the driver.)
	s.mu.Lock()
	prev, had := s.env.Services[svc.Name]
	s.mu.Unlock()
	if had && prev.PGID > 0 && ds.Container == nil {
		old := ds
		old.ID = osproc.Identity{PID: prev.PID, PGID: prev.PGID, StartTime: prev.StartTime}
		if alive, _ := osproc.Alive(ctx, old.ID); alive {
			_ = s.e.deps.Process.Stop(ctx, old)
		}
	}
	offset := fileSize(ds.LogPath)
	begin := time.Now()
	st, err := s.e.driverFor(ds).Start(ctx, ds)
	if err != nil {
		return &StepError{Step: step, Err: err}
	}
	s.recordStart(svc.Name, &ds, st)
	_ = s.persist(ctx, false)

	if err := s.waitReady(ctx, svc, ds, offset); err != nil {
		return &StepError{Step: step, Err: err, Tail: s.tail(ds)}
	}
	s.mu.Lock()
	rec := s.env.Services[svc.Name]
	rec.State, rec.Ready = string(drivers.ServiceRunning), true
	s.env.Services[svc.Name] = rec
	s.mu.Unlock()
	_ = s.persist(ctx, false)
	logf(s.log, "start    %s ready in %s", svc.Name, time.Since(begin).Round(100*time.Millisecond))
	// post_start runs inside the service once it is healthy; dependents wait for it (PRD 014 FR-15).
	if err := s.runServiceHooks(ctx, svc, config.PostStart); err != nil {
		var se *StepError
		if errors.As(err, &se) {
			return err
		}
		return &StepError{Step: step, Err: err}
	}
	return nil
}

// recordStart notes a started service's identity in the session and its record.
func (s *Session) recordStart(name string, ds *drivers.Service, st drivers.Status) {
	if ds.Container != nil {
		ds.Container.ID = st.ContainerID
	} else {
		ds.ID = osproc.Identity{PID: st.PID, PGID: st.PGID, StartTime: st.StartTime}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.svcs[name] = *ds
	if !slicesContains(s.started, name) {
		s.started = append(s.started, name)
	}
	rec := s.env.Services[name]
	rec.PID, rec.PGID, rec.StartTime, rec.ContainerID = st.PID, st.PGID, st.StartTime, st.ContainerID
	rec.State, rec.Ready = string(drivers.ServiceStarting), false
	s.env.Services[name] = rec
}

// sameProfiles reports whether two selections name the same profiles, whatever the order.
func sameProfiles(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]bool{}
	for _, p := range a {
		seen[p] = true
	}
	for _, p := range b {
		if !seen[p] {
			return false
		}
	}
	return true
}

func describeProfiles(ps []string) string {
	if len(ps) == 0 {
		return "none"
	}
	return strings.Join(ps, ",")
}

// RecordedProfiles returns the profile selection the env for target was brought up with, or nil when there is no
// env; re-up, fork and resume load the spec with it (PRD 014 FR-20).
func (e *Engine) RecordedProfiles(ctx context.Context, target Target) []string {
	env, err := e.lookup(ctx, target.ID, target.Worktree)
	if err != nil || env == nil {
		return nil
	}
	return append([]string(nil), env.Profiles...)
}

func slicesContains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// tail is the last output of a service, for failure messages.
func (s *Session) tail(ds drivers.Service) []string {
	if ds.Container != nil {
		return s.e.containerTail(ds, 20)
	}
	return tailFile(ds.LogPath, 20)
}

// waitReady runs every readiness check of svc concurrently and fails fast if the process exits first.
func (s *Session) waitReady(ctx context.Context, svc *config.Service, ds drivers.Service, logOffset int64) error {
	if svc.Healthcheck == nil {
		return nil
	}
	checks, err := s.readyChecks(svc, ds, logOffset)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithCancel(ctx)
	// The exit watcher and the probes are this step's goroutines: cancel them and wait for them before
	// returning, so nothing of a service's start outlives the step (or races with what comes after it).
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	exited := make(chan int, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		code, err := s.e.driverFor(ds).Wait(cctx, ds)
		if err == nil {
			exited <- code
		}
	}()
	errs := make(chan error, len(checks))
	for _, c := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- probe.Wait(cctx, c)
		}()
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
	if ds.Container != nil {
		return s.containerReadyChecks(svc, ds)
	}
	r := svc.Healthcheck
	base := probe.Check{Env: ds.Env, Dir: ds.Dir, Interval: r.Interval, Timeout: r.Timeout}
	var out []probe.Check
	if r.HTTP != "" {
		target, err := s.wc.render(r.HTTP, nil)
		if err != nil {
			return nil, fmt.Errorf("healthcheck.http: %w", err)
		}
		if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
			port, ok := s.httpPortFor(svc.Name)
			if !ok {
				return nil, fmt.Errorf("healthcheck.http %q: service %s declares no http port", r.HTTP, svc.Name)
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
			return nil, fmt.Errorf("healthcheck.cmd: %w", err)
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

// httpPortFor picks the port a path-only http check targets: the service's first http port (spec, PRD 014 FR-11).
func (s *Session) httpPortFor(service string) (int, bool) {
	for _, p := range s.spec.PortsOf(service) {
		if p.Protocol == config.ProtocolHTTP {
			return s.env.Ports[p.Name], true
		}
	}
	return 0, false
}

// Supervise keeps the env's services running until ctx is done, restarting on failure per their policy, then
// stops every service and leaves the env stopped with its id and port block kept (PRD 002 FR-17).
func (s *Session) Supervise(ctx context.Context) error {
	s.Watch(ctx)
	return s.Stop(context.Background())
}

// Watch supervises the env's services until ctx is done and returns without stopping them, so a daemon that
// exits or re-executes leaves them running for the next one to adopt (PRD 007 FR-9).
func (s *Session) Watch(ctx context.Context) {
	var wg sync.WaitGroup
	s.mu.Lock()
	names := append([]string(nil), s.started...)
	logDir := filepath.Join(stateDirOf(s.env), "logs")
	s.mu.Unlock()
	// Service and hook logs are bounded (logrotate); container output is bounded by Docker's local log driver.
	wg.Add(1)
	go func() {
		defer wg.Done()
		logrotate.Loop(ctx, logrotate.DefaultInterval, logrotate.DefaultMax, func() []string {
			paths, _ := filepath.Glob(filepath.Join(logDir, "*.log"))
			return paths
		})
	}()
	for _, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.watch(ctx, name)
		}()
	}
	<-ctx.Done()
	wg.Wait()
}

func (s *Session) watch(ctx context.Context, name string) {
	svc := s.spec.Services[name]
	for {
		s.mu.Lock()
		ds := s.svcs[name]
		s.mu.Unlock()
		code, err := s.e.driverFor(ds).Wait(ctx, ds)
		if ctx.Err() != nil || err != nil {
			return
		}
		// A service stopped on purpose (quiesce = "stop", PRD 007 FR-13) is not a failure: wait to be resumed.
		s.mu.Lock()
		resumed, held := s.held[name]
		s.mu.Unlock()
		if held {
			select {
			case <-resumed:
				continue
			case <-ctx.Done():
				return
			}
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
		slug := s.env.Slug
		s.mu.Unlock()
		_ = s.persist(ctx, false)
		if !canRestart {
			logf(s.log, "service  %s exited with code %d; env %s is degraded", name, code, slug)
			return
		}
		logf(s.log, "service  %s exited with code %d; restart %d of %d", name, code, rec.Restarts, maxRestarts)
		offset := fileSize(ds.LogPath)
		st, err := s.e.driverFor(ds).Start(ctx, ds)
		if err != nil {
			s.markDegraded(ctx, name, err)
			return
		}
		s.mu.Lock()
		restarts := s.env.Services[name].Restarts
		s.mu.Unlock()
		s.recordStart(name, &ds, st)
		s.mu.Lock()
		rec = s.env.Services[name]
		rec.Restarts = restarts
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
		s.mu.Unlock()
		_ = s.persist(ctx, false)
	}
}

func (s *Session) markDegraded(ctx context.Context, name string, err error) {
	s.mu.Lock()
	rec := s.env.Services[name]
	rec.State = string(drivers.ServiceFailed)
	s.env.Services[name] = rec
	s.env.State = registry.StateDegraded
	slug := s.env.Slug
	s.mu.Unlock()
	_ = s.persist(ctx, false)
	logf(s.log, "service  %s: %v; env %s is degraded", name, err, slug)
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
		if err := s.e.driverFor(ds).Stop(ctx, ds); err != nil {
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
	slug := s.env.Slug
	s.mu.Unlock()
	if err := s.persist(ctx, true); err != nil && !errors.Is(err, registry.ErrNotFound) {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		logf(s.log, "stopped  %s with errors", slug)
	} else {
		logf(s.log, "stopped  %s", slug)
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

// sortServicesReverseDeps orders the spec's services for stopping: the reverse of the start order (PRD 014 FR-14),
// so dependents stop before what they depend on.
func sortServicesReverseDeps(spec *config.Spec) []string {
	g := spec.StartGraph()
	batches, ok := g.Order()
	var order []string
	if ok {
		for _, batch := range batches {
			for _, n := range batch {
				if !config.IsHook(n) {
					order = append(order, n)
				}
			}
		}
	} else {
		// A cycle (which spwn check refuses): a depth-first order over depends_on still stops dependents first.
		seen := map[string]bool{}
		var visit func(string)
		visit = func(n string) {
			if seen[n] {
				return
			}
			seen[n] = true
			if svc, ok := spec.Services[n]; ok {
				for _, d := range svc.DependsOn {
					visit(d)
				}
				order = append(order, n)
			}
		}
		for _, n := range spec.ServiceNames() {
			visit(n)
		}
	}
	for i, j := 0, len(order)-1; i < j; i, j = i+1, j-1 {
		order[i], order[j] = order[j], order[i]
	}
	return order
}
