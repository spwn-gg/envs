package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/data"
	"github.com/spwn-gg/envs/internal/data/fs"
	"github.com/spwn-gg/envs/internal/hooks"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/registry"
)

// snapshotHook is the pseudo hook point golden-snapshot steps run under.
const snapshotHook config.HookPoint = "snapshot"

// ensureGolden returns the id of golden snapshot name for the spec's current inputs, building it (and its from
// chain) if needed (PRD 004 FR-1 to FR-7).
func (e *Engine) ensureGolden(ctx context.Context, spec *config.Spec, name string, caller Caller, log io.Writer) (string, error) {
	snap, ok := spec.Snapshots[name]
	if !ok {
		return "", &StepError{Step: "data", Err: fmt.Errorf("no [snapshots.%s]", name)}
	}
	fromID := ""
	if snap.From != "" && snap.From != "empty" {
		var err error
		if fromID, err = e.ensureGolden(ctx, spec, snap.From, caller, log); err != nil {
			return "", err
		}
	}
	hash, err := data.GoldenHash(spec, name, fromID)
	if err != nil {
		return "", &StepError{Step: "snapshot " + name, Err: err}
	}
	id := name + "@" + hash
	st := e.store(spec.Name)
	if _, err := st.Get(id); err == nil {
		return id, nil
	}
	if snap.Stale == "use" {
		if vs, _ := st.Versions(data.KindGolden, name); len(vs) > 0 {
			old := vs[len(vs)-1].ID
			logf(log, "warning: snapshot %s inputs changed; using %s (stale = \"use\")", name, old)
			return old, nil
		}
	}
	release, err := st.Lock(ctx, name)
	if err != nil {
		return "", &StepError{Step: "snapshot " + name, Err: err}
	}
	defer release()
	if _, err := st.Get(id); err == nil {
		return id, nil // another process built it while we waited
	}
	e.reapBuilds(ctx, spec, name, log)
	if err := e.buildGolden(ctx, spec, name, id, fromID, caller, log); err != nil {
		return "", err
	}
	e.pruneGolden(ctx, spec, name, log)
	return id, nil
}

// buildGolden builds snapshot id in a throwaway env: data from fromID (or empty), the snapshot's services, provision
// hooks, steps, pre_snapshot hooks, a clean stop, and a crash-safe publish (PRD 004 FR-3, NFR-2).
func (e *Engine) buildGolden(ctx context.Context, spec *config.Spec, name, id, fromID string, caller Caller, log io.Writer) error {
	step := "snapshot " + name
	snap := spec.Snapshots[name]
	captured := data.Captured(spec, name)
	logf(log, "snapshot building %s", id)
	begin := time.Now()

	bspec := buildSpec(spec, name, captured)
	env, err := e.allocateBuild(ctx, bspec, name)
	if err != nil {
		return &StepError{Step: step, Err: err}
	}
	s := e.newSession(bspec, env, log)
	// The build env's containers and network are removed the way `down` removes them (PRD 006 FR-16): a stop
	// alone leaves the env's network behind, which `doctor` then reports as orphaned.
	removeContainers := func(ctx context.Context) {
		if envHasContainers(env, bspec) {
			_ = e.containers.RemoveEnv(ctx, caller.Environ, env.ID, networkName(env))
		}
	}
	cleanup := func() {
		bg := context.Background()
		s.log = nil // the throwaway env's slug means nothing to the user
		_ = s.Stop(bg)
		removeContainers(bg)
		_ = e.destroyData(bg, env, nil)
		_ = e.deps.Store.Delete(bg, env.ID)
	}

	// Seed the build root from the base snapshot, if any.
	if fromID != "" {
		be, err := e.backend(ctx, filepath.Dir(env.DataRoot))
		if err == nil {
			err = be.Clone(ctx, e.store(spec.Name).Path(fromID), env.DataRoot)
		}
		if err != nil {
			cleanup()
			return &StepError{Step: step, Err: fmt.Errorf("cloning base %s: %w", fromID, err)}
		}
		_ = os.Remove(filepath.Join(env.DataRoot, "snapshot.json"))
	}
	if err := s.run(ctx, caller, lifecycle{skipCreate: true}); err != nil {
		cleanup()
		return &StepError{Step: step, Err: err}
	}
	if len(snap.Steps) > 0 {
		var list []hooks.Hook
		for i, run := range snap.Steps {
			r, err := s.wc.render(run, nil)
			if err != nil {
				cleanup()
				return &StepError{Step: step, Err: fmt.Errorf("steps[%d]: %w", i, err)}
			}
			list = append(list, hooks.Hook{Name: "step " + strconv.Itoa(i+1), Run: r, Dir: spec.Root,
				Timeout: time.Hour, OnFail: hooks.OnFailAbort})
		}
		if err := e.execHooks(ctx, bspec, s.wc, snapshotHook, list, log); err != nil {
			cleanup()
			return err
		}
	}
	// pre_snapshot hooks (vacuum, truncate logs) need the services up, so they run before the stop.
	if err := s.runHooks(ctx, config.HookPreSnapshot); err != nil {
		cleanup()
		return err
	}
	if err := s.Stop(ctx); err != nil {
		cleanup()
		return &StepError{Step: step, Err: err}
	}
	removeContainers(ctx)

	st := e.store(spec.Name)
	staging, err := st.Staging()
	if err != nil {
		cleanup()
		return &StepError{Step: step, Err: err}
	}
	be, err := e.backend(ctx, e.deps.DataRoot)
	if err == nil {
		if be.Atomic() {
			if err = be.Clone(ctx, env.DataRoot, staging); err == nil {
				err = be.Destroy(ctx, env.DataRoot)
			}
		} else {
			err = os.Rename(env.DataRoot, staging) // builds/ and snapshots/ share data_root's filesystem
		}
	}
	if err == nil {
		err = pruneRoot(staging, captured)
	}
	var size int64
	if err == nil {
		size, _ = fs.Usage(staging)
		err = st.Publish(staging, data.Meta{ID: id, Kind: data.KindGolden, Name: name, Created: e.deps.Clock.Now(),
			Entries: captured, Backend: string(be.Kind()), From: fromID, Hash: strings.TrimPrefix(id, name+"@"), Size: size})
	}
	if err != nil {
		_ = fs.NewCopy().Destroy(context.Background(), staging)
		st.Abandon(staging)
		cleanup()
		return &StepError{Step: step, Err: err}
	}
	env.DataRoot = "" // published; nothing left to destroy
	_ = e.deps.Store.Delete(context.Background(), env.ID)
	logf(log, "snapshot built %s in %s (%s)", id, time.Since(begin).Round(100*time.Millisecond), humanBytes(size))
	return nil
}

// reapBuilds tears down build envs of this snapshot left by a process that died mid-build (kill -9). The caller
// holds the snapshot's build lock, so no live build of it can be running.
func (e *Engine) reapBuilds(ctx context.Context, spec *config.Spec, name string, log io.Writer) {
	all, err := e.deps.Store.List(ctx)
	if err != nil {
		return
	}
	for _, env := range all {
		if env.Project != spec.Name || env.Label != "build "+name {
			continue
		}
		if env.Owner != nil {
			if alive, _ := osproc.Alive(ctx, osproc.Identity{PID: env.Owner.PID, StartTime: env.Owner.StartTime}); alive {
				continue
			}
		}
		logf(log, "snapshot removing an interrupted build of %s (%s)", name, env.Slug)
		_ = e.stopRecorded(ctx, buildSpec(spec, name, data.Captured(spec, name)), env, nil, nil)
		_ = e.destroyData(ctx, env, nil)
		_ = e.deps.Store.Delete(ctx, env.ID)
	}
}

// buildSpec is the spec a golden build runs: only the captured volumes (seeded from the base, never from the
// snapshot being built), the snapshot's services, and provision and pre_snapshot hooks.
func buildSpec(spec *config.Spec, name string, captured []string) *config.Spec {
	b := *spec
	snap := spec.Snapshots[name]
	// Every volume exists in the build env (services may use any of them); only the captured ones are kept.
	b.Volumes = map[string]*config.Volume{}
	for n, orig := range spec.Volumes {
		v := *orig
		v.Source = "empty" // the build root is pre-seeded from the base snapshot when there is one
		b.Volumes[n] = &v
	}
	want := map[string]bool{}
	if len(snap.Services) > 0 {
		for _, n := range snap.Services {
			want[n] = true
		}
	} else {
		// The parser fills the default (owners of the captured volumes and their dependencies); a spec built by
		// hand may leave it empty, so derive the same set here.
		var visit func(n string)
		visit = func(n string) {
			svc, ok := spec.Services[n]
			if !ok || want[n] {
				return
			}
			want[n] = true
			for _, d := range svc.DependsOn {
				visit(d)
			}
		}
		for _, n := range captured {
			if v := spec.Volumes[n]; v != nil && v.Service != "" {
				visit(v.Service)
			}
		}
	}
	hookNames := map[string]bool{}
	for _, h := range spec.Hooks[config.HookProvision] {
		hookNames[h.Name] = true
	}
	b.Services = map[string]*config.Service{}
	for n := range want {
		if svc, ok := spec.Services[n]; ok {
			cp := *svc
			var deps []string
			for _, d := range svc.DependsOn {
				if want[d] || hookNames[d] {
					deps = append(deps, d)
				}
			}
			cp.DependsOn = deps
			b.Services[n] = &cp
		}
	}
	var provision []config.Hook
	for _, h := range spec.Hooks[config.HookProvision] {
		cp := h
		cp.DependsOn = nil
		for _, d := range h.DependsOn {
			if want[d] {
				cp.DependsOn = append(cp.DependsOn, d)
			}
		}
		provision = append(provision, cp)
	}
	b.Hooks = map[config.HookPoint][]config.Hook{
		config.HookProvision:   provision,
		config.HookPreSnapshot: spec.Hooks[config.HookPreSnapshot],
	}
	return &b
}

// allocateBuild registers a throwaway env for a golden build: its own ports and data root, a state directory under
// the worktree's .spwn/snapshot-<name>/ (so build logs are easy to find), and no worktree index entry.
func (e *Engine) allocateBuild(ctx context.Context, spec *config.Spec, name string) (*registry.Env, error) {
	release, err := e.deps.Store.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	all, err := e.deps.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	env := e.newEnv(spec, all, e.deps.Clock.Now())
	env.DataRoot = filepath.Join(e.deps.DataRoot, "builds", env.ID)
	env.StateDir = filepath.Join(spec.Root, stateDirName, "snapshot-"+name)
	env.Label = "build " + name
	_ = os.RemoveAll(filepath.Join(env.StateDir, "hooks"))
	if err := e.assignPorts(ctx, spec, env, all); err != nil {
		return nil, err
	}
	env.State = registry.StateAllocating
	self := e.deps.Self
	env.Owner = &self
	if err := e.deps.Store.Put(ctx, env); err != nil {
		return nil, err
	}
	return env, nil
}

// pruneGolden applies keep, never removing a snapshot that a live env uses as a base (PRD 004 FR-7).
func (e *Engine) pruneGolden(ctx context.Context, spec *config.Spec, name string, log io.Writer) {
	inUse := map[string]bool{}
	if all, err := e.deps.Store.List(ctx); err == nil {
		for _, env := range all {
			for _, b := range env.Bases {
				inUse[b] = true
			}
		}
	}
	keep := spec.Snapshots[name].Keep
	if keep <= 0 {
		keep = 3
	}
	removed, err := e.store(spec.Name).Prune(name, keep, inUse, func(p string) error { return fs.NewCopy().Destroy(ctx, p) })
	if err != nil {
		logf(log, "warning: pruning snapshots: %v", err)
	}
	for _, id := range removed {
		logf(log, "snapshot removed %s (keep = %d)", id, keep)
	}
}

// SaveOptions configures Save.
type SaveOptions struct {
	Caller Caller
	Spec   *config.Spec
	Target Target
	// Name defaults to "save".
	Name string
	Log  io.Writer
}

// Save captures a running env's data as <name>@<n>, pausing the data owners together, and leaves the env running
// (PRD 004 FR-9).
func (e *Engine) Save(ctx context.Context, opts SaveOptions) (data.Meta, error) {
	env, err := e.lookup(ctx, opts.Target.ID, opts.Target.Worktree)
	if err != nil {
		return data.Meta{}, err
	}
	if err := e.checkNotFrozen(ctx, env, opts.Caller.Environ); err != nil {
		return data.Meta{}, err
	}
	spec := specFor(opts.Spec, env)
	entries := ownedEntries(env)
	if len(entries) == 0 {
		return data.Meta{}, errors.New("this env has no volumes to snapshot")
	}
	for _, n := range entries {
		if !exists(env.Data[n].Path) {
			return data.Meta{}, fmt.Errorf("env %s is %s and volumes.%s does not exist yet; bring it up first", env.Slug, env.State, n)
		}
	}
	name := opts.Name
	if name == "" {
		name = "save"
	}
	wc, err := e.newWorldContext(ctx, spec, env, opts.Caller)
	if err != nil {
		return data.Meta{}, err
	}
	if list, err := e.renderHooks(spec, wc, config.HookPreSnapshot, spec.Hooks[config.HookPreSnapshot]...); err != nil {
		return data.Meta{}, err
	} else if len(list) > 0 {
		if err := e.execHooks(ctx, spec, wc, config.HookPreSnapshot, list, opts.Log); err != nil {
			return data.Meta{}, err
		}
	}
	st := e.store(env.Project)
	release, err := st.Lock(ctx, name)
	if err != nil {
		return data.Meta{}, err
	}
	defer release()
	id, err := st.NextSave(name)
	if err != nil {
		return data.Meta{}, err
	}
	staging, err := st.Staging()
	if err != nil {
		return data.Meta{}, err
	}
	paused, err := e.capture(ctx, captureSpec{spec: spec, env: env, urls: dataURLs(wc), entries: entries,
		dstRoot: staging, pause: true, caller: opts.Caller, log: opts.Log, stall: "save-paused"})
	if err != nil {
		_ = fs.NewCopy().Destroy(context.Background(), staging)
		st.Abandon(staging)
		return data.Meta{}, err
	}
	size, _ := fs.Usage(staging)
	be, _ := e.backend(ctx, e.deps.DataRoot)
	meta := data.Meta{ID: id, Kind: data.KindSave, Name: name, Created: e.deps.Clock.Now(), Entries: entries,
		Backend: string(be.Kind()), Size: size, Env: env.ID}
	if err := st.Publish(staging, meta); err != nil {
		_ = fs.NewCopy().Destroy(context.Background(), staging)
		st.Abandon(staging)
		return data.Meta{}, err
	}
	logf(opts.Log, "snapshot saved %s (%s, pause %d ms)", id, humanBytes(size), paused.Milliseconds())
	return meta, nil
}

// SnapshotView is one snapshot in `spwn snapshot --list`.
type SnapshotView struct {
	data.Meta
	// UsedBy lists the slugs of live envs using it as a base.
	UsedBy []string `json:"used_by,omitempty"`
}

// Snapshots lists the project's snapshots (PRD 004 FR-13).
func (e *Engine) Snapshots(ctx context.Context, project string) ([]SnapshotView, error) {
	metas, err := e.store(project).List()
	if err != nil {
		return nil, err
	}
	users := map[string][]string{}
	if all, err := e.deps.Store.List(ctx); err == nil {
		for _, env := range all {
			seen := map[string]bool{}
			for _, b := range env.Bases {
				if !seen[b] {
					users[b] = append(users[b], env.Slug)
					seen[b] = true
				}
			}
		}
	}
	out := make([]SnapshotView, 0, len(metas))
	for _, m := range metas {
		out = append(out, SnapshotView{Meta: m, UsedBy: users[m.ID]})
	}
	return out, nil
}

// ResetOptions configures Reset.
type ResetOptions struct {
	Caller Caller
	Spec   *config.Spec
	Target Target
	// To restores this snapshot instead of each entry's base.
	To  string
	Log io.Writer
	// OwnerWait bounds how long Reset waits for a live owner to exit; default 60s.
	OwnerWait time.Duration
}

// takeoverFile marks an env as taken over by another spwn process, so its old owner can say why it stopped.
const takeoverFile = "takeover"

// TakenOverBy reports the pid that took env over from this process, if any (PRD 004 FR-11).
func TakenOverBy(env registry.Env) (int, bool) {
	b, err := os.ReadFile(filepath.Join(stateDirOf(&env), takeoverFile))
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid, err == nil
}

// Reset restores the env's data to its bases (or to opts.To), then brings it back up with post_reset hooks, and
// returns the session this process now owns (PRD 004 FR-10, FR-11).
func (e *Engine) Reset(ctx context.Context, opts ResetOptions) (*Session, error) {
	env, err := e.lookup(ctx, opts.Target.ID, opts.Target.Worktree)
	if err != nil {
		return nil, err
	}
	if err := e.checkNotFrozen(ctx, env, opts.Caller.Environ); err != nil {
		return nil, err
	}
	spec := specFor(opts.Spec, env)
	if err := CheckSupported(spec, ""); err != nil {
		return nil, err
	}
	if err := e.checkRuntime(ctx, spec, opts.Caller); err != nil {
		return nil, err
	}
	st := e.store(env.Project)

	// Decide what each entry is restored to, and check it all exists before touching anything.
	targets := map[string]string{}
	if opts.To != "" {
		meta, err := st.Get(opts.To)
		if err != nil {
			return nil, fmt.Errorf("--to %s: %w", opts.To, err)
		}
		for _, n := range meta.Entries {
			if rec, ok := env.Data[n]; ok && !rec.Shared {
				targets[n] = opts.To
			}
		}
	} else {
		for _, n := range ownedEntries(env) {
			b := env.Bases[n]
			if b == "" {
				// Never materialized (an up that failed early): its base is its source.
				b = "empty"
				if v := spec.Volumes[n]; v != nil && v.SourceSnapshot() != "" {
					id, err := e.ensureGolden(ctx, spec, v.SourceSnapshot(), opts.Caller, opts.Log)
					if err != nil {
						return nil, err
					}
					b = id
				}
			}
			targets[n] = b
		}
	}
	for n, rec := range env.Data {
		if rec.Shared {
			logf(opts.Log, "warning: volumes.%s is shared with the parent and is not reset", n)
		}
	}
	for n, id := range targets {
		if id == "empty" {
			continue
		}
		if _, err := st.Get(id); err != nil {
			return nil, fmt.Errorf("volumes.%s: base %s is gone; choose another with --to (see `spwn snapshot --list`): %w", n, id, err)
		}
	}

	// An env this process supervises is reset in place (PRD 007 FR-14); one a foreground process owns is taken
	// over (PRD 004 FR-11).
	if err := e.releaseIfMine(ctx, env); err != nil {
		return nil, err
	}
	if err := e.takeOver(ctx, env, opts.OwnerWait, opts.Log); err != nil {
		return nil, err
	}
	defer os.Remove(filepath.Join(stateDirOf(env), takeoverFile))
	if fresh, err := e.deps.Store.Get(ctx, env.ID); err == nil {
		env = fresh
	}
	if err := e.stopRecorded(ctx, spec, env, opts.Caller.Environ, opts.Log); err != nil {
		return nil, err
	}

	// Restore.
	be, err := e.backend(ctx, e.deps.DataRoot)
	if err != nil {
		return nil, err
	}
	for _, n := range sortedKeys(targets) {
		rec, id := env.Data[n], targets[n]
		ebe, err := entryBackend(be, rec)
		if err != nil {
			return nil, err
		}
		if err := ebe.Destroy(ctx, rec.Path); err != nil {
			return nil, fmt.Errorf("resetting %s: %w", n, err)
		}
		if id == "empty" {
			err = os.MkdirAll(rec.Path, 0o755)
		} else {
			err = ebe.Clone(ctx, filepath.Join(st.Path(id), n), rec.Path)
		}
		if err != nil {
			return nil, fmt.Errorf("resetting %s to %s: %w", n, id, err)
		}
		logf(opts.Log, "reset    %s to %s", n, id)
	}
	hooksSrc := ""
	if len(targets) == len(ownedEntries(env)) {
		if src := hooksSourceFor(targets, st); src != "" {
			hooksSrc = filepath.Join(st.Path(src), data.HooksDir)
		}
	}
	if err := copyHooksDir(ctx, hooksSrc, filepath.Join(env.DataRoot, data.HooksDir)); err != nil {
		return nil, err
	}
	if env.Parked() {
		// A parked env's reset acts on data only; post_reset runs when it next gets the lock (PRD 013 FR-10).
		_, err := e.update(ctx, env.ID, func(r *registry.Env) {
			if opts.To == "" {
				if r.Bases == nil {
					r.Bases = map[string]string{}
				}
				for n, id := range targets {
					r.Bases[n] = id
				}
			}
			if !slices.Contains(r.PendingHooks, string(config.HookPostReset)) {
				r.PendingHooks = append(r.PendingHooks, string(config.HookPostReset))
			}
		})
		logf(opts.Log, "reset    %s stays parked; it starts on the restored data when it gets the lock", env.Slug)
		return nil, err
	}

	// Claim the env and bring it back up.
	self := e.deps.Self
	env, err = e.update(ctx, env.ID, func(r *registry.Env) {
		r.Owner = &self
		r.State = registry.StateAllocating
		r.Failure = ""
		if opts.To == "" {
			if r.Bases == nil {
				r.Bases = map[string]string{}
			}
			for n, id := range targets {
				r.Bases[n] = id
			}
		}
	})
	if err != nil {
		return nil, err
	}
	s := e.newSession(spec, env, opts.Log)
	return s, s.run(ctx, opts.Caller, lifecycle{postReset: true})
}

// takeOver stops env's live foreign owner (which stops its services and exits), leaving a marker so it can say why.
func (e *Engine) takeOver(ctx context.Context, env *registry.Env, wait time.Duration, log io.Writer) error {
	if env.Owner == nil || env.Owner.PID == e.deps.Self.PID {
		return nil
	}
	owner := osproc.Identity{PID: env.Owner.PID, StartTime: env.Owner.StartTime}
	if alive, _ := osproc.Alive(ctx, owner); !alive {
		return nil
	}
	if err := os.WriteFile(filepath.Join(stateDirOf(env), takeoverFile), []byte(strconv.Itoa(e.deps.Self.PID)+"\n"), 0o644); err != nil {
		return err
	}
	logf(log, "taking over env %s from pid %d", env.Slug, owner.PID)
	_ = syscall.Kill(owner.PID, syscall.SIGTERM)
	if wait == 0 {
		wait = 60 * time.Second
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if alive, _ := osproc.Alive(ctx, owner); !alive {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("owner pid %d did not exit within %s", owner.PID, wait)
}

// ownedEntries are the env's volumes that are its own (not shared with a parent), sorted.
func ownedEntries(env *registry.Env) []string {
	var out []string
	for _, n := range sortedKeys(env.Data) {
		if !env.Data[n].Shared {
			out = append(out, n)
		}
	}
	return out
}

// specFor adapts the worktree's spec to env's worktree (a clone-mode child has its own copy of the repository).
func specFor(spec *config.Spec, env *registry.Env) *config.Spec {
	if spec == nil || spec.Root == env.Worktree {
		return spec
	}
	cp := *spec
	if rel, err := filepath.Rel(spec.Root, spec.File); err == nil {
		cp.File = filepath.Join(env.Worktree, rel)
	}
	cp.Root = env.Worktree
	return &cp
}

// dataURLs returns the rendered url of each volume that sets one, by volume name.
func dataURLs(wc *worldContext) map[string]string {
	out := map[string]string{}
	for k, v := range wc.vars {
		if strings.HasPrefix(k, "volumes.") && strings.HasSuffix(k, ".url") {
			out[strings.TrimSuffix(strings.TrimPrefix(k, "volumes."), ".url")] = v
		}
	}
	return out
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
