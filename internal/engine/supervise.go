package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/proxy"
	"github.com/spwn-gg/envs/internal/registry"
)

// supervision is one env a daemon keeps under watch.
type supervision struct {
	sess   *Session
	cancel context.CancelFunc
	done   chan struct{}
}

// supervisor tracks the sessions a daemon keeps (PRD 007 FR-10, FR-11).
type supervisor struct {
	mu sync.Mutex
	m  map[string]*supervision
}

// Keep supervises sess in the background until Release or DetachAll. Used by the daemon; the foreground CLI calls
// Session.Supervise itself.
func (e *Engine) Keep(sess *Session) {
	ctx, cancel := context.WithCancel(context.Background())
	sv := &supervision{sess: sess, cancel: cancel, done: make(chan struct{})}
	id := sess.Env().ID
	e.sup.mu.Lock()
	if old := e.sup.m[id]; old != nil && old.sess == sess {
		e.sup.mu.Unlock()
		return // already supervised
	}
	if old := e.sup.m[id]; old != nil {
		old.cancel()
	}
	e.sup.m[id] = sv
	e.sup.mu.Unlock()
	go func() {
		defer close(sv.done)
		sess.Watch(ctx)
	}()
}

// Release stops supervising an env; with stop, its services are stopped too and it is left stopped.
func (e *Engine) Release(ctx context.Context, envID string, stop bool) error {
	e.sup.mu.Lock()
	sv := e.sup.m[envID]
	delete(e.sup.m, envID)
	e.sup.mu.Unlock()
	if sv == nil {
		return nil
	}
	sv.cancel()
	<-sv.done
	if stop {
		return sv.sess.Stop(ctx)
	}
	return nil
}

// DetachAll stops watching every env without stopping any service, for a daemon that exits or re-executes; the
// next daemon adopts them (PRD 007 FR-3, FR-6, FR-9).
func (e *Engine) DetachAll() {
	e.sup.mu.Lock()
	all := e.sup.m
	e.sup.m = map[string]*supervision{}
	e.sup.mu.Unlock()
	for _, sv := range all {
		sv.cancel()
	}
	for _, sv := range all {
		<-sv.done
	}
}

// Supervised returns the envs under supervision.
func (e *Engine) Supervised() []registry.Env {
	e.sup.mu.Lock()
	defer e.sup.mu.Unlock()
	out := make([]registry.Env, 0, len(e.sup.m))
	for _, sv := range e.sup.m {
		out = append(out, sv.sess.Env())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

func (e *Engine) session(envID string) *Session {
	e.sup.mu.Lock()
	defer e.sup.mu.Unlock()
	if sv := e.sup.m[envID]; sv != nil {
		return sv.sess
	}
	return nil
}

// releaseIfMine stops supervising an env this process owns before acting on its services, so the supervisor does
// not restart what down or reset stops.
func (e *Engine) releaseIfMine(ctx context.Context, env *registry.Env) error {
	if env.Owner != nil && env.Owner.PID == e.deps.Self.PID {
		return e.Release(ctx, env.ID, true)
	}
	return nil
}

// LoadSpec loads and validates the spec of an env's worktree.
func LoadSpec(ctx context.Context, env *registry.Env) (*config.Spec, error) {
	path, err := config.Find(ctx, env.Worktree)
	if err != nil {
		return nil, fmt.Errorf("env %s: %w", env.Slug, err)
	}
	spec, diags, err := config.Load(ctx, path, config.LoadOptions{})
	if err != nil {
		return nil, err
	}
	if config.HasErrors(diags) || spec == nil {
		return nil, fmt.Errorf("env %s: %s does not load; run `spwn check`", env.Slug, path)
	}
	return specFor(spec, env), nil
}

// Adopt brings an env whose owner is gone under this process's supervision: live services are watched again, dead
// ones are restarted per their policy (PRD 007 FR-10).
func (e *Engine) Adopt(ctx context.Context, envID string, caller Caller, log io.Writer) error {
	if e.session(envID) != nil {
		return nil
	}
	env, err := e.lookup(ctx, envID, "")
	if err != nil {
		return err
	}
	if strings.HasPrefix(env.Label, "build ") {
		return fmt.Errorf("env %s is a golden build; spwn doctor removes it", env.Slug)
	}
	if env.Owner != nil && env.Owner.PID != e.deps.Self.PID {
		if alive, _ := osproc.Alive(ctx, osproc.Identity{PID: env.Owner.PID, StartTime: env.Owner.StartTime}); alive {
			return fmt.Errorf("env %s is owned by live pid %d: %w", env.Slug, env.Owner.PID, ErrAlreadyUp)
		}
	}
	spec, err := e.deps.LoadSpec(ctx, env)
	if err != nil {
		return err
	}
	self := e.deps.Self
	if env, err = e.update(ctx, env.ID, func(r *registry.Env) { r.Owner = &self }); err != nil {
		return err
	}
	s := e.newSession(spec, env, log)
	s.caller = caller
	if err := s.adopt(ctx); err != nil {
		s.fail(err)
		return err
	}
	e.Keep(s)
	logf(log, "adopted  %s", env.Slug)
	return nil
}

func (s *Session) adopt(ctx context.Context) error {
	if err := prepareStateDir(s.env); err != nil {
		return err
	}
	wc, err := s.e.newWorldContext(ctx, s.spec, s.env, s.caller)
	if err != nil {
		return err
	}
	s.wc = wc
	if err := s.prepareCompose(ctx); err != nil {
		return err
	}
	order := sortServicesReverseDeps(s.spec)
	for i, j := 0, len(order)-1; i < j; i, j = i+1, j-1 {
		order[i], order[j] = order[j], order[i]
	}
	s.mu.Lock()
	if s.compose != nil {
		order = append(sortedKeys(s.compose.extra), order...)
	}
	s.mu.Unlock()
	degraded := false
	for _, name := range order {
		svc := s.service(name)
		rec, recorded := s.env.Services[name]
		if svc == nil || !recorded || svc.Driver == config.DriverExternal {
			continue
		}
		ds, err := s.buildService(svc)
		if err != nil {
			return err
		}
		alive := false
		if ds.Container != nil {
			ds.Container.ID = rec.ContainerID
			running, _ := s.e.containerState(ctx, s.caller.Environ, rec.ContainerID)
			alive = running
		} else {
			ds.ID = osproc.Identity{PID: rec.PID, PGID: rec.PGID, StartTime: rec.StartTime}
			alive, _ = osproc.Alive(ctx, ds.ID)
		}
		if alive {
			s.mu.Lock()
			s.svcs[name] = ds
			s.started = append(s.started, name)
			s.mu.Unlock()
			continue
		}
		if svc.Restart == config.RestartOnFailure && rec.Restarts < maxRestarts {
			s.mu.Lock()
			rec.Restarts++
			s.env.Services[name] = rec
			s.mu.Unlock()
			logf(s.log, "service  %s found dead on adoption; restart %d of %d", name, rec.Restarts, maxRestarts)
			if err := s.startService(ctx, svc); err != nil {
				degraded = true
				logf(s.log, "service  %s: %v", name, err)
			}
			continue
		}
		degraded = true
		s.mu.Lock()
		rec.State = string(drivers.ServiceFailed)
		s.env.Services[name] = rec
		s.mu.Unlock()
	}
	s.mu.Lock()
	if degraded {
		s.env.State = registry.StateDegraded
	} else if s.env.State != registry.StateDegraded {
		s.env.State = registry.StateRunning
	}
	s.mu.Unlock()
	return s.persist(ctx, false)
}

// AdoptOrphans adopts every env that was running when its owner died, skipping golden builds (doctor's job) and
// envs a live process owns (PRD 007 FR-10, FR-16).
func (e *Engine) AdoptOrphans(ctx context.Context, caller Caller, log io.Writer) error {
	all, err := e.deps.Store.List(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, env := range all {
		if strings.HasPrefix(env.Label, "build ") || (env.State != registry.StateRunning && env.State != registry.StateDegraded) {
			continue
		}
		if env.Owner != nil {
			if env.Owner.PID == e.deps.Self.PID {
				// Ours on record but not in memory: this process re-executed (PRD 007 FR-6) and keeps its pid.
				if e.session(env.ID) != nil {
					continue
				}
			} else if alive, _ := osproc.Alive(ctx, osproc.Identity{PID: env.Owner.PID, StartTime: env.Owner.StartTime}); alive {
				continue
			}
		}
		if err := e.Adopt(ctx, env.ID, caller, log); err != nil {
			errs = append(errs, fmt.Errorf("adopting %s: %w", env.Slug, err))
		}
	}
	return errors.Join(errs...)
}

// Hold stops the named services on purpose (quiesce = "stop") without their supervision counting a failure, and
// returns a function that starts them again (PRD 007 FR-13).
func (s *Session) Hold(ctx context.Context, names []string) (resume func(context.Context) error, err error) {
	s.mu.Lock()
	for _, n := range names {
		s.held[n] = make(chan struct{})
	}
	s.mu.Unlock()
	var stopped []string
	for _, n := range names {
		s.mu.Lock()
		ds, ok := s.svcs[n]
		s.mu.Unlock()
		if !ok {
			continue
		}
		if err := s.e.driverFor(ds).Stop(ctx, ds); err != nil {
			s.release(names)
			return nil, fmt.Errorf("stopping %s: %w", n, err)
		}
		stopped = append(stopped, n)
	}
	return func(ctx context.Context) error {
		defer s.release(names)
		var errs []error
		for _, n := range stopped {
			if err := s.startService(ctx, s.service(n)); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}, nil
}

func (s *Session) release(names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range names {
		if ch, ok := s.held[n]; ok {
			close(ch)
			delete(s.held, n)
		}
	}
}

// specCache avoids reloading an unchanged spwn.toml on every route refresh.
type specCache struct {
	mu sync.Mutex
	m  map[string]cachedSpec
}

type cachedSpec struct {
	mod  time.Time
	spec *config.Spec
}

func (e *Engine) cachedSpec(ctx context.Context, env *registry.Env) (*config.Spec, error) {
	path, err := config.Find(ctx, env.Worktree)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	e.specs.mu.Lock()
	c, ok := e.specs.m[path]
	e.specs.mu.Unlock()
	if !ok || !c.mod.Equal(fi.ModTime()) {
		spec, diags, err := config.Load(ctx, path, config.LoadOptions{})
		if err != nil {
			return nil, err
		}
		if config.HasErrors(diags) || spec == nil {
			return nil, fmt.Errorf("%s does not load", path)
		}
		c = cachedSpec{mod: fi.ModTime(), spec: spec}
		e.specs.mu.Lock()
		e.specs.m[path] = c
		e.specs.mu.Unlock()
	}
	return specFor(c.spec, env), nil
}

// Routes is the preview proxy's route table: one route per routed http port of every running or degraded env, and
// one short route per env to its first (PRD 008 FR-2, FR-3). A parked env keeps its hosts as parked routes, which
// answer 503 with how to activate it (PRD 013 FR-11).
func (e *Engine) Routes(ctx context.Context) []proxy.Route {
	all, err := e.deps.Store.List(ctx)
	if err != nil {
		return nil
	}
	var out []proxy.Route
	for _, env := range all {
		parked := env.Parked()
		if (env.State != registry.StateRunning && env.State != registry.StateDegraded && !parked) || strings.HasPrefix(env.Label, "build ") {
			continue
		}
		spec, err := e.cachedSpec(ctx, env)
		if err != nil || !spec.Proxy.Enabled {
			continue
		}
		first := true
		for _, p := range spec.Ports {
			if p.Route == "" || p.Protocol != config.ProtocolHTTP {
				continue
			}
			port, ok := env.Ports[p.Name]
			if !ok {
				continue
			}
			up := "127.0.0.1:" + strconv.Itoa(port)
			if parked {
				up = ""
			}
			out = append(out, proxy.Route{Host: e.routeHost(spec, p.Route, env.Slug), Upstream: up, Env: env.Slug, Port: p.Name,
				Parked: parked})
			if first {
				out = append(out, proxy.Route{Host: strings.ToLower(env.Slug + "." + spec.Proxy.Domain), Upstream: up,
					Env: env.Slug, Port: p.Name, Default: true, Parked: parked})
				first = false
			}
		}
	}
	return out
}

func (e *Engine) routeHost(spec *config.Spec, route, slug string) string {
	u := e.proxyURL(spec, route, slug) // http://host[:port]
	host := strings.TrimPrefix(u, "http://")
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	return strings.ToLower(strings.TrimSuffix(host, "/"))
}
