package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/data"
	"github.com/spwn-gg/envs/internal/data/fs"
	"github.com/spwn-gg/envs/internal/data/pg"
	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/registry"
	"github.com/spwn-gg/envs/internal/template"
)

// backend returns the copy backend for dir, creating dir first.
func (e *Engine) backend(ctx context.Context, dir string) (fs.Backend, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return e.deps.Detect(ctx, dir)
}

// store is the project's snapshot store.
func (e *Engine) store(project string) data.Store {
	return data.Store{Root: filepath.Join(e.deps.DataRoot, "snapshots"), Project: project}
}

// isDefaultPath reports whether a volume uses the spec's default path, which spwn places in the env's data root
// (PRD 003 decision).
func isDefaultPath(v *config.Volume) bool {
	return v.Path == "" || v.Path == "{{ state.dir }}/data/"+v.Name
}

// planData decides where each volume of the env lives, without creating anything (PRD 003 FR-1, FR-4).
func (s *Session) planData(ctx context.Context) error {
	if len(s.spec.Volumes) == 0 {
		return nil
	}
	if s.e.deps.DataRoot == "" || s.env.DataRoot == "" {
		return errors.New("volumes need a data_root; none is configured")
	}
	be, err := s.e.backend(ctx, s.e.deps.DataRoot)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.env.Data == nil {
		s.env.Data = map[string]registry.DataRecord{}
	}
	pre := map[string]string{
		"state.dir": stateDirOf(s.env), "worktree.path": s.env.Worktree, "env.id": s.env.ID, "env.slug": s.env.Slug,
		"env.parent": s.env.Parent, "name": s.spec.Name,
	}
	for _, name := range s.spec.VolumeNames() {
		if _, ok := s.env.Data[name]; ok {
			continue
		}
		v := s.spec.Volumes[name]
		rec := registry.DataRecord{Path: filepath.Join(s.env.DataRoot, name), Backend: string(be.Kind())}
		if !isDefaultPath(v) {
			p, err := template.Render(v.Path, pre)
			if err != nil {
				return fmt.Errorf("volumes.%s.path: %w", name, err)
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(s.env.Worktree, p)
			}
			rec.Path = p
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return fmt.Errorf("volumes.%s.path: %w", name, err)
			}
			if same, err := fs.SameFilesystem(filepath.Dir(p), s.e.deps.DataRoot); err == nil && !same {
				logf(s.log, "warning: volumes.%s.path %s is on another filesystem than %s; it can only be copied, not cloned",
					name, p, s.e.deps.DataRoot)
				rec.Backend = string(fs.KindCopy)
			}
		}
		s.env.Data[name] = rec
	}
	return nil
}

// materialize creates every volume that does not exist yet: empty, or cloned from its golden snapshot. When every
// volume comes from one snapshot, the whole snapshot root is cloned at once, which also brings its provision hashes
// along (PRD 003 FR-3, PRD 004 FR-3).
func (s *Session) materialize(ctx context.Context, caller Caller) error {
	if len(s.spec.Volumes) == 0 {
		return nil
	}
	step := func(err error) error { return &StepError{Step: "data", Err: err} }
	be, err := s.e.backend(ctx, s.e.deps.DataRoot)
	if err != nil {
		return step(err)
	}
	st := s.e.store(s.spec.Name)

	// Resolve each missing entry's source snapshot first (this may build golden snapshots).
	missing := map[string]string{} // volume -> snapshot id, or "empty"
	for _, name := range s.spec.VolumeNames() {
		rec := s.env.Data[name]
		if rec.Shared {
			continue
		}
		if _, err := os.Lstat(rec.Path); err == nil {
			continue
		}
		src := "empty"
		if snap := s.spec.Volumes[name].SourceSnapshot(); snap != "" {
			id, err := s.e.ensureGolden(ctx, s.spec, snap, caller, s.log)
			if err != nil {
				return err
			}
			src = id
		}
		missing[name] = src
	}
	if len(missing) == 0 {
		return s.linkData()
	}

	rootExists := exists(s.env.DataRoot)
	// hashSource is the snapshot whose provision hashes are valid for this env, if any (see hooksSourceFor).
	hashSource := ""
	if !rootExists && len(missing) == len(s.spec.Volumes) {
		hashSource = hooksSourceFor(missing, st)
	}
	// Clone that snapshot's root whole when every snapshot-sourced entry comes from it and lives in the root: one
	// clone instead of one per entry, and the provision hashes come with it.
	whole := hashSource
	for name, src := range missing {
		if src != "empty" && s.env.Data[name].Path != filepath.Join(s.env.DataRoot, name) {
			whole = ""
		}
	}
	bases := map[string]string{}
	if whole != "" {
		if err := os.MkdirAll(filepath.Dir(s.env.DataRoot), 0o755); err != nil {
			return step(err)
		}
		if be.Kind() == fs.KindCopy {
			warnFullCopy(s.log, s.e.deps.DataRoot, "starting from snapshot "+whole, st.Path(whole))
		}
		if err := be.Clone(ctx, st.Path(whole), s.env.DataRoot); err != nil {
			return step(fmt.Errorf("cloning snapshot %s: %w", whole, err))
		}
		_ = os.Remove(filepath.Join(s.env.DataRoot, "snapshot.json"))
		var from, empty []string
		for _, name := range sortedKeys(missing) {
			bases[name] = missing[name]
			if missing[name] == "empty" {
				if err := os.MkdirAll(s.env.Data[name].Path, 0o755); err != nil {
					return step(err)
				}
				empty = append(empty, name)
			} else {
				from = append(from, name)
			}
		}
		logf(s.log, "data     %s from %s (%s)", strings.Join(from, ", "), whole, be.Kind())
		if len(empty) > 0 {
			logf(s.log, "data     %s empty", strings.Join(empty, ", "))
		}
	} else {
		if err := be.CreateRoot(ctx, s.env.DataRoot); err != nil {
			return step(err)
		}
		for _, name := range sortedKeys(missing) {
			rec, src := s.env.Data[name], missing[name]
			bases[name] = src
			if src == "empty" {
				if err := os.MkdirAll(rec.Path, 0o755); err != nil {
					return step(err)
				}
				logf(s.log, "data     %s empty", name)
				continue
			}
			ebe, err := entryBackend(be, rec)
			if err != nil {
				return step(err)
			}
			if ebe.Kind() == fs.KindCopy {
				warnFullCopy(s.log, s.e.deps.DataRoot, "data."+name+" from "+src, filepath.Join(st.Path(src), name))
			}
			if err := ebe.Clone(ctx, filepath.Join(st.Path(src), name), rec.Path); err != nil {
				return step(fmt.Errorf("cloning %s from %s: %w", name, src, err))
			}
			logf(s.log, "data     %s from %s (%s)", name, src, ebe.Kind())
		}
		if hashSource != "" {
			if err := copyHooksDir(ctx, filepath.Join(st.Path(hashSource), data.HooksDir), filepath.Join(s.env.DataRoot, data.HooksDir)); err != nil {
				return step(err)
			}
		}
	}
	s.mu.Lock()
	if s.env.Bases == nil {
		s.env.Bases = map[string]string{}
	}
	for k, v := range bases {
		s.env.Bases[k] = v
	}
	s.mu.Unlock()
	if err := s.persist(ctx, false); err != nil {
		return step(err)
	}
	return s.linkData()
}

// linkData points <state dir>/data/<name> at each volume's real path, so the spec's documented location works.
func (s *Session) linkData() error {
	if len(s.spec.Volumes) == 0 {
		return nil
	}
	dir := filepath.Join(stateDirOf(s.env), "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, rec := range s.env.Data {
		link := filepath.Join(dir, name)
		if cur, err := os.Readlink(link); err == nil && cur == rec.Path {
			continue
		}
		_ = os.Remove(link)
		if err := os.Symlink(rec.Path, link); err != nil {
			return &StepError{Step: "data", Err: err}
		}
	}
	return nil
}

func entryBackend(root fs.Backend, rec registry.DataRecord) (fs.Backend, error) {
	if rec.Backend == "" || rec.Backend == string(root.Kind()) {
		return root, nil
	}
	return fs.ForKind(fs.Kind(rec.Backend))
}

// hooksSourceFor returns the snapshot whose provision hashes describe an env whose entries come from targets
// (entry -> snapshot id or "empty"), or "". A golden build creates every data entry and captures some, so its hashes
// hold for "captured entries as in the snapshot, every other entry empty": that is, when all snapshot-sourced
// entries come from one snapshot S and every empty entry is one S does not capture.
func hooksSourceFor(targets map[string]string, st data.Store) string {
	src := ""
	for _, t := range targets {
		if t == "empty" {
			continue
		}
		if src != "" && src != t {
			return ""
		}
		src = t
	}
	if src == "" {
		return ""
	}
	meta, err := st.Get(src)
	if err != nil {
		return ""
	}
	captured := map[string]bool{}
	for _, n := range meta.Entries {
		captured[n] = true
	}
	for n, t := range targets {
		if t == "empty" && captured[n] {
			return ""
		}
	}
	return src
}

func single(m map[string]string) string {
	only := ""
	for _, v := range m {
		if only != "" && only != v {
			return ""
		}
		only = v
	}
	return only
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// copyHooksDir replaces dst with a plain copy of src (a handful of small hash files). A missing src empties dst.
func copyHooksDir(ctx context.Context, src, dst string) error {
	cp := fs.NewCopy()
	if err := cp.Destroy(ctx, dst); err != nil {
		return err
	}
	if !exists(src) {
		return nil
	}
	return cp.Clone(ctx, src, dst)
}

// captureSpec describes copying some of an env's data entries into dstRoot, with or without pausing their owners.
type captureSpec struct {
	spec *config.Spec
	env  *registry.Env
	// urls are the env's rendered data urls, for Postgres checkpoints.
	urls map[string]string
	// entries to copy into dstRoot/<name>.
	entries []string
	dstRoot string
	// dstIsRoot makes dstRoot a backend root (a child env's data root); otherwise a plain directory (a snapshot).
	dstIsRoot bool
	// pause freezes the owning services while copying (they are running); false for an env that is not running.
	pause  bool
	caller Caller
	log    io.Writer
	// stall names the failpoint hit while the owners are frozen (crash tests only).
	stall string
}

// what names the operation for messages.
func (c captureSpec) what() string {
	switch {
	case strings.HasPrefix(c.stall, "fork"):
		return "fork"
	case strings.HasPrefix(c.stall, "save"):
		return "save"
	}
	return "copy"
}

// testHookFrozen, when set by tests, runs after every owner is frozen and before anything is copied.
var testHookFrozen func(pgids []int)

// capture copies entries with one interruption of their owners at most (PRD 005 FR-4) and returns how long they were
// paused. Owners are always resumed, whatever happens.
func (e *Engine) capture(ctx context.Context, c captureSpec) (paused time.Duration, err error) {
	if len(c.entries) == 0 {
		return 0, nil
	}
	be, err := e.backend(ctx, e.deps.DataRoot)
	if err != nil {
		return 0, err
	}
	recs := map[string]string{}
	for _, n := range c.entries {
		recs[c.env.Data[n].Path] = c.env.Data[n].Backend
	}
	if full := entriesNeedingCopy(be, recs); len(full) > 0 {
		warnFullCopy(c.log, e.deps.DataRoot, "this "+c.what(), full...)
	}
	if c.pause {
		e.checkpoint(ctx, c)
	}
	// Atomic: every entry lives in the env root on ZFS/btrfs, so one clone of the root is a consistent copy.
	allInRoot := true
	for _, n := range c.entries {
		if c.env.Data[n].Path != filepath.Join(c.env.DataRoot, n) {
			allInRoot = false
		}
	}
	if be.Atomic() && allInRoot {
		if err := be.Clone(ctx, c.env.DataRoot, c.dstRoot); err != nil {
			return 0, err
		}
		return 0, pruneRoot(c.dstRoot, c.entries)
	}

	if c.dstIsRoot {
		err = be.CreateRoot(ctx, c.dstRoot)
	} else {
		err = os.MkdirAll(c.dstRoot, 0o755)
	}
	if err != nil {
		return 0, err
	}
	var owners []pauser
	if c.pause {
		owners = e.owners(ctx, c)
	}
	// quiesce = "stop" owners are stopped through their supervising session and started again afterwards.
	var stopNames []string
	var kept []pauser
	for _, o := range owners {
		if v := c.spec.Volumes[ownedEntry(c, o.service)]; v != nil && v.Quiesce == "stop" {
			stopNames = append(stopNames, o.service)
			continue
		}
		kept = append(kept, o)
	}
	owners = kept
	if len(stopNames) > 0 {
		sess := e.session(c.env.ID)
		if sess == nil {
			return 0, fmt.Errorf("quiesce = \"stop\" for %v needs the env's supervising session", stopNames)
		}
		holdStart := time.Now()
		resume, err := sess.Hold(ctx, stopNames)
		if err != nil {
			return 0, err
		}
		defer func() {
			if rerr := resume(context.Background()); rerr != nil && err == nil {
				err = rerr
			}
			paused = time.Since(holdStart)
		}()
	}
	// Containers flush to their bind mounts before they are frozen (PRD 006 FR-15); a paused container cannot exec.
	for _, o := range owners {
		if o.ds != nil {
			_, _ = e.containers.Exec(ctx, *o.ds, drivers.ExecRequest{Argv: []string{"sync"}})
		}
	}
	start := time.Now()
	var frozen []pauser
	defer func() {
		// Resume first, always (PRD 005 FR-11, NFR-2); a panic still resumes and then propagates.
		for _, o := range frozen {
			if o.ds != nil {
				_ = e.containers.Resume(context.Background(), *o.ds)
			} else {
				_ = osproc.Thaw(context.Background(), o.pgid)
			}
		}
		if len(frozen) > 0 {
			paused = time.Since(start)
		}
	}()
	for _, o := range owners {
		var err error
		if o.ds != nil {
			err = e.containers.Pause(ctx, *o.ds)
		} else {
			err = osproc.Freeze(ctx, o.pgid)
		}
		if err != nil {
			return 0, fmt.Errorf("pausing %s: %w", o.service, err)
		}
		frozen = append(frozen, o)
	}
	if len(frozen) > 0 {
		syscall.Sync()
		if testHookFrozen != nil {
			var pgids []int
			for _, o := range frozen {
				if o.pgid != 0 {
					pgids = append(pgids, o.pgid)
				}
			}
			testHookFrozen(pgids)
		}
		if c.stall != "" {
			failpoint(ctx, c.caller, c.stall)
		}
	}
	for _, n := range c.entries {
		rec := c.env.Data[n]
		ebe, err := entryBackend(be, rec)
		if err != nil {
			return 0, err
		}
		dst := filepath.Join(c.dstRoot, n)
		if !ebe.Atomic() {
			// Per-file backends copy across filesystems only by copying.
			if same, _ := fs.SameFilesystem(filepath.Dir(rec.Path), c.dstRoot); !same {
				ebe = fs.NewCopy()
			}
		}
		if err := ebe.Clone(ctx, rec.Path, dst); err != nil {
			return 0, fmt.Errorf("copying %s: %w", n, err)
		}
	}
	// Provision hashes describe the data, so they are copied with it.
	if err := copyHooksDir(ctx, filepath.Join(c.env.DataRoot, data.HooksDir), filepath.Join(c.dstRoot, data.HooksDir)); err != nil {
		return 0, err
	}
	return 0, nil
}

// pruneRoot removes everything in a cloned root except the given entries and the hooks directory.
func pruneRoot(root string, keep []string) error {
	ents, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	k := map[string]bool{data.HooksDir: true}
	for _, n := range keep {
		k[n] = true
	}
	for _, de := range ents {
		if !k[de.Name()] {
			if err := fs.NewCopy().Destroy(context.Background(), filepath.Join(root, de.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// ownedEntry returns the captured volume the service owns.
func ownedEntry(c captureSpec, service string) string {
	for _, n := range c.entries {
		if v := c.spec.Volumes[n]; v != nil && v.Service == service {
			return n
		}
	}
	return ""
}

// pauser is one owner to pause during a capture: a process group, or a container (ds set).
type pauser struct {
	service string
	pgid    int
	ds      *drivers.Service
}

// owners returns the running services owning the captured entries, skipping quiesce = "none".
func (e *Engine) owners(ctx context.Context, c captureSpec) []pauser {
	seen := map[string]bool{}
	var out []pauser
	for _, n := range c.entries {
		v := c.spec.Volumes[n]
		if v == nil || v.Quiesce == "none" || v.Service == "" || seen[v.Service] {
			continue
		}
		rec, ok := c.env.Services[v.Service]
		if !ok {
			continue
		}
		switch {
		case rec.ContainerID != "":
			if running, _ := e.containerState(ctx, c.caller.Environ, rec.ContainerID); !running {
				continue // not running (degraded): its data is copied as it is on disk
			}
			ds := recordedContainer(c.env, v.Service, rec, c.caller.Environ, c.spec)
			out = append(out, pauser{service: v.Service, ds: &ds})
		case rec.PGID != 0:
			if alive, _ := osproc.Alive(ctx, osproc.Identity{PID: rec.PID, StartTime: rec.StartTime}); !alive {
				continue
			}
			out = append(out, pauser{service: v.Service, pgid: rec.PGID})
		default:
			continue
		}
		seen[v.Service] = true
	}
	return out
}

// checkpoint asks each Postgres cluster among the entries to CHECKPOINT: inside its container when a container
// owns it (PRD 006 FR-12), else with the host psql that ships with a process-run Postgres. Failures are warnings
// (PRD 005 FR-4).
func (e *Engine) checkpoint(ctx context.Context, c captureSpec) {
	for _, n := range c.entries {
		rec := c.env.Data[n]
		if !pg.IsCluster(rec.Path) {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		var err error
		v := c.spec.Volumes[n]
		if v != nil && v.Service != "" && c.env.Services[v.Service].ContainerID != "" {
			ds := recordedContainer(c.env, v.Service, c.env.Services[v.Service], c.caller.Environ, c.spec)
			user := ""
			if svc := c.spec.Services[v.Service]; svc != nil {
				user = svc.Environment["POSTGRES_USER"]
			}
			err = e.checkpointInContainer(cctx, ds, user)
		} else {
			err = pg.Checkpoint(cctx, pg.Conn{DSN: c.urls[n], Env: c.caller.Environ})
		}
		cancel()
		if err != nil {
			logf(c.log, "warning: CHECKPOINT for %s skipped (%v); the copy is still crash-consistent", n, err)
		}
	}
}

// destroyData removes an env's data: its data root, volumes it placed elsewhere under spwn's directories, the
// symlinks, and its fork point. Shared volumes belong to the parent and are left alone (PRD 003 FR-9).
func (e *Engine) destroyData(ctx context.Context, env *registry.Env, log io.Writer) error {
	var errs []error
	cp := fs.NewCopy()
	for _, name := range sortedKeys(env.Data) {
		rec := env.Data[name]
		if rec.Shared || within(rec.Path, env.DataRoot) {
			continue
		}
		if within(rec.Path, stateDirOf(env)) || (e.deps.DataRoot != "" && within(rec.Path, e.deps.DataRoot)) {
			be, err := fs.ForKind(fs.Kind(rec.Backend))
			if err != nil {
				be = cp
			}
			if err := be.Destroy(ctx, rec.Path); err != nil {
				errs = append(errs, fmt.Errorf("removing volumes.%s: %w", name, err))
			}
			continue
		}
		logf(log, "kept     volumes.%s at %s (outside spwn's directories)", name, rec.Path)
	}
	if env.DataRoot != "" && exists(env.DataRoot) {
		be, err := e.deps.Detect(ctx, filepath.Dir(env.DataRoot))
		if err != nil {
			be = cp
		}
		if err := be.Destroy(ctx, env.DataRoot); err != nil {
			errs = append(errs, fmt.Errorf("removing data root: %w", err))
		}
	}
	_ = os.RemoveAll(filepath.Join(stateDirOf(env), "data"))
	if e.deps.DataRoot != "" {
		fp := e.store(env.Project).Path(data.KindFork + "@" + env.ID)
		if exists(fp) {
			if err := cp.Destroy(ctx, fp); err != nil && !errors.Is(err, iofs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("removing fork point: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

// within reports whether p is root or below it.
func within(p, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}
