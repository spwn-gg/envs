package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"syscall"
	"time"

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
	}
	return e.downOne(ctx, env, specFor(opts.Spec, env), opts)
}

func (e *Engine) downOne(ctx context.Context, env *registry.Env, spec *config.Spec, opts DownOptions) error {
	// 1. teardown hooks run while services are still up (spec: "before services stop on down").
	if spec != nil && !opts.Force && len(spec.Hooks[config.HookTeardown]) > 0 {
		wc, err := e.newWorldContext(ctx, spec, env, opts.Caller)
		if err != nil {
			return &StepError{Step: "teardown", Err: err}
		}
		list, err := e.renderHooks(spec, wc, config.HookTeardown)
		if err != nil {
			return &StepError{Step: "teardown", Err: err}
		}
		if err := e.execHooks(ctx, spec, wc, config.HookTeardown, list, opts.Log); err != nil {
			return fmt.Errorf("%w (env left running; fix the hook or use down --force)", err)
		}
	}

	// 2. a live foreground owner stops its own services.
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

	// 3. stop whatever is still alive, dependents first, verifying identity so a reused pid is never signalled.
	if err := e.stopRecorded(ctx, spec, env, opts.Log); err != nil {
		return err
	}

	// 4. data, then the worktree of a clone-mode child (PRD 005 FR-13).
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

	// 5. forget the env and unlink it from its parent.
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
	logf(opts.Log, "down     %s (ports %d-%d freed)", env.Slug, env.PortBase, env.PortBase+env.PortCount-1)
	return nil
}

func (e *Engine) stopRecorded(ctx context.Context, spec *config.Spec, env *registry.Env, logw io.Writer) error {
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
		if !ok || rec.PGID == 0 {
			continue
		}
		id := osproc.Identity{PID: rec.PID, PGID: rec.PGID, StartTime: rec.StartTime}
		ds := drivers.Service{Name: name, EnvID: env.ID, ID: id, StopSignal: "SIGTERM", StopTimeout: 10 * time.Second}
		if spec != nil {
			if svc, ok := spec.Services[name]; ok {
				ds.StopSignal, ds.StopTimeout = svc.StopSignal, svc.StopTimeout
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
	return errors.Join(errs...)
}

// ServiceView is one service in a status report.
type ServiceView struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	PID      int    `json:"pid,omitempty"`
	Alive    bool   `json:"alive"`
	Ready    bool   `json:"ready"`
	Restarts int    `json:"restarts,omitempty"`
}

// DataView is one data entry in a status report (PRD 003 FR-11).
type DataView struct {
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
	State      registry.State    `json:"state"`
	OwnerPID   int               `json:"owner_pid,omitempty"`
	OwnerAlive bool              `json:"owner_alive"`
	Failure    string            `json:"failure,omitempty"`
	Ports      map[string]int    `json:"ports"`
	URLs       map[string]string `json:"urls,omitempty"`
	Services   []ServiceView     `json:"services"`
	Data       []DataView        `json:"data,omitempty"`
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
		Parent: env.Parent, ForkMode: env.ForkMode, State: env.State, Failure: env.Failure, Ports: env.Ports,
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
	for _, name := range sortedKeys(env.Services) {
		rec := env.Services[name]
		sv := ServiceView{Name: name, State: rec.State, PID: rec.PID, Restarts: rec.Restarts}
		if rec.PID > 0 {
			sv.Alive, _ = osproc.Alive(ctx, osproc.Identity{PID: rec.PID, PGID: rec.PGID, StartTime: rec.StartTime})
		}
		sv.Ready = rec.Ready && sv.Alive
		v.Services = append(v.Services, sv)
	}
	for _, name := range sortedKeys(env.Data) {
		rec := env.Data[name]
		size, _ := fs.Usage(rec.Path)
		v.Data = append(v.Data, DataView{Name: name, Path: rec.Path, Backend: rec.Backend, Size: size,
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

// Logs writes the env's service logs to w. It reads files only and works for stopped envs too.
func (e *Engine) Logs(ctx context.Context, opts LogsOptions, w io.Writer) error {
	dir := filepath.Join(opts.Worktree, stateDirName)
	if env, err := e.lookup(ctx, opts.ID, opts.Worktree); err == nil {
		dir = stateDirOf(env)
	} else if !errors.Is(err, ErrNoEnv) || opts.Worktree == "" {
		return err
	}
	return logtail.Tail(ctx, logtail.Options{
		Dir: filepath.Join(dir, "logs"), Services: opts.Services,
		Lines: opts.Lines, Follow: opts.Follow, Grep: opts.Grep,
	}, w)
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}
