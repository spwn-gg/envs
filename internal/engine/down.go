package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/agentctx"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/data/fs"
	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/logtail"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/registry"
	"github.com/spwn-gg/envs/internal/worktree"
)

// Down brings the env and its descendants down, deepest first (PRD 005 FR-12): teardown hooks, services stopped
// (through a live foreground owner when there is one), data destroyed, clone-mode worktrees removed when they hold no
// work, and records removed (PRD 002 FR-20). Logs and hook hashes stay in the worktree. An env that does not exist
// is not an error.
func (e *Engine) Down(ctx context.Context, opts DownOptions) error {
	env, err := e.lookup(ctx, opts.ID, opts.Worktree)
	if errors.Is(err, ErrNoEnv) {
		logf(opts.Log, "no env for %s", firstNonEmpty(opts.ID, opts.Worktree))
		return nil
	}
	if err != nil {
		return err
	}
	desc, err := e.descendants(ctx, env)
	if err != nil {
		return err
	}
	for _, c := range desc {
		if err := e.downOne(ctx, c, specFor(opts.Spec, c), opts); err != nil {
			return fmt.Errorf("bringing down child %s: %w", c.Slug, err)
		}
		_ = e.forget(ctx, c)
	}
	if err := e.downOne(ctx, env, specFor(opts.Spec, env), opts); err != nil {
		return err
	}
	// A destroyed holder's slot goes to the next waiter; a destroyed waiter leaves the queue (PRD 013 FR-10).
	if err := e.forget(ctx, env); err != nil {
		logf(opts.Log, "warning: updating the env lock: %v", err)
	}
	return nil
}

func (e *Engine) downOne(ctx context.Context, env *registry.Env, spec *config.Spec, opts DownOptions) error {
	// 1. teardown hooks run while services are still up (spec: "before services stop on down"), then each
	// container's pre_stop entries, dependents first (PRD 014 FR-15).
	if spec != nil && !opts.Force && (len(spec.Hooks[config.HookTeardown]) > 0 || hasPreStop(spec)) {
		wc, err := e.newWorldContext(ctx, spec, env, opts.Caller)
		if err != nil {
			return &StepError{Step: "teardown", Err: err}
		}
		list, err := e.renderHooks(spec, wc, config.HookTeardown, spec.Hooks[config.HookTeardown]...)
		if err != nil {
			return &StepError{Step: "teardown", Err: err}
		}
		if err := e.execHooks(ctx, spec, wc, config.HookTeardown, list, opts.Log); err != nil {
			return fmt.Errorf("%w (env left running; fix the hook or use down --force)", err)
		}
		for _, name := range sortServicesReverseDeps(spec) {
			svc := spec.Services[name]
			rec, ok := env.Services[name]
			if len(svc.PreStop) == 0 || !ok || rec.ContainerID == "" {
				continue
			}
			if running, _ := e.containerState(ctx, opts.Caller.Environ, rec.ContainerID); !running {
				continue
			}
			list, err := e.serviceHooks(wc, svc, config.PreStop, opts.Caller)
			if err != nil {
				return &StepError{Step: "pre_stop", Err: err}
			}
			if err := e.execHooks(ctx, spec, wc, preStopPoint, list, opts.Log); err != nil {
				return fmt.Errorf("%w (env left running; fix the hook or use down --force)", err)
			}
		}
	}

	// 2. supervision this process holds must let go first, or it would restart what is about to stop.
	if err := e.releaseIfMine(ctx, env); err != nil {
		logf(opts.Log, "warning: stopping supervision of %s: %v", env.Slug, err)
	}

	// 3. a live foreground owner stops its own services.
	if env.Owner != nil && env.Owner.PID != e.deps.Self.PID {
		owner := osproc.Identity{PID: env.Owner.PID, StartTime: env.Owner.StartTime}
		if alive, _ := osproc.Alive(ctx, owner); alive {
			logf(opts.Log, "stopping owner pid %d", owner.PID)
			_ = syscall.Kill(owner.PID, syscall.SIGTERM)
			wait := opts.OwnerWait
			if wait == 0 {
				wait = 60 * time.Second
			}
			deadline := time.Now().Add(wait)
			for time.Now().Before(deadline) {
				if alive, _ := osproc.Alive(ctx, owner); !alive {
					break
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(50 * time.Millisecond):
				}
			}
		}
	}

	// 4. stop whatever is still alive, dependents first, verifying identity so a reused pid is never signalled.
	if err := e.stopRecorded(ctx, spec, env, opts.Caller.Environ, opts.Log); err != nil {
		return err
	}

	// 5. data, then the worktree of a clone-mode child (PRD 005 FR-13).
	if err := e.destroyData(ctx, env, opts.Log); err != nil {
		return err
	}
	if env.ForkMode == "clone" {
		res, err := worktree.Remove(ctx, env.Worktree, env.Branch, env.BranchBase, opts.RemoveWorktree, opts.Caller.Environ)
		switch {
		case err != nil:
			logf(opts.Log, "warning: removing worktree %s: %v", env.Worktree, err)
		case res.Removed:
			logf(opts.Log, "removed  worktree %s and branch %s", env.Worktree, env.Branch)
		case res.Reason != "not a worktree":
			logf(opts.Log, "kept     worktree %s (branch %s): %s; `spwn down --remove-worktree` removes it", env.Worktree, env.Branch, res.Reason)
		}
	}
	if env.ForkMode == "shared" {
		// Keep the shared child's logs; drop the rest of its state.
		for _, n := range []string{"context.json", "hooks", "data"} {
			_ = os.RemoveAll(filepath.Join(stateDirOf(env), n))
		}
	}

	// 6. forget the env and unlink it from its parent.
	release, err := e.deps.Store.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := e.deps.Store.Delete(ctx, env.ID); err != nil && !errors.Is(err, registry.ErrNotFound) && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing env record: %w", err)
	}
	if env.ForkMode != "shared" {
		if id, _ := e.deps.Store.ByWorktree(ctx, env.Worktree); id == env.ID {
			if err := e.deps.Store.Unindex(ctx, env.Worktree); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("removing worktree index: %w", err)
			}
		}
	}
	if env.Parent != "" {
		if p, err := e.deps.Store.Get(ctx, env.Parent); err == nil {
			p.Children = slices.DeleteFunc(p.Children, func(id string) bool { return id == env.ID })
			p.UpdatedAt = e.deps.Clock.Now()
			_ = e.deps.Store.Put(ctx, p)
		}
	}
	_ = os.Remove(filepath.Join(stateDirOf(env), "context.json"))
	if err := agentctx.RemoveEnvFile(envFileRecordedPath(spec, env)); err != nil {
		logf(opts.Log, "warning: removing the env file: %v", err)
	}
	logf(opts.Log, "down     %s (ports %d-%d freed)", env.Slug, env.PortBase, env.PortBase+env.PortCount-1)
	return nil
}

// hasPreStop reports whether any service declares pre_stop entries.
func hasPreStop(spec *config.Spec) bool {
	for _, svc := range spec.Services {
		if len(svc.PreStop) > 0 {
			return true
		}
	}
	return false
}

func (e *Engine) stopRecorded(ctx context.Context, spec *config.Spec, env *registry.Env, cliEnv []string, logw io.Writer) error {
	var order []string
	if spec != nil {
		order = sortServicesReverseDeps(spec)
	}
	seen := map[string]bool{}
	for _, n := range order {
		seen[n] = true
	}
	var rest []string
	for n := range env.Services {
		if !seen[n] {
			rest = append(rest, n)
		}
	}
	sort.Strings(rest)
	order = append(order, rest...)

	var errs []error
	for _, name := range order {
		rec, ok := env.Services[name]
		if ok && rec.ContainerID != "" {
			ds := recordedContainer(env, name, rec, cliEnv, spec)
			if running, paused := e.containerState(ctx, cliEnv, rec.ContainerID); running || paused {
				if paused {
					_ = e.containers.Resume(ctx, ds)
				}
				logf(logw, "stop     %s (container %s)", name, ds.Container.Name)
			}
			if err := e.containers.Stop(ctx, ds); err != nil {
				errs = append(errs, fmt.Errorf("stopping %s: %w", name, err))
			}
			continue
		}
		if !ok || rec.PGID == 0 {
			continue
		}
		id := osproc.Identity{PID: rec.PID, PGID: rec.PGID, StartTime: rec.StartTime}
		ds := drivers.Service{Name: name, EnvID: env.ID, ID: id, StopSignal: "SIGTERM", StopTimeout: 10 * time.Second}
		if spec != nil {
			if svc, ok := spec.Services[name]; ok {
				ds.StopSignal, ds.StopTimeout = svc.StopSignal, svc.StopGracePeriod
			}
		}
		alive, _ := osproc.Alive(ctx, id)
		if !alive && !osproc.GroupAlive(rec.PGID) {
			continue
		}
		if !alive {
			// The leader is gone but its group lives on (a grandchild). Only signal it if the leader's identity
			// was ours: a group id is the leader's pid, which a stranger may now have.
			if _, err := osproc.StartTimeOf(rec.PID); err == nil {
				continue // the pid was reused by someone else; leave it alone
			}
		}
		// A frozen group must be continued, or it cannot act on SIGTERM.
		if osproc.Stopped(rec.PID) {
			_ = osproc.Thaw(ctx, rec.PGID)
		}
		logf(logw, "stop     %s (pgid %d)", name, rec.PGID)
		if err := e.deps.Process.Stop(ctx, ds); err != nil {
			errs = append(errs, fmt.Errorf("stopping %s: %w", name, err))
		}
	}
	// A Compose project goes down as one (PRD 010 FR-7), then containers, networks and volumes are found by label
	// too, so one left by a crashed spwn is removed with its network (PRD 006 FR-16).
	e.composeDown(ctx, spec, env, cliEnv, logw)
	if envHasContainers(env, spec) {
		if err := e.containers.RemoveEnv(ctx, cliEnv, env.ID, networkName(env)); err != nil {
			errs = append(errs, fmt.Errorf("removing containers: %w", err))
		}
	}
	return errors.Join(errs...)
}

// ServiceView is one service in a status report.
type ServiceView struct {
	Name      string `json:"name"`
	Container string `json:"container,omitempty"`
	State     string `json:"state"`
	PID       int    `json:"pid,omitempty"`
	Alive     bool   `json:"alive"`
	Ready     bool   `json:"ready"`
	Restarts  int    `json:"restarts,omitempty"`
}

// VolumeView is one volume in a status report (PRD 003 FR-11; "volumes" since PRD 014 FR-18).
type VolumeView struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Backend string `json:"backend"`
	Size    int64  `json:"size"`
	Base    string `json:"base,omitempty"`
	Shared  bool   `json:"shared,omitempty"`
}

// StatusView is what `spwn status` reports.
type StatusView struct {
	ID         string            `json:"id"`
	Slug       string            `json:"slug"`
	Label      string            `json:"label,omitempty"`
	Project    string            `json:"project"`
	Worktree   string            `json:"worktree"`
	Branch     string            `json:"branch,omitempty"`
	Parent     string            `json:"parent,omitempty"`
	Children   []string          `json:"children,omitempty"`
	ForkMode   string            `json:"fork_mode,omitempty"`
	Profiles   []string          `json:"profiles,omitempty"`
	State      registry.State    `json:"state"`
	OwnerPID   int               `json:"owner_pid,omitempty"`
	OwnerAlive bool              `json:"owner_alive"`
	Failure    string            `json:"failure,omitempty"`
	Ports      map[string]int    `json:"ports"`
	URLs       map[string]string `json:"urls,omitempty"`
	Services   []ServiceView     `json:"services"`
	Volumes    []VolumeView      `json:"volumes,omitempty"`
	// Lock is the env's place in its repo's env lock (PRD 013 FR-13).
	Lock *LockView `json:"lock"`
	// EnvFile is the env file written at ready (PRD 016 FR-10); nil before the first ready.
	EnvFile *EnvFileView `json:"env_file,omitempty"`
}

// EnvFileView names the env file: its path relative to the worktree (absolute when outside it) and its format.
type EnvFileView struct {
	Path   string `json:"path"`
	Format string `json:"format"`
}

// Status reports the env for id (or slug) or worktree with live process checks folded in. spec may be nil.
func (e *Engine) Status(ctx context.Context, id, worktree string, spec *config.Spec) (*StatusView, error) {
	env, err := e.lookup(ctx, id, worktree)
	if err != nil {
		return nil, err
	}
	return e.view(ctx, env, specFor(spec, env)), nil
}

// SharedChildren returns the shared-worktree children of the env in worktree, for status (PRD 005 FR-7).
func (e *Engine) SharedChildren(ctx context.Context, worktree string) ([]*StatusView, error) {
	env, err := e.lookup(ctx, "", worktree)
	if err != nil {
		return nil, err
	}
	var out []*StatusView
	desc, err := e.descendants(ctx, env)
	if err != nil {
		return nil, err
	}
	for _, c := range desc {
		if c.ForkMode == "shared" && c.Worktree == env.Worktree {
			out = append(out, e.view(ctx, c, nil))
		}
	}
	return out, nil
}

func (e *Engine) view(ctx context.Context, env *registry.Env, spec *config.Spec) *StatusView {
	v := &StatusView{
		ID: env.ID, Slug: env.Slug, Label: env.Label, Project: env.Project, Worktree: env.Worktree, Branch: env.Branch,
		Parent: env.Parent, ForkMode: env.ForkMode, Profiles: env.Profiles, State: env.State, Failure: env.Failure, Ports: env.Ports,
	}
	for _, cid := range env.Children {
		if c, err := e.deps.Store.Get(ctx, cid); err == nil {
			v.Children = append(v.Children, c.Slug)
		}
	}
	if env.Owner != nil {
		v.OwnerPID = env.Owner.PID
		v.OwnerAlive, _ = osproc.Alive(ctx, osproc.Identity{PID: env.Owner.PID, StartTime: env.Owner.StartTime})
	}
	if spec != nil {
		v.URLs = urls(spec, env, e)
	}
	if env.EnvFile != "" {
		v.EnvFile = &EnvFileView{Path: envFileDisplayPath(env), Format: env.EnvFileFormat}
	}
	for _, name := range sortedKeys(env.Services) {
		rec := env.Services[name]
		sv := ServiceView{Name: name, State: rec.State, PID: rec.PID, Restarts: rec.Restarts, Container: rec.ContainerID}
		switch {
		case rec.ContainerID != "":
			running, paused := e.containerState(ctx, nil, rec.ContainerID)
			sv.Alive = running && !paused
		case rec.PID > 0:
			sv.Alive, _ = osproc.Alive(ctx, osproc.Identity{PID: rec.PID, PGID: rec.PGID, StartTime: rec.StartTime})
		}
		sv.Ready = rec.Ready && sv.Alive
		v.Services = append(v.Services, sv)
	}
	if lk, err := e.getLock(ctx, env.Project); err == nil {
		v.Lock = e.lockView(ctx, env, lk)
	} else {
		v.Lock = &LockView{State: LockNone}
	}
	for _, name := range sortedKeys(env.Data) {
		rec := env.Data[name]
		size, _ := fs.Usage(rec.Path)
		v.Volumes = append(v.Volumes, VolumeView{Name: name, Path: rec.Path, Backend: rec.Backend, Size: size,
			Base: env.Bases[name], Shared: rec.Shared})
	}
	return v
}

// List reports every registered env.
func (e *Engine) List(ctx context.Context) ([]*StatusView, error) {
	all, err := e.deps.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].CreatedAt.Before(all[j].CreatedAt) })
	out := make([]*StatusView, 0, len(all))
	for _, env := range all {
		out = append(out, e.view(ctx, env, nil))
	}
	return out, nil
}

// LogsOptions configures Logs.
type LogsOptions struct {
	ID       string
	Worktree string
	Services []string
	Lines    int
	Follow   bool
	Grep     string
}

// Logs writes the env's service logs to w. Process services' logs are files; container services' output comes from
// the runtime (PRD 006 FR-8). It works for stopped envs too, as far as their logs still exist.
func (e *Engine) Logs(ctx context.Context, opts LogsOptions, w io.Writer) error {
	dir := filepath.Join(opts.Worktree, stateDirName)
	env, err := e.lookup(ctx, opts.ID, opts.Worktree)
	if err == nil {
		dir = stateDirOf(env)
	} else if !errors.Is(err, ErrNoEnv) || opts.Worktree == "" {
		return err
	}
	want := map[string]bool{}
	for _, s := range opts.Services {
		want[s] = true
	}
	var containers []drivers.Service
	var files []string
	if env != nil {
		for _, name := range sortedKeys(env.Services) {
			rec := env.Services[name]
			if rec.ContainerID == "" || (len(want) > 0 && !want[name]) {
				continue
			}
			containers = append(containers, recordedContainer(env, name, rec, nil, nil))
		}
	}
	for _, s := range opts.Services {
		if env == nil || env.Services[s].ContainerID == "" {
			files = append(files, s)
		}
	}
	tailFiles := len(containers) == 0 || len(want) == 0 || len(files) > 0
	if len(containers) == 0 {
		return logtail.Tail(ctx, logtail.Options{Dir: filepath.Join(dir, "logs"), Services: opts.Services,
			Lines: opts.Lines, Follow: opts.Follow, Grep: opts.Grep}, w)
	}
	var re *regexp.Regexp
	if opts.Grep != "" {
		if re, err = regexp.Compile(opts.Grep); err != nil {
			return err
		}
	}
	lines := opts.Lines
	if lines == 0 {
		lines = 200
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := make(chan error, len(containers)+1)
	run := func(fn func() error) {
		if opts.Follow {
			wg.Add(1)
			go func() { defer wg.Done(); errs <- fn() }()
			return
		}
		errs <- fn()
	}
	if tailFiles {
		run(func() error {
			return logtail.Tail(ctx, logtail.Options{Dir: filepath.Join(dir, "logs"), Services: files,
				Lines: opts.Lines, Follow: opts.Follow, Grep: opts.Grep}, &lockedWriter{mu: &mu, w: w})
		})
	}
	for _, ds := range containers {
		pw := &prefixWriter{prefix: ds.Name + " | ", mu: &mu, w: w, re: re}
		run(func() error { return e.containers.Logs(ctx, ds, lines, opts.Follow, pw) })
	}
	wg.Wait()
	close(errs)
	var all []error
	for err := range errs {
		if err != nil && ctx.Err() == nil {
			all = append(all, err)
		}
	}
	return errors.Join(all...)
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// prefixWriter writes whole lines with a prefix, filtered by re when set.
type prefixWriter struct {
	prefix string
	mu     *sync.Mutex
	w      io.Writer
	re     *regexp.Regexp
	buf    []byte
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		i := bytes.IndexByte(p.buf, '\n')
		if i < 0 {
			return len(b), nil
		}
		line := p.buf[:i+1]
		if p.re == nil || p.re.Match(line) {
			p.mu.Lock()
			_, err := io.WriteString(p.w, p.prefix+string(line))
			p.mu.Unlock()
			if err != nil {
				return len(b), err
			}
		}
		p.buf = p.buf[i+1:]
	}
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}
