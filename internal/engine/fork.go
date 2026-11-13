package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/data"
	"github.com/spwn-gg/envs/internal/data/fs"
	"github.com/spwn-gg/envs/internal/data/pg"
	"github.com/spwn-gg/envs/internal/registry"
	"github.com/spwn-gg/envs/internal/template"
	"github.com/spwn-gg/envs/internal/worktree"
)

// Fork copies the parent env's whole world (volumes, worktree, new ports and URLs) into a child env and brings
// the child up, returning the session this process owns for it (PRD 005).
func (e *Engine) Fork(ctx context.Context, opts ForkOptions) (*Session, *ForkResult, error) {
	parent, err := e.lookup(ctx, opts.Parent.ID, opts.Parent.Worktree)
	if err != nil {
		return nil, nil, err
	}
	parked := parent.Parked()
	if parked {
		// A parked env forks into a parked child (PRD 013 FR-10), unless its lock was taken from it (FR-6).
		lk, err := e.getLock(ctx, parent.Project)
		if err != nil {
			return nil, nil, err
		}
		if lk.Loss(parent.ID) != nil {
			return nil, nil, e.parkedError(ctx, parent)
		}
	} else if parent.State != registry.StateRunning && parent.State != registry.StateDegraded {
		return nil, nil, fmt.Errorf("env %s is %s; only a running, degraded or parked env can be forked", parent.Slug, parent.State)
	}
	if err := e.checkNotFrozen(ctx, parent, opts.Caller.Environ); err != nil {
		return nil, nil, err
	}
	pspec := specFor(opts.Spec, parent)
	if pspec == nil {
		return nil, nil, errors.New("fork: no spec")
	}
	if err := CheckSupported(pspec); err != nil {
		return nil, nil, err
	}
	if err := e.checkRuntime(ctx, pspec, opts.Caller); err != nil {
		return nil, nil, err
	}
	mode := opts.Worktree
	if mode == "" {
		mode = pspec.Fork.Worktree
	}
	switch mode {
	case "clone", "shared":
	case "branch":
		return nil, nil, fmt.Errorf("--worktree branch: %w (arrives with R19)", ErrUnsupported)
	default:
		return nil, nil, fmt.Errorf("--worktree %q: want clone or shared", mode)
	}
	for _, n := range pspec.VolumeNames() {
		// Stopping a service on purpose needs its supervisor's cooperation, which only a session this process
		// keeps can give (PRD 007 FR-13).
		if pspec.Volumes[n].Quiesce == "stop" && e.session(parent.ID) == nil && !parked {
			return nil, nil, fmt.Errorf("volumes.%s: quiesce = \"stop\" needs the env to be supervised by the daemon; it is %w for an env a foreground process owns (use \"pause\")", n, ErrUnsupported)
		}
	}

	child, err := e.allocateChild(ctx, pspec, parent, mode, opts.Label)
	if err != nil {
		return nil, nil, err
	}
	// Until the child owns its data, any failure removes every trace of it (PRD 005 FR-11).
	committed := false
	defer func() {
		if !committed {
			e.abandonChild(context.Background(), parent, child, opts.Caller)
		}
	}()

	pwc, err := e.newWorldContext(ctx, pspec, parent, opts.Caller)
	if err != nil {
		return nil, nil, &StepError{Step: "fork", Err: err}
	}
	if list, err := e.renderHooks(pspec, pwc, config.HookPreFork, pspec.Hooks[config.HookPreFork]...); err != nil {
		return nil, nil, &StepError{Step: "pre_fork", Err: err}
	} else if len(list) > 0 {
		if err := e.execHooks(ctx, pspec, pwc, config.HookPreFork, list, opts.Log); err != nil {
			return nil, nil, err
		}
	}

	// The worktree is copied before the pause: services rarely write to it, and copying node_modules inside the
	// pause would multiply it (PRD 005 decision).
	if mode == "clone" {
		be, err := e.backend(ctx, filepath.Dir(parent.Worktree))
		if err != nil {
			return nil, nil, &StepError{Step: "fork worktree", Err: err}
		}
		if be.Kind() == fs.KindCopy {
			warnFullCopy(opts.Log, filepath.Dir(parent.Worktree), "the worktree clone", parent.Worktree)
		}
		branch, err := template.Render(pspec.Fork.Branch, map[string]string{
			"env.slug": child.Slug, "env.id": child.ID, "env.parent": parent.ID, "name": pspec.Name,
		})
		if err != nil {
			return nil, nil, &StepError{Step: "fork worktree", Err: fmt.Errorf("fork.branch: %w", err)}
		}
		res, err := worktree.Clone(ctx, worktree.CloneRequest{Parent: parent.Worktree, Dst: child.Worktree, Branch: branch,
			CopyTree: be.Clone, KeepState: []string{"hooks"}, Env: opts.Caller.Environ})
		if err != nil {
			return nil, nil, &StepError{Step: "fork worktree", Err: err}
		}
		child.Branch, child.BranchBase = res.Branch, res.Base
		if _, err := e.update(ctx, child.ID, func(r *registry.Env) { r.Branch, r.BranchBase = res.Branch, res.Base }); err != nil {
			return nil, nil, err
		}
		logf(opts.Log, "fork     %s -> %s (clone)  worktree %s  branch %s", parent.Slug, child.Slug, child.Worktree, branch)
		failpoint(ctx, opts.Caller, "fork-worktree")
	} else {
		logf(opts.Log, "fork     %s -> %s (shared worktree)", parent.Slug, child.Slug)
	}

	// Data: one capture of every copied entry, with the parent paused once at most.
	child.Data = map[string]registry.DataRecord{}
	child.Bases = map[string]string{}
	var copied, emptied []string
	for _, n := range sortedKeys(parent.Data) {
		rec := parent.Data[n]
		v := pspec.Volumes[n]
		strategy := "auto"
		if v != nil {
			strategy = v.Fork
		}
		switch strategy {
		case "shared":
			child.Data[n] = registry.DataRecord{Path: rec.Path, Backend: rec.Backend, Shared: true}
		case "empty":
			child.Data[n] = registry.DataRecord{Path: filepath.Join(child.DataRoot, n), Backend: rec.Backend}
			child.Bases[n] = "empty"
			emptied = append(emptied, n)
		default: // auto, snapshot, clone, copy
			child.Data[n] = registry.DataRecord{Path: filepath.Join(child.DataRoot, n), Backend: rec.Backend}
			if strategy == "copy" {
				child.Data[n] = registry.DataRecord{Path: child.Data[n].Path, Backend: string(fs.KindCopy)}
			}
			copied = append(copied, n)
		}
	}
	paused, err := e.capture(ctx, captureSpec{spec: pspec, env: parent, urls: dataURLs(pwc), entries: copied,
		dstRoot: child.DataRoot, dstIsRoot: true, pause: true, caller: opts.Caller, log: opts.Log, stall: "fork-paused"})
	if err != nil {
		return nil, nil, &StepError{Step: "fork data", Err: err}
	}
	if len(copied) > 0 {
		logf(opts.Log, "pause    %v  %d ms", copied, paused.Milliseconds())
	}
	if len(copied) == 0 && len(child.Data) > 0 {
		if be, err := e.backend(ctx, e.deps.DataRoot); err == nil {
			_ = be.CreateRoot(ctx, child.DataRoot)
		}
	}
	for _, n := range copied {
		if pg.IsCluster(child.Data[n].Path) {
			if err := pg.CleanCopy(child.Data[n].Path); err != nil {
				return nil, nil, &StepError{Step: "fork data", Err: err}
			}
		}
	}
	for _, n := range emptied {
		if err := os.MkdirAll(child.Data[n].Path, 0o755); err != nil {
			return nil, nil, &StepError{Step: "fork data", Err: err}
		}
	}
	if len(emptied) > 0 {
		// Migrations must re-run on the emptied entries (PRD 005 FR-5).
		_ = copyHooksDir(ctx, "", filepath.Join(child.DataRoot, data.HooksDir))
	}

	// Fork point: the child's own base, so its reset returns here (PRD 005 FR-8). The child is not running yet,
	// so nothing is paused.
	if len(copied) > 0 {
		if err := e.saveForkPoint(ctx, pspec, child, copied, opts); err != nil {
			return nil, nil, &StepError{Step: "fork point", Err: err}
		}
	}
	if _, err := e.update(ctx, child.ID, func(r *registry.Env) { r.Data, r.Bases = child.Data, child.Bases }); err != nil {
		return nil, nil, err
	}
	committed = true

	// The child comes up like up, with post_fork before infra services (PRD 005 FR-9).
	cspec := specFor(pspec, child)
	res := &ForkResult{ID: child.ID, Slug: child.Slug, Parent: parent.ID, Label: child.Label, Worktree: child.Worktree,
		Branch: child.Branch, Ports: child.Ports, URLs: urls(cspec, child, e), PauseMS: paused.Milliseconds()}
	if parked {
		// The child's lifecycle (post_fork onwards) runs when it first gets the lock.
		child, err = e.update(ctx, child.ID, func(r *registry.Env) {
			r.State, r.StoppedReason, r.Owner = registry.StateStopped, registry.StoppedLock, nil
			r.PendingHooks = []string{string(config.HookPostFork)}
		})
		if err != nil {
			return nil, nil, err
		}
		if lk, err := e.getLock(ctx, child.Project); err == nil {
			res.Lock = e.lockView(ctx, child, lk)
		}
		logf(opts.Log, "parked   %s: its parent is parked; `spwn lock --env %s` starts it", child.Slug, child.Slug)
		return nil, res, nil
	}
	s := e.newSession(cspec, child, opts.Log)
	err = s.run(ctx, opts.Caller, lifecycle{skipCreate: !pspec.Fork.RerunCreate, postFork: true})
	if lockOn(pspec) {
		if lk, lerr := e.getLock(ctx, child.Project); lerr == nil {
			fresh := s.Env()
			res.Lock = e.lockView(ctx, &fresh, lk)
		}
	}
	return s, res, err
}

// allocateChild registers the child: new id, slug and port block, its worktree and state directory, and links it
// into the parent's children, all under the registry lock (PRD 005 FR-2).
func (e *Engine) allocateChild(ctx context.Context, spec *config.Spec, parent *registry.Env, mode, label string) (*registry.Env, error) {
	release, err := e.deps.Store.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	all, err := e.deps.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	// The registry lock is held, so concurrent forks cannot both take the last slot.
	if err := checkMaxForks(spec, all, parent); err != nil {
		return nil, err
	}
	if err := checkMaxEnvs(spec, all, ""); err != nil {
		return nil, err
	}
	child := e.newEnv(spec, all, e.deps.Clock.Now())
	child.Parent, child.Label, child.ForkMode = parent.ID, label, mode
	child.Profiles = append([]string(nil), parent.Profiles...) // a fork keeps its parent's selection (PRD 014 FR-20)
	if mode == "clone" {
		child.Worktree = worktree.Sibling(parent.Worktree, child.Slug)
		child.StateDir = filepath.Join(child.Worktree, stateDirName)
	} else {
		child.Worktree = parent.Worktree
		child.StateDir = filepath.Join(parent.Worktree, stateDirName, "forks", child.Slug)
	}
	if err := e.assignPorts(ctx, spec, child, all); err != nil {
		return nil, err
	}
	child.State = registry.StateAllocating
	self := e.deps.Self
	child.Owner = &self
	if err := e.deps.Store.Put(ctx, child); err != nil {
		return nil, err
	}
	if mode == "clone" {
		if err := e.deps.Store.Index(ctx, child.Worktree, child.ID); err != nil {
			return nil, err
		}
	}
	p, err := e.deps.Store.Get(ctx, parent.ID)
	if err != nil {
		return nil, err
	}
	p.Children = append(p.Children, child.ID)
	p.UpdatedAt = e.deps.Clock.Now()
	if err := e.deps.Store.Put(ctx, p); err != nil {
		return nil, err
	}
	return child, nil
}

// saveForkPoint snapshots the child's freshly copied data as fork@<child-id>.
func (e *Engine) saveForkPoint(ctx context.Context, spec *config.Spec, child *registry.Env, entries []string, opts ForkOptions) error {
	st := e.store(spec.Name)
	staging, err := st.Staging()
	if err != nil {
		return err
	}
	if _, err := e.capture(ctx, captureSpec{spec: spec, env: child, entries: entries, dstRoot: staging,
		caller: opts.Caller, log: opts.Log}); err != nil {
		_ = fs.NewCopy().Destroy(context.Background(), staging)
		st.Abandon(staging)
		return err
	}
	size, _ := fs.Usage(staging)
	be, _ := e.backend(ctx, e.deps.DataRoot)
	id := data.KindFork + "@" + child.ID
	if err := st.Publish(staging, data.Meta{ID: id, Kind: data.KindFork, Name: data.KindFork, Created: e.deps.Clock.Now(),
		Entries: entries, Backend: string(be.Kind()), Size: size, Env: child.ID}); err != nil {
		_ = fs.NewCopy().Destroy(context.Background(), staging)
		st.Abandon(staging)
		return err
	}
	for _, n := range entries {
		child.Bases[n] = id
	}
	return nil
}

// abandonChild removes a child that never got its own data: record, parent link, worktree, branch, data, fork point.
func (e *Engine) abandonChild(ctx context.Context, parent, child *registry.Env, caller Caller) {
	if child.ForkMode == "clone" && child.Branch != "" {
		_, _ = worktree.Remove(ctx, child.Worktree, child.Branch, child.BranchBase, true, caller.Environ)
	}
	if child.ForkMode == "shared" {
		_ = os.RemoveAll(child.StateDir)
	}
	_ = e.destroyData(ctx, child, nil)
	_ = e.deps.Store.Delete(ctx, child.ID)
	_, _ = e.update(ctx, parent.ID, func(p *registry.Env) {
		p.Children = slices.DeleteFunc(p.Children, func(id string) bool { return id == child.ID })
	})
}
