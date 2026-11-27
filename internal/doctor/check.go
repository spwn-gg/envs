package doctor

import (
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/data"
	"github.com/spwn-gg/envs/internal/data/fs"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/registry"
)

// stagingMaxAge is how old a staging path without an owner file must be before doctor calls it abandoned.
const stagingMaxAge = time.Hour

// interruptedFailure is the Failure a dead env that never reached running is marked with.
const interruptedFailure = "interrupted; found by spwn doctor"

// corruptSuffix is inserted before the time when a broken record file is moved aside.
const corruptSuffix = ".corrupt-"

// phase orders fixes (PRD 009 FR-13): thaw before stop, records before data, containers before networks.
type phase int

const (
	phaseThaw phase = iota
	phaseRegistry
	phaseLinks
	phaseDead
	phaseAdopt
	phaseBuild
	phaseContainer
	phaseNetwork
	phaseVolume
	phaseDataRoot
	phaseForkPoint
	phaseStaging
	phaseDaemon
	phaseNone // not fixable
)

// item is a finding with what fixing it takes.
type item struct {
	Finding
	phase phase
	// fix applies the repair; nil means the finding is not fixable. Every fix re-checks its condition first, so
	// running it twice, or after the condition went away, does nothing.
	fix func(ctx context.Context) error
	// engine marks fixes that call Options.Engine.
	engine bool
}

// key identifies what a finding is about, across checks (a size in the message may change between them).
func (it item) key() string { return string(it.Kind) + "\x00" + it.Env + "\x00" + it.Path }

func report(items []item) Report {
	r := Report{Findings: []Finding{}}
	for _, it := range items {
		r.Findings = append(r.Findings, it.Finding)
	}
	return r
}

// scanner is the part of registry.FileStore that reports unreadable record files.
type scanner interface {
	Scan(ctx context.Context) ([]*registry.Env, []string, error)
}

// indexer is the part of registry.FileStore that enumerates worktree index entries.
type indexer interface {
	IndexEntries(ctx context.Context) ([]registry.IndexEntry, error)
	UnindexKey(ctx context.Context, key string) error
}

// checker holds what one scan has learned.
type checker struct {
	opts  Options
	now   time.Time
	items []item

	envs []*registry.Env
	// records are the ids with a record file in place, readable or not: links and index entries to them are fine.
	records map[string]bool
	// protected adds the ids of records moved aside as corrupt: their containers and data are never removed.
	protected map[string]bool

	// containersOK is false when the container checks are skipped (no driver, or the runtime did not answer).
	containersOK bool
	containers   []container.Info
	networks     []container.Network
	volumes      []container.Volume
}

func (c *checker) add(it item) { c.items = append(c.items, it) }

// scan runs every check and returns the findings with their fixes. It changes nothing.
func scan(ctx context.Context, opts Options) ([]item, error) {
	if opts.Store == nil {
		return nil, errors.New("doctor: no registry store")
	}
	if !filepath.IsAbs(opts.Dirs.State) || !filepath.IsAbs(opts.Dirs.DataRoot) {
		return nil, fmt.Errorf("doctor: state dir %q and data root %q must be absolute paths", opts.Dirs.State, opts.Dirs.DataRoot)
	}
	c := &checker{opts: opts, now: time.Now(), records: map[string]bool{}, protected: map[string]bool{}}
	if opts.Now != nil {
		c.now = opts.Now()
	}
	broken, err := c.loadRecords(ctx)
	if err != nil {
		return nil, err
	}
	c.loadContainers(ctx)

	c.checkRegistry(broken)
	for _, env := range c.envs {
		c.checkEnv(ctx, env)
	}
	c.checkLinks()
	if err := c.checkIndex(ctx); err != nil {
		return nil, err
	}
	c.checkPortOverlap()
	c.checkUnrecordedContainers()
	if err := c.checkDataRoots(); err != nil {
		return nil, err
	}
	if err := c.checkSnapshots(ctx); err != nil {
		return nil, err
	}
	c.checkDaemonFile(ctx)
	c.checkHost(ctx)
	return c.items, nil
}

func (c *checker) envsDir() string { return filepath.Join(c.opts.Dirs.State, "envs") }

// loadRecords reads the registry. It returns the paths of unreadable record files.
func (c *checker) loadRecords(ctx context.Context) ([]string, error) {
	var broken []string
	var err error
	if s, ok := c.opts.Store.(scanner); ok {
		c.envs, broken, err = s.Scan(ctx)
	} else {
		c.envs, err = c.opts.Store.List(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("doctor: reading the registry: %w", err)
	}
	for _, e := range c.envs {
		c.records[e.ID] = true
		c.protected[e.ID] = true
	}
	for _, p := range broken {
		id := strings.TrimSuffix(filepath.Base(p), ".json")
		c.records[id] = true
		c.protected[id] = true
	}
	// Records moved aside by an earlier --fix keep protecting their data, so a person can still recover them.
	if des, err := os.ReadDir(c.envsDir()); err == nil {
		for _, de := range des {
			if id, _, ok := strings.Cut(de.Name(), ".json"+corruptSuffix); ok && id != "" {
				c.protected[id] = true
			}
		}
	}
	return broken, nil
}

func (c *checker) loadContainers(ctx context.Context) {
	d := c.opts.Containers
	if d == nil {
		return
	}
	infos, err := d.List(ctx, c.opts.CLIEnv)
	var nets []container.Network
	var vols []container.Volume
	if err == nil {
		nets, err = d.Networks(ctx, c.opts.CLIEnv)
	}
	if err == nil {
		vols, err = d.Volumes(ctx, c.opts.CLIEnv)
	}
	if err != nil {
		c.add(item{phase: phaseNone, Finding: Finding{Kind: KindHost, Severity: SeverityInfo,
			Message: "container runtime unreachable; container checks skipped"}})
		return
	}
	c.containersOK, c.containers, c.networks, c.volumes = true, infos, nets, vols
	if c.opts.Compose != nil {
		if cerr := c.opts.Compose.Available(ctx, c.opts.CLIEnv); cerr != nil {
			c.add(item{phase: phaseNone, Finding: Finding{Kind: KindHost, Severity: SeverityInfo,
				Message: "docker compose unavailable; compose services cannot start: " + cerr.Error()}})
		}
	}
	used := len(infos) > 0
	for _, e := range c.envs {
		for _, s := range e.Services {
			used = used || s.ContainerID != ""
		}
	}
	if used {
		c.add(item{phase: phaseNone, Finding: Finding{Kind: KindHost, Severity: SeverityInfo,
			Message: "container runtime reachable"}})
	}
}

// findContainer returns the listed container a record's container id names. The CLI lists short ids; records may
// hold the full one.
func (c *checker) findContainer(ref string) *container.Info {
	if ref == "" {
		return nil
	}
	for i := range c.containers {
		in := &c.containers[i]
		if in.ID != "" && (strings.HasPrefix(ref, in.ID) || strings.HasPrefix(in.ID, ref)) || in.Name == ref {
			return in
		}
	}
	return nil
}

func (c *checker) checkRegistry(broken []string) {
	for _, p := range broken {
		reason := "cannot be decoded"
		if _, err := os.ReadFile(p); err != nil {
			reason = "cannot be read"
		}
		c.add(item{phase: phaseRegistry, Finding: Finding{Kind: KindRegistry, Severity: SeverityWarning,
			Env: strings.TrimSuffix(filepath.Base(p), ".json"), Path: p,
			Message: "record file " + reason + "; its env's data and containers are kept",
			Fix:     "move it aside to " + filepath.Base(p) + corruptSuffix + "<time>"},
			fix: c.moveAside(p)})
	}
}

func (c *checker) moveAside(p string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if !within(c.opts.Dirs.State, p) {
			return fmt.Errorf("refusing to move %s: outside the state directory", p)
		}
		if _, err := os.Lstat(p); errors.Is(err, iofs.ErrNotExist) {
			return nil
		}
		now := time.Now()
		if c.opts.Now != nil {
			now = c.opts.Now()
		}
		return os.Rename(p, fmt.Sprintf("%s%s%d", p, corruptSuffix, now.Unix()))
	}
}

func activeState(s registry.State) bool {
	switch s {
	case registry.StateAllocating, registry.StateCreating, registry.StateProvisioning, registry.StateStarting,
		registry.StateRunning, registry.StateDegraded:
		return true
	}
	return false
}

func ownerAlive(ctx context.Context, p *registry.Process) bool {
	if p == nil {
		return false
	}
	alive, err := osproc.Alive(ctx, osproc.Identity{PID: p.PID, StartTime: p.StartTime})
	return alive || err != nil // when in doubt, the owner lives: doctor never takes an env from a live process
}

func processAlive(ctx context.Context, s registry.ServiceRecord) bool {
	if s.PID <= 0 {
		return false
	}
	alive, err := osproc.Alive(ctx, osproc.Identity{PID: s.PID, StartTime: s.StartTime})
	return alive || err != nil
}

func sortedServices(env *registry.Env) []string {
	names := make([]string, 0, len(env.Services))
	for n := range env.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (c *checker) envFinding(env *registry.Env, kind Kind, msg, fix string) Finding {
	return Finding{Kind: kind, Severity: SeverityWarning, Env: env.ID, Slug: env.Slug, Message: msg, Fix: fix}
}

// checkEnv runs the per-record checks: frozen services, dead builds, orphaned and dead envs (FR-1 to FR-3, FR-7).
func (c *checker) checkEnv(ctx context.Context, env *registry.Env) {
	var alive []string
	unknown := false
	for _, name := range sortedServices(env) {
		s := env.Services[name]
		if processAlive(ctx, s) {
			alive = append(alive, name)
			if osproc.Stopped(s.PID) {
				f := c.envFinding(env, KindFrozen, fmt.Sprintf("service %s (pid %d) is stopped (SIGSTOP)", name, s.PID),
					"continue it (SIGCONT)")
				c.add(item{Finding: f, phase: phaseThaw, fix: thawProcess(s)})
			}
		}
		if s.ContainerID == "" {
			continue
		}
		if !c.containersOK {
			unknown = true // no driver, or the runtime did not answer
			continue
		}
		in := c.findContainer(s.ContainerID)
		if in == nil || !in.Running {
			continue
		}
		if len(alive) == 0 || alive[len(alive)-1] != name {
			alive = append(alive, name)
		}
		if in.Paused {
			f := c.envFinding(env, KindFrozen, fmt.Sprintf("service %s (container %s) is paused", name, in.Name), "unpause it")
			f.Path = in.Name
			c.add(item{Finding: f, phase: phaseThaw, fix: c.unpause(in.ID)})
		}
	}

	if env.Parked() && len(alive) > 0 {
		// A parked env must run nothing: the env lock gave its memory to another env (PRD 013 NFR-2).
		f := c.envFinding(env, KindParkedLive, fmt.Sprintf("env is parked by the env lock but services still run: %s",
			strings.Join(alive, ", ")), c.engineFix("stop them (data, ports and URL kept)"))
		c.add(item{Finding: f, phase: phaseAdopt, engine: true, fix: c.park(env.ID)})
		return
	}
	if ownerAlive(ctx, env.Owner) {
		return
	}
	owner := "has no owner"
	if env.Owner != nil {
		owner = fmt.Sprintf("owner (pid %d) is gone", env.Owner.PID)
	}
	if strings.HasPrefix(env.Label, "build ") {
		f := c.envFinding(env, KindDeadBuild, fmt.Sprintf("golden build %q %s", strings.TrimPrefix(env.Label, "build "), owner),
			c.engineFix("bring the build env down"))
		c.add(item{Finding: f, phase: phaseBuild, engine: true, fix: c.bringDown(env.ID)})
		return
	}
	switch {
	case len(alive) > 0:
		f := c.envFinding(env, KindOrphanEnv, fmt.Sprintf("env %s but services still run: %s", owner, strings.Join(alive, ", ")),
			c.engineFix("adopt it under a daemon"))
		c.add(item{Finding: f, phase: phaseAdopt, engine: true, fix: c.adopt(env.ID)})
	case unknown:
		// Some services are containers whose state cannot be known: never call such an env dead.
	case activeState(env.State):
		to := registry.StateFailed
		if env.State == registry.StateRunning || env.State == registry.StateDegraded {
			to = registry.StateStopped
		}
		f := c.envFinding(env, KindDeadEnv, fmt.Sprintf("env is %s but its %s and no service runs", env.State, owner),
			"mark it "+string(to)+" (data kept)")
		c.add(item{Finding: f, phase: phaseDead, fix: c.markDead(env.ID)})
	}
}

func (c *checker) engineFix(s string) string {
	if c.opts.Engine == nil {
		return s + " (needs the engine)"
	}
	return s
}

func thawProcess(s registry.ServiceRecord) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if !processAlive(ctx, s) || !osproc.Stopped(s.PID) {
			return nil
		}
		var err error
		if s.PGID > 1 {
			err = osproc.Thaw(ctx, s.PGID)
		} else {
			err = syscall.Kill(s.PID, syscall.SIGCONT)
		}
		if err != nil {
			return err
		}
		// SIGCONT is asynchronous on some kernels; wait briefly so the re-check sees the process running.
		deadline := time.Now().Add(2 * time.Second)
		for osproc.Stopped(s.PID) && time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
		return nil
	}
}

func (c *checker) unpause(id string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		d := c.opts.Containers
		_, paused, err := d.State(ctx, c.opts.CLIEnv, id)
		if err != nil || !paused {
			return nil // gone or already running
		}
		return d.Unpause(ctx, c.opts.CLIEnv, id)
	}
}

func (c *checker) adopt(id string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if _, err := c.opts.Store.Get(ctx, id); errors.Is(err, registry.ErrNotFound) {
			return nil
		}
		return c.opts.Engine.Adopt(ctx, id)
	}
}

func (c *checker) park(id string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		env, err := c.opts.Store.Get(ctx, id)
		if errors.Is(err, registry.ErrNotFound) || (err == nil && !env.Parked()) {
			return nil
		}
		if err != nil {
			return err
		}
		return c.opts.Engine.Park(ctx, id)
	}
}

func (c *checker) bringDown(id string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if _, err := c.opts.Store.Get(ctx, id); errors.Is(err, registry.ErrNotFound) {
			return nil
		}
		return c.opts.Engine.BringDown(ctx, id)
	}
}

func (c *checker) markDead(id string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		env, err := c.opts.Store.Get(ctx, id)
		if errors.Is(err, registry.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !activeState(env.State) || ownerAlive(ctx, env.Owner) {
			return nil
		}
		if env.State == registry.StateRunning || env.State == registry.StateDegraded {
			env.State = registry.StateStopped
		} else {
			env.State = registry.StateFailed
			env.Failure = interruptedFailure
		}
		env.Owner = nil
		env.UpdatedAt = time.Now()
		if c.opts.Now != nil {
			env.UpdatedAt = c.opts.Now()
		}
		return c.opts.Store.Put(ctx, env)
	}
}

// checkLinks finds children and parents naming missing envs (FR-8).
func (c *checker) checkLinks() {
	for _, env := range c.envs {
		for _, child := range env.Children {
			if c.records[child] {
				continue
			}
			f := c.envFinding(env, KindLink, fmt.Sprintf("children name env %s, which has no record", child), "drop the link")
			c.add(item{Finding: f, phase: phaseLinks, fix: c.dropChild(env.ID, child)})
		}
		if env.Parent != "" && !c.records[env.Parent] {
			f := c.envFinding(env, KindLink, fmt.Sprintf("parent %s has no record", env.Parent), "clear the parent")
			c.add(item{Finding: f, phase: phaseLinks, fix: c.clearParent(env.ID, env.Parent)})
		}
	}
}

func (c *checker) missing(ctx context.Context, id string) bool {
	_, err := c.opts.Store.Get(ctx, id)
	return errors.Is(err, registry.ErrNotFound)
}

func (c *checker) dropChild(id, child string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		env, err := c.opts.Store.Get(ctx, id)
		if errors.Is(err, registry.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !c.missing(ctx, child) {
			return nil
		}
		kept := env.Children[:0:0]
		for _, ch := range env.Children {
			if ch != child {
				kept = append(kept, ch)
			}
		}
		if len(kept) == len(env.Children) {
			return nil
		}
		env.Children = kept
		return c.opts.Store.Put(ctx, env)
	}
}

func (c *checker) clearParent(id, parent string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		env, err := c.opts.Store.Get(ctx, id)
		if errors.Is(err, registry.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if env.Parent != parent || !c.missing(ctx, parent) {
			return nil
		}
		env.Parent = ""
		return c.opts.Store.Put(ctx, env)
	}
}

// checkIndex finds worktree index entries naming missing records (FR-8).
func (c *checker) checkIndex(ctx context.Context) error {
	ix, ok := c.opts.Store.(indexer)
	if !ok {
		return nil
	}
	entries, err := ix.IndexEntries(ctx)
	if err != nil {
		return fmt.Errorf("doctor: %w", err)
	}
	for _, e := range entries {
		if e.ID != "" && c.records[e.ID] {
			continue
		}
		key, id := e.Key, e.ID
		c.add(item{phase: phaseLinks, Finding: Finding{Kind: KindIndex, Severity: SeverityWarning, Env: id, Path: e.File,
			Message: fmt.Sprintf("worktree index entry names env %q, which has no record", id),
			Fix:     "remove the index entry"},
			fix: func(ctx context.Context) error {
				if id != "" && !c.missing(ctx, id) {
					return nil
				}
				return ix.UnindexKey(ctx, key)
			}})
	}
	return nil
}

// checkPortOverlap finds records whose port blocks overlap (FR-10). It is never fixed automatically.
func (c *checker) checkPortOverlap() {
	for i, a := range c.envs {
		for _, b := range c.envs[i+1:] {
			if a.PortCount <= 0 || b.PortCount <= 0 {
				continue
			}
			if a.PortBase < b.PortBase+b.PortCount && b.PortBase < a.PortBase+a.PortCount {
				c.add(item{phase: phaseNone, Finding: Finding{Kind: KindPortOverlap, Severity: SeverityError,
					Env: a.ID, Slug: a.Slug,
					Message: fmt.Sprintf("ports %d-%d overlap env %s (%s) ports %d-%d; bring one of them down",
						a.PortBase, a.PortBase+a.PortCount-1, b.Slug, b.ID, b.PortBase, b.PortBase+b.PortCount-1)}})
			}
		}
	}
}

// checkUnrecordedContainers finds labelled containers and networks whose env has no record (FR-4).
func (c *checker) checkUnrecordedContainers() {
	if !c.containersOK {
		return
	}
	for _, in := range c.containers {
		if in.EnvID == "" || c.protected[in.EnvID] {
			continue
		}
		in := in
		c.add(item{phase: phaseContainer, Finding: Finding{Kind: KindContainer, Severity: SeverityWarning,
			Env: in.EnvID, Path: in.Name, Destructive: true,
			Message: fmt.Sprintf("container %s is labelled for env %s, which has no record", in.Name, in.EnvID),
			Fix:     "remove the container"},
			fix: func(ctx context.Context) error {
				if !c.missing(ctx, in.EnvID) {
					return nil
				}
				return c.opts.Containers.RemoveContainer(ctx, c.opts.CLIEnv, in.ID)
			}})
	}
	for _, n := range c.networks {
		if n.EnvID == "" || c.protected[n.EnvID] {
			continue
		}
		n := n
		c.add(item{phase: phaseNetwork, Finding: Finding{Kind: KindNetwork, Severity: SeverityWarning,
			Env: n.EnvID, Path: n.Name,
			Message: fmt.Sprintf("network %s is labelled for env %s, which has no record", n.Name, n.EnvID),
			Fix:     "remove the network"},
			fix: func(ctx context.Context) error {
				if !c.missing(ctx, n.EnvID) {
					return nil
				}
				return c.opts.Containers.RemoveNetwork(ctx, c.opts.CLIEnv, n.Name)
			}})
	}
	for _, v := range c.volumes {
		if v.EnvID == "" || c.protected[v.EnvID] {
			continue
		}
		v := v
		c.add(item{phase: phaseVolume, Finding: Finding{Kind: KindVolume, Severity: SeverityWarning,
			Env: v.EnvID, Path: v.Name, Destructive: true,
			Message: fmt.Sprintf("volume %s is labelled for env %s, which has no record", v.Name, v.EnvID),
			Fix:     "remove the volume"},
			fix: func(ctx context.Context) error {
				if !c.missing(ctx, v.EnvID) {
					return nil
				}
				return c.opts.Containers.RemoveVolume(ctx, c.opts.CLIEnv, v.Name)
			}})
	}
}

// checkDataRoots finds env and golden-build data roots named for no record (FR-5).
func (c *checker) checkDataRoots() error {
	for _, sub := range []string{"envs", "builds"} {
		dir := filepath.Join(c.opts.Dirs.DataRoot, sub)
		des, err := os.ReadDir(dir)
		if errors.Is(err, iofs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("doctor: listing %s: %w", dir, err)
		}
		for _, de := range des {
			id := de.Name()
			if !de.IsDir() || strings.HasPrefix(id, ".spwn-probe-") || c.protected[id] {
				continue
			}
			p := filepath.Join(dir, id)
			size, _ := fs.Usage(p)
			c.add(item{phase: phaseDataRoot, Finding: Finding{Kind: KindDataRoot, Severity: SeverityWarning,
				Env: id, Path: p, Destructive: true, Size: size,
				Message: fmt.Sprintf("data root has no env record (%s)", humanBytes(size)),
				Fix:     "destroy it (" + humanBytes(size) + ")"},
				fix: c.destroyIf(p, func(ctx context.Context) bool { return c.missing(ctx, id) })})
		}
	}
	return nil
}

// destroyIf destroys the tree at p with the backend for its parent directory, when still(ctx) holds.
func (c *checker) destroyIf(p string, still func(ctx context.Context) bool) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if !within(c.opts.Dirs.DataRoot, p) {
			return fmt.Errorf("refusing to destroy %s: outside the data root", p)
		}
		if _, err := os.Lstat(p); errors.Is(err, iofs.ErrNotExist) {
			return nil
		}
		if !still(ctx) {
			return nil
		}
		be, err := fs.Detect(ctx, filepath.Dir(p))
		if err != nil {
			return err
		}
		return be.Destroy(ctx, p)
	}
}

// checkSnapshots finds fork points whose env is gone (FR-5) and abandoned staging paths (FR-6).
func (c *checker) checkSnapshots(ctx context.Context) error {
	root := filepath.Join(c.opts.Dirs.DataRoot, "snapshots")
	projects, err := os.ReadDir(root)
	if errors.Is(err, iofs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("doctor: listing %s: %w", root, err)
	}
	for _, pd := range projects {
		if !pd.IsDir() || strings.HasPrefix(pd.Name(), ".") {
			continue
		}
		st := data.Store{Root: root, Project: pd.Name()}
		des, err := os.ReadDir(filepath.Join(root, pd.Name()))
		if err != nil {
			return fmt.Errorf("doctor: listing snapshots of %s: %w", pd.Name(), err)
		}
		for _, de := range des {
			id, ok := strings.CutPrefix(de.Name(), data.KindFork+"@")
			if !ok || !de.IsDir() || id == "" || c.protected[id] {
				continue
			}
			p := st.Path(de.Name())
			size, _ := fs.Usage(p)
			c.add(item{phase: phaseForkPoint, Finding: Finding{Kind: KindForkPoint, Severity: SeverityWarning,
				Env: id, Path: p, Destructive: true, Size: size,
				Message: fmt.Sprintf("fork point of env %s, which has no record (%s)", id, humanBytes(size)),
				Fix:     "destroy it (" + humanBytes(size) + ")"},
				fix: c.destroyIf(p, func(ctx context.Context) bool { return c.missing(ctx, id) })})
		}
		staging, err := st.StagingDirs()
		if err != nil {
			return fmt.Errorf("doctor: listing staging of %s: %w", pd.Name(), err)
		}
		for _, p := range staging {
			why, abandoned := c.stagingAbandoned(ctx, p)
			if !abandoned {
				continue
			}
			size, _ := fs.Usage(p)
			p := p
			c.add(item{phase: phaseStaging, Finding: Finding{Kind: KindStaging, Severity: SeverityWarning,
				Path: p, Destructive: true, Size: size,
				Message: fmt.Sprintf("snapshot staging %s (%s)", why, humanBytes(size)),
				Fix:     "remove it (" + humanBytes(size) + ")"},
				fix: func(ctx context.Context) error {
					if _, still := c.stagingAbandoned(ctx, p); !still {
						return nil
					}
					if err := c.destroyIf(p, func(context.Context) bool { return true })(ctx); err != nil {
						return err
					}
					if !within(c.opts.Dirs.DataRoot, p) {
						return fmt.Errorf("refusing to remove %s: outside the data root", p)
					}
					st.Abandon(p)
					return nil
				}})
		}
	}
	return nil
}

// stagingAbandoned reports whether staging path p was left by a process that is gone, or has no owner file and is
// older than stagingMaxAge.
func (c *checker) stagingAbandoned(ctx context.Context, p string) (why string, abandoned bool) {
	if owner, ok := data.StagingOwner(p); ok {
		alive, err := osproc.Alive(ctx, owner)
		if alive || err != nil {
			return "", false
		}
		return fmt.Sprintf("was left by pid %d, which is gone", owner.PID), true
	}
	var mod time.Time
	for _, q := range []string{p, p + ".owner"} {
		if fi, err := os.Lstat(q); err == nil && fi.ModTime().After(mod) {
			mod = fi.ModTime()
		}
	}
	if mod.IsZero() {
		return "", false
	}
	if age := c.now.Sub(mod); age >= stagingMaxAge {
		return fmt.Sprintf("has no owner and is %s old", age.Round(time.Minute)), true
	}
	return "", false
}

// checkDaemonFile finds a socket with no daemon behind it (FR-9).
func (c *checker) checkDaemonFile(ctx context.Context) {
	sock := c.opts.Dirs.Socket
	if sock == "" {
		return
	}
	fi, err := os.Lstat(sock)
	if err != nil || fi.IsDir() || c.daemonAlive(ctx) {
		return
	}
	c.add(item{phase: phaseDaemon, Finding: Finding{Kind: KindDaemonFile, Severity: SeverityWarning, Path: sock,
		Message: "daemon socket with no daemon behind it", Fix: "remove the socket file"},
		fix: func(ctx context.Context) error {
			if c.daemonAlive(ctx) {
				return nil
			}
			fi, err := os.Lstat(sock)
			if errors.Is(err, iofs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if fi.IsDir() {
				return fmt.Errorf("refusing to remove %s: a directory", sock)
			}
			if err := os.Remove(sock); err != nil && !errors.Is(err, iofs.ErrNotExist) {
				return err
			}
			return nil
		}})
}

func (c *checker) daemonAlive(ctx context.Context) bool {
	return c.opts.DaemonAlive != nil && c.opts.DaemonAlive(ctx)
}

// checkHost reports informational host health (FR-11). The container runtime is reported by loadContainers.
func (c *checker) checkHost(ctx context.Context) {
	info := func(msg string) {
		c.add(item{phase: phaseNone, Finding: Finding{Kind: KindHost, Severity: SeverityInfo, Message: msg}})
	}
	root := c.opts.Dirs.DataRoot
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		info(fmt.Sprintf("data root %s does not exist yet", root))
	} else if be, err := fs.Detect(ctx, root); err != nil {
		info(fmt.Sprintf("data root %s: cannot detect a backend: %v", root, err))
	} else {
		info(fmt.Sprintf("data root %s uses the %s backend", root, be.Kind()))
	}

	if addr := c.opts.ProxyAddr; addr != "" {
		if l, err := net.Listen("tcp", addr); err == nil {
			_ = l.Close()
			info(fmt.Sprintf("proxy address %s is free", addr))
		} else {
			msg := fmt.Sprintf("proxy address %s is in use", addr)
			if c.opts.DaemonAlive != nil && c.opts.DaemonAlive(ctx) {
				msg += " (the spwn daemon is running; `spwn daemon status` says whether it serves it)"
			}
			info(msg)
		}
	}

	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if addrs, err := net.DefaultResolver.LookupHost(rctx, "probe.localhost"); err == nil && len(addrs) > 0 {
		info("*.localhost names resolve with the system resolver")
	} else {
		info("*.localhost names do not resolve with the system resolver (browsers resolve them themselves)")
	}
}

// within reports whether p is strictly inside root.
func within(root, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(p))
	return err == nil && rel != "." && !filepath.IsAbs(rel) && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
