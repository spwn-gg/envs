package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/data"
	"github.com/spwn-gg/envs/internal/data/fs"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/registry"
)

// backends runs a test against the machine's detected backend (APFS on a Mac) and the portable copy fallback.
func backends(t *testing.T, fn func(t *testing.T, newEngine func(t *testing.T) *Engine)) {
	t.Helper()
	t.Run("detected", func(t *testing.T) {
		fn(t, func(t *testing.T) *Engine { return newTestEngine(t, t.TempDir()) })
	})
	t.Run("copy", func(t *testing.T) {
		fn(t, func(t *testing.T) *Engine {
			e := newTestEngine(t, t.TempDir())
			e.deps.Detect = func(ctx context.Context, dir string) (fs.Backend, error) { return fs.NewCopy(), nil }
			return e
		})
	})
}

// addVolume declares a named volume owned by service owner (empty: no owner), with every default.
func addVolume(s *config.Spec, name, owner, source string) *config.Volume {
	v := &config.Volume{Name: name, Kind: config.VolumeDir, Service: owner, Path: "{{ state.dir }}/data/" + name,
		Source: source, Fork: "auto", Quiesce: "auto"}
	s.Volumes[name] = v
	return v
}

func addSnapshot(s *config.Spec, name string, steps []string, inputs []string) *config.Snapshot {
	snap := &config.Snapshot{Name: name, From: "empty", Steps: steps, Inputs: inputs, Keep: 3, Stale: "rebuild"}
	s.Snapshots[name] = snap
	return snap
}

func readInt(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("%s holds %q: %v", path, b, err)
	}
	return n
}

func countLines(path string) int {
	b, _ := os.ReadFile(path)
	return strings.Count(string(b), "\n")
}

func mustUp(t *testing.T, e *Engine, spec *config.Spec, extra ...string) *Session {
	t.Helper()
	s, err := e.Up(context.Background(), UpOptions{Caller: caller(spec.Root, extra...), Spec: spec})
	if err != nil {
		t.Fatalf("Up %s: %v", spec.Root, err)
	}
	return s
}

func cleanupEnv(t *testing.T, e *Engine, s *Session, spec *config.Spec) {
	t.Helper()
	ctx := context.Background()
	_ = s.Stop(ctx)
	if err := e.Down(ctx, DownOptions{Caller: caller(spec.Root), ID: s.Env().ID, Spec: spec, RemoveWorktree: true}); err != nil {
		t.Errorf("Down: %v", err)
	}
}

func TestDataEntryLifecycle(t *testing.T) {
	backends(t, func(t *testing.T, newEngine func(*testing.T) *Engine) {
		e := newEngine(t)
		root := t.TempDir()
		spec := testSpec(root)
		w := addService(spec, "db", "writer", map[string]string{"HELPER_FILES": "{{ volumes.store.path }}/n"})
		w.Healthcheck = healthcheck(config.Healthcheck{Log: "writing"})
		d := addVolume(spec, "store", "db", "empty")
		d.URL = "file://{{ volumes.store.path }}"
		ctx := context.Background()

		s := mustUp(t, e, spec)
		env := s.Env()
		want := filepath.Join(e.deps.DataRoot, "envs", env.ID, "store")
		if env.Data["store"].Path != want {
			t.Fatalf("store path = %s, want %s", env.Data["store"].Path, want)
		}
		if got, _ := os.Readlink(filepath.Join(root, ".spwn", "data", "store")); got != want {
			t.Errorf(".spwn/data/store -> %q, want %q", got, want)
		}
		time.Sleep(50 * time.Millisecond)
		if n := readInt(t, filepath.Join(want, "n")); n < 2 {
			t.Errorf("writer wrote %d, want it running against the data path", n)
		}
		st, err := e.Status(ctx, "", root, spec)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Volumes) != 1 || st.Volumes[0].Path != want || st.Volumes[0].Size == 0 || st.Volumes[0].Backend == "" {
			t.Errorf("status volumes = %+v", st.Volumes)
		}

		// Re-up keeps the data.
		_ = s.Stop(ctx)
		marker := filepath.Join(want, "marker")
		if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		s = mustUp(t, e, spec)
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("re-up lost data: %v", err)
		}
		cleanupEnv(t, e, s, spec)
		if exists(filepath.Join(e.deps.DataRoot, "envs", env.ID)) {
			t.Errorf("down left the data root")
		}
		if exists(filepath.Join(root, ".spwn", "data", "store")) {
			t.Errorf("down left the symlink")
		}
	})
}

// goldenFixture is a worktree whose data entry comes from a golden snapshot with a step and a provision hook.
func goldenFixture(t *testing.T, root, counter string) *config.Spec {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "seed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "seed", "rows.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(root)
	spec.Name = "golden"
	db := addService(spec, "db", "sleep", nil)
	db.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	addVolume(spec, "db", "db", "snapshot:seeded")
	addSnapshot(spec, "seeded", []string{
		`cp {{ worktree.path }}/seed/rows.txt {{ volumes.db.path }}/rows.txt && echo step >> ` + counter,
	}, []string{"seed/**"})
	h := addHook(spec, config.HookProvision, "migrate", `echo migrated >> {{ volumes.db.path }}/migrations.log`)
	h.Inputs = []string{"seed/**"}
	h.DependsOn = []string{"db"}
	return spec
}

func TestGoldenSnapshotBuiltOnceAndCloned(t *testing.T) {
	backends(t, func(t *testing.T, newEngine func(*testing.T) *Engine) {
		e := newEngine(t)
		counter := filepath.Join(t.TempDir(), "steps")
		a := goldenFixture(t, t.TempDir(), counter)
		b := goldenFixture(t, t.TempDir(), counter)

		sa := mustUp(t, e, a)
		defer cleanupEnv(t, e, sa, a)
		sb := mustUp(t, e, b)
		defer cleanupEnv(t, e, sb, b)

		if n := countLines(counter); n != 1 {
			t.Fatalf("steps ran %d times, want once", n)
		}
		ea, eb := sa.Env(), sb.Env()
		if ea.Bases["db"] == "" || ea.Bases["db"] != eb.Bases["db"] || !strings.HasPrefix(ea.Bases["db"], "seeded@") {
			t.Fatalf("bases = %q and %q, want the same seeded@<hash>", ea.Bases["db"], eb.Bases["db"])
		}
		for _, env := range []registry.Env{ea, eb} {
			p := env.Data["db"].Path
			if b, _ := os.ReadFile(filepath.Join(p, "rows.txt")); string(b) != "v1\n" {
				t.Errorf("%s rows = %q", env.Slug, b)
			}
			// The build ran the migration once; the clones skip it because its hash travelled with the data.
			if n := countLines(filepath.Join(p, "migrations.log")); n != 1 {
				t.Errorf("%s: migrations ran %d times in total, want 1 (in the build)", env.Slug, n)
			}
		}
		views, err := e.Snapshots(context.Background(), "golden")
		if err != nil || len(views) != 1 || len(views[0].UsedBy) != 2 {
			t.Errorf("snapshots = %+v, %v", views, err)
		}
	})
}

func TestGoldenHashInputs(t *testing.T) {
	root := t.TempDir()
	spec := goldenFixture(t, root, filepath.Join(t.TempDir(), "steps"))
	hash := func() string {
		h, err := data.GoldenHash(spec, "seeded", "")
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	base := hash()
	_ = os.WriteFile(filepath.Join(root, "unrelated.txt"), []byte("x"), 0o644)
	if hash() != base {
		t.Errorf("an unrelated file changed the hash")
	}
	_ = os.WriteFile(filepath.Join(root, "seed", "rows.txt"), []byte("v2\n"), 0o644)
	changedInput := hash()
	if changedInput == base {
		t.Errorf("an input change kept the hash")
	}
	spec.Snapshots["seeded"].Steps = append(spec.Snapshots["seeded"].Steps, "true")
	if hash() == changedInput {
		t.Errorf("a definition change kept the hash")
	}
	prev := hash()
	spec.Hooks[config.HookProvision][0].Run += " # v2"
	if hash() == prev {
		t.Errorf("a provision hook change kept the hash")
	}
	// PRD 014 FR-19: a provision hook's depends_on and the post_start entries of a captured volume's owner count.
	prev = hash()
	spec.Hooks[config.HookProvision][0].DependsOn = nil
	if hash() == prev {
		t.Errorf("a provision depends_on change kept the hash")
	}
	prev = hash()
	spec.Services["db"].PostStart = []config.ServiceHook{{Service: "db", Kind: config.PostStart, Name: "seed", Command: "seed"}}
	if hash() == prev {
		t.Errorf("a post_start entry on the volume's owner kept the hash")
	}
	prev = hash()
	spec.Services["db"].PostStart[0].Command = "seed --more"
	cur := hash()
	if cur == prev {
		t.Errorf("a post_start command change kept the hash")
	}
	if hash() != cur {
		t.Errorf("the hash is not stable")
	}
}

func TestGoldenRebuildStaleAndRetention(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	counter := filepath.Join(t.TempDir(), "steps")
	root := t.TempDir()
	spec := goldenFixture(t, root, counter)
	spec.Snapshots["seeded"].Keep = 1
	ctx := context.Background()

	s1 := mustUp(t, e, spec)
	first := s1.Env().Bases["db"]
	cleanupEnv(t, e, s1, spec)

	// An input change rebuilds; keep = 1 prunes the old version, which no live env uses.
	_ = os.WriteFile(filepath.Join(root, "seed", "rows.txt"), []byte("v2\n"), 0o644)
	s2 := mustUp(t, e, spec)
	second := s2.Env().Bases["db"]
	if second == first || countLines(counter) != 2 {
		t.Fatalf("rebuild: %s -> %s, steps %d", first, second, countLines(counter))
	}
	if _, err := e.store("golden").Get(first); !errors.Is(err, data.ErrNotFound) {
		t.Errorf("old version %s survived keep = 1: %v", first, err)
	}

	// While s2 is live its base is protected even beyond keep.
	_ = os.WriteFile(filepath.Join(root, "seed", "rows.txt"), []byte("v3\n"), 0o644)
	other := goldenFixture(t, t.TempDir(), counter)
	_ = os.WriteFile(filepath.Join(other.Root, "seed", "rows.txt"), []byte("v3\n"), 0o644)
	other.Snapshots["seeded"].Keep = 1
	s3 := mustUp(t, e, other)
	if _, err := e.store("golden").Get(second); err != nil {
		t.Errorf("in-use version %s was pruned: %v", second, err)
	}
	cleanupEnv(t, e, s3, other)

	// stale = "use" starts from the newest existing version without building.
	_ = os.WriteFile(filepath.Join(root, "seed", "rows.txt"), []byte("v4\n"), 0o644)
	spec.Snapshots["seeded"].Stale = "use"
	before := countLines(counter)
	cleanupEnv(t, e, s2, spec)
	var log strings.Builder
	s4, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	if countLines(counter) != before || !strings.Contains(log.String(), `stale = "use"`) {
		t.Errorf("stale = use built anyway or did not warn:\n%s", log.String())
	}
	cleanupEnv(t, e, s4, spec)
}

func TestGoldenLayers(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	counter := filepath.Join(t.TempDir(), "steps")
	spec := goldenFixture(t, t.TempDir(), counter)
	addSnapshot(spec, "fixtures", []string{`echo fixture > {{ volumes.db.path }}/fixture.txt`}, []string{"seed/**"}).From = "seeded"
	spec.Volumes["db"].Source = "snapshot:fixtures"
	s := mustUp(t, e, spec)
	defer cleanupEnv(t, e, s, spec)
	p := s.Env().Data["db"].Path
	for _, f := range []string{"rows.txt", "fixture.txt"} {
		if !exists(filepath.Join(p, f)) {
			t.Errorf("layered snapshot lacks %s", f)
		}
	}
	if !strings.HasPrefix(s.Env().Bases["db"], "fixtures@") {
		t.Errorf("base = %s", s.Env().Bases["db"])
	}
}

func TestGoldenConcurrentBuildRunsOnce(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	counter := filepath.Join(t.TempDir(), "steps")
	specs := []*config.Spec{goldenFixture(t, t.TempDir(), counter), goldenFixture(t, t.TempDir(), counter)}
	for _, s := range specs {
		s.Snapshots["seeded"].Steps[0] = "sleep 0.3; " + s.Snapshots["seeded"].Steps[0]
	}
	sessions := make([]*Session, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, s := range specs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sessions[i], errs[i] = e.Up(context.Background(), UpOptions{Caller: caller(s.Root), Spec: s})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("up %d: %v", i, err)
		}
		defer cleanupEnv(t, e, sessions[i], specs[i])
	}
	if n := countLines(counter); n != 1 {
		t.Errorf("concurrent ups ran the steps %d times, want 1", n)
	}
}

func TestGoldenInterruptedBuildLeavesNothing(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := goldenFixture(t, root, filepath.Join(t.TempDir(), "steps"))
	orig := spec.Snapshots["seeded"].Steps[0]
	spec.Snapshots["seeded"].Steps[0] = "sleep 30"
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err == nil {
		t.Fatal("up finished despite the interrupted build")
	}
	if s != nil {
		_ = s.Stop(context.Background())
	}
	views, _ := e.Snapshots(context.Background(), "golden")
	if len(views) != 0 {
		t.Fatalf("an interrupted build published %+v", views)
	}
	all, _ := e.deps.Store.List(context.Background())
	for _, env := range all {
		if strings.HasPrefix(env.Label, "build ") {
			t.Errorf("build env %s left registered", env.Slug)
		}
	}
	assertDoctorClean(t, e)
	spec.Snapshots["seeded"].Steps[0] = orig
	s2 := mustUp(t, e, spec)
	cleanupEnv(t, e, s2, spec)
}

func TestSaveAndReset(t *testing.T) {
	backends(t, func(t *testing.T, newEngine func(*testing.T) *Engine) {
		e := newEngine(t)
		root := t.TempDir()
		spec := goldenFixture(t, root, filepath.Join(t.TempDir(), "steps"))
		addHook(spec, config.HookPostReset, "fixtures", `echo reset >> {{ state.dir }}/post_reset.log`)
		ctx := context.Background()
		s := mustUp(t, e, spec)
		defer func() { cleanupEnv(t, e, s, spec) }()
		env := s.Env()
		p := env.Data["db"].Path

		// Break the data, save it, break it more.
		_ = os.WriteFile(filepath.Join(p, "rows.txt"), []byte("broken\n"), 0o644)
		meta, err := e.Save(ctx, SaveOptions{Caller: caller(root), Spec: spec, Target: Target{ID: env.ID}})
		if err != nil || meta.ID != "save@1" {
			t.Fatalf("save = %+v, %v", meta, err)
		}
		_ = os.WriteFile(filepath.Join(p, "rows.txt"), []byte("worse\n"), 0o644)

		// Reset to base restores the golden contents, keeps id and ports, and runs post_reset.
		_ = s.Stop(ctx)
		s, err = e.Reset(ctx, ResetOptions{Caller: caller(root), Spec: spec, Target: Target{ID: env.ID}})
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(p, "rows.txt")); string(b) != "v1\n" {
			t.Errorf("after reset rows = %q, want the golden v1", b)
		}
		got := s.Env()
		if got.ID != env.ID || got.PortBase != env.PortBase || got.State != registry.StateRunning {
			t.Errorf("reset changed identity or state: %+v", got)
		}
		if countLines(filepath.Join(root, ".spwn", "post_reset.log")) != 1 {
			t.Errorf("post_reset did not run once")
		}
		if n := countLines(filepath.Join(p, "migrations.log")); n != 1 {
			t.Errorf("reset to the golden base re-ran migrations (%d lines)", n)
		}

		// --to a save point.
		_ = s.Stop(ctx)
		s, err = e.Reset(ctx, ResetOptions{Caller: caller(root), Spec: spec, Target: Target{ID: env.ID}, To: "save@1"})
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(p, "rows.txt")); string(b) != "broken\n" {
			t.Errorf("after reset --to save@1 rows = %q", b)
		}
		_ = s.Stop(ctx)
		if _, err := e.Reset(ctx, ResetOptions{Caller: caller(root), Spec: spec, Target: Target{ID: env.ID}, To: "nope@1"}); err == nil {
			t.Errorf("reset to a missing snapshot succeeded")
		}
		s = mustUp(t, e, spec)
	})
}

func TestResetEmptyEntryRerunsProvision(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := testSpec(root)
	addService(spec, "db", "sleep", nil)
	addVolume(spec, "db", "db", "empty")
	h := addHook(spec, config.HookProvision, "migrate", `echo migrated >> {{ volumes.db.path }}/migrations.log`)
	h.Inputs, h.DependsOn = []string{"spwn.toml"}, []string{"db"}
	_ = os.WriteFile(filepath.Join(root, "spwn.toml"), []byte("version = 1\n"), 0o644)
	ctx := context.Background()
	s := mustUp(t, e, spec)
	p := s.Env().Data["db"].Path
	_ = s.Stop(ctx)
	s = mustUp(t, e, spec)
	if n := countLines(filepath.Join(p, "migrations.log")); n != 1 {
		t.Fatalf("re-up re-ran provision (%d)", n)
	}
	_ = s.Stop(ctx)
	s, err := e.Reset(ctx, ResetOptions{Caller: caller(root), Spec: spec, Target: Target{Worktree: root}})
	if err != nil {
		t.Fatal(err)
	}
	if n := countLines(filepath.Join(p, "migrations.log")); n != 1 {
		t.Errorf("after reset to empty, migrations.log has %d lines, want 1 (fresh run on empty data)", n)
	}
	cleanupEnv(t, e, s, spec)
}

// gitRepo makes root a git repository with one commit and an untracked file, like a worktree mid-task.
func gitRepo(t *testing.T, root string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = root
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	run("init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, "README"), []byte("hi\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".gitignore"), []byte("node_modules/\n"), 0o644)
	run("add", ".")
	run("commit", "-q", "-m", "init")
}

// forkFixture is a git worktree with a web service, a writer that owns entry a and writes entries a and b, an idle
// owner of b, and hooks that record their env ids.
func forkFixture(t *testing.T, root string) *config.Spec {
	t.Helper()
	gitRepo(t, root)
	spec := testSpec(root)
	spec.Name = "forky"
	spec.Fork = config.Fork{Worktree: "clone", Branch: "spwn/{{ env.slug }}"}
	addPort(spec, "web", "web", config.ProtocolHTTP)
	web := addService(spec, "web", "serve", map[string]string{"HELPER_PORTVAR": "WEB_PORT"})
	web.Healthcheck = healthcheck(config.Healthcheck{HTTP: "/"})
	wr := addService(spec, "writer", "writer", map[string]string{"HELPER_FILES": "{{ volumes.a.path }}/n,{{ volumes.b.path }}/n"})
	wr.Healthcheck = healthcheck(config.Healthcheck{Log: "writing"})
	idle := addService(spec, "idle", "sleep", nil)
	idle.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	addVolume(spec, "a", "writer", "empty")
	addVolume(spec, "b", "idle", "empty")
	addHook(spec, config.HookCreate, "deps", `echo c >> {{ worktree.path }}/create.count`)
	addHook(spec, config.HookPreFork, "pre", `echo "$SPWN_ENV_ID" > {{ worktree.path }}/pre_fork.id`)
	addHook(spec, config.HookPostFork, "post", `echo "$SPWN_ENV_ID $SPWN_PARENT_ID" > {{ worktree.path }}/post_fork.ids`)
	return spec
}

func TestForkWorld(t *testing.T) {
	backends(t, func(t *testing.T, newEngine func(*testing.T) *Engine) {
		e := newEngine(t)
		root := t.TempDir()
		spec := forkFixture(t, root)
		_ = os.WriteFile(filepath.Join(root, "notes.txt"), []byte("untracked work\n"), 0o644)
		_ = os.MkdirAll(filepath.Join(root, "node_modules"), 0o755)
		_ = os.WriteFile(filepath.Join(root, "node_modules", "dep.js"), []byte("x"), 0o644)
		ctx := context.Background()
		parent := mustUp(t, e, spec)
		defer cleanupEnv(t, e, parent, spec)
		penv := parent.Env()
		time.Sleep(30 * time.Millisecond)

		// Every owner is frozen before anything is copied.
		var frozenOK bool
		testHookFrozen = func(pgids []int) {
			frozenOK = len(pgids) == 2
			for _, g := range pgids {
				if !osproc.Stopped(g) {
					frozenOK = false
				}
			}
		}
		defer func() { testHookFrozen = nil }()

		child, res, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: penv.ID}, Label: "try"})
		if err != nil {
			t.Fatalf("fork: %v", err)
		}
		cenv := child.Env()
		if !frozenOK {
			t.Errorf("owners were not all frozen together before the copy")
		}
		if res.PauseMS < 0 || res.ID != cenv.ID || res.Parent != penv.ID || res.Label != "try" {
			t.Errorf("result = %+v", res)
		}
		if cenv.PortBase == penv.PortBase || cenv.Slug == penv.Slug {
			t.Errorf("child shares parent's ports or slug")
		}
		if got := httpGet(t, cenv.Ports["web"]); got != cenv.Slug+" " {
			t.Errorf("child web answered %q", got)
		}
		if got := httpGet(t, penv.Ports["web"]); got != penv.Slug+" " {
			t.Errorf("parent web answered %q", got)
		}

		// The two entries are a consistent cut: b was written right after a on each tick.
		fp := e.store("forky").Path("fork@" + cenv.ID)
		na, nb := readInt(t, filepath.Join(fp, "a", "n")), readInt(t, filepath.Join(fp, "b", "n"))
		if nb != na && nb != na-1 {
			t.Errorf("fork point a=%d b=%d; want b in {a-1, a}", na, nb)
		}
		// Isolation both ways.
		_ = os.WriteFile(filepath.Join(cenv.Data["b"].Path, "child-only"), []byte("x"), 0o644)
		if exists(filepath.Join(penv.Data["b"].Path, "child-only")) {
			t.Errorf("a child write reached the parent")
		}
		_ = os.WriteFile(filepath.Join(penv.Data["b"].Path, "parent-only"), []byte("x"), 0o644)
		if exists(filepath.Join(cenv.Data["b"].Path, "parent-only")) {
			t.Errorf("a parent write reached the child")
		}

		// The worktree: untracked and ignored files, same status, own branch, create hooks skipped.
		cw := cenv.Worktree
		if cw != root+"-"+cenv.Slug {
			t.Errorf("child worktree = %s", cw)
		}
		for _, f := range []string{"notes.txt", "node_modules/dep.js"} {
			if !exists(filepath.Join(cw, f)) {
				t.Errorf("child worktree lacks %s", f)
			}
		}
		if br := gitOut(t, cw, "rev-parse", "--abbrev-ref", "HEAD"); br != "spwn/"+cenv.Slug {
			t.Errorf("child branch = %s", br)
		}
		if a, b := gitOut(t, root, "status", "--porcelain"), gitOut(t, cw, "status", "--porcelain"); stripOwn(a) != stripOwn(b) {
			t.Errorf("status differs:\nparent %q\nchild  %q", a, b)
		}
		if n := countLines(filepath.Join(cw, "create.count")); n != 1 {
			t.Errorf("create hooks ran in the child (%d lines)", n)
		}
		if b, _ := os.ReadFile(filepath.Join(root, "pre_fork.id")); strings.TrimSpace(string(b)) != penv.ID {
			t.Errorf("pre_fork saw %q", b)
		}
		if b, _ := os.ReadFile(filepath.Join(cw, "post_fork.ids")); strings.TrimSpace(string(b)) != cenv.ID+" "+penv.ID {
			t.Errorf("post_fork saw %q", b)
		}

		// Reset in the child returns to the fork point, not to empty.
		_ = child.Stop(ctx)
		time.Sleep(10 * time.Millisecond)
		child, err = e.Reset(ctx, ResetOptions{Caller: caller(cw), Spec: spec, Target: Target{ID: cenv.ID}})
		if err != nil {
			t.Fatal(err)
		}
		_ = child.Stop(ctx)
		if exists(filepath.Join(cenv.Data["b"].Path, "child-only")) {
			t.Errorf("reset kept a post-fork write")
		}
		if nb := readInt(t, filepath.Join(cenv.Data["b"].Path, "n")); nb < 1 {
			t.Errorf("reset did not restore fork-point data")
		}

		// Down of the parent brings the child down first; the child's worktree holds uncommitted work, so it is
		// kept unless forced (cleanupEnv forces).
		var log strings.Builder
		_ = parent.Stop(ctx)
		if err := e.Down(ctx, DownOptions{Caller: caller(root), ID: penv.ID, Spec: spec, Log: &log}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(log.String(), "kept     worktree") || !exists(cw) {
			t.Errorf("dirty child worktree was not kept:\n%s", log.String())
		}
		if _, err := e.deps.Store.Get(ctx, cenv.ID); err == nil {
			t.Errorf("child record survived the parent's down")
		}
		if exists(fp) {
			t.Errorf("fork point survived the child's down")
		}
	})
}

func TestForkCleanChildWorktreeRemoved(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := forkFixture(t, root)
	spec.Hooks[config.HookCreate] = nil
	spec.Hooks[config.HookPreFork] = nil
	spec.Hooks[config.HookPostFork] = nil
	ctx := context.Background()
	parent := mustUp(t, e, spec)
	defer cleanupEnv(t, e, parent, spec)
	child, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{Worktree: root}})
	if err != nil {
		t.Fatal(err)
	}
	cenv := child.Env()
	_ = child.Stop(ctx)
	var log strings.Builder
	if err := e.Down(ctx, DownOptions{Caller: caller(cenv.Worktree), ID: cenv.ID, Spec: spec, Log: &log}); err != nil {
		t.Fatal(err)
	}
	if exists(cenv.Worktree) || gitOut(t, root, "branch", "--list", cenv.Branch) != "" {
		t.Errorf("clean child worktree or branch kept:\n%s", log.String())
	}
	if st, _ := e.Status(ctx, penvID(parent), "", spec); len(st.Children) != 0 {
		t.Errorf("parent still lists children %v", st.Children)
	}
}

func penvID(s *Session) string { return s.Env().ID }

func TestForkShared(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := forkFixture(t, root)
	ctx := context.Background()
	parent := mustUp(t, e, spec)
	defer cleanupEnv(t, e, parent, spec)
	child, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{Worktree: root}, Worktree: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	cenv := child.Env()
	if cenv.Worktree != root || cenv.StateDir != filepath.Join(root, ".spwn", "forks", cenv.Slug) {
		t.Errorf("shared child worktree %s state %s", cenv.Worktree, cenv.StateDir)
	}
	if !exists(filepath.Join(cenv.StateDir, "logs", "web.log")) {
		t.Errorf("shared child logs not in its own state dir")
	}
	shared, err := e.SharedChildren(ctx, root)
	if err != nil || len(shared) != 1 || shared[0].ID != cenv.ID {
		t.Errorf("shared children = %+v, %v", shared, err)
	}
	if st, _ := e.Status(ctx, "", root, spec); st.ID != penvID(parent) {
		t.Errorf("worktree status shows %s, want the parent", st.Slug)
	}
	_ = child.Stop(ctx)
	if err := e.Down(ctx, DownOptions{Caller: caller(root), ID: cenv.ID, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.Status(ctx, "", root, spec); st == nil || st.ID != penvID(parent) {
		t.Errorf("down of a shared child took the parent's index")
	}
}

type failingBackend struct {
	fs.Backend
	failOn string
	panic  bool
}

func (f failingBackend) Clone(ctx context.Context, src, dst string) error {
	if strings.HasSuffix(src, string(os.PathSeparator)+f.failOn) {
		if f.panic {
			panic("backend exploded")
		}
		return errors.New("disk on fire")
	}
	return f.Backend.Clone(ctx, src, dst)
}

func TestForkFailureResumesParentAndLeavesNothing(t *testing.T) {
	for _, tc := range []string{"clone error", "panic", "cancel"} {
		t.Run(tc, func(t *testing.T) {
			e := newTestEngine(t, t.TempDir())
			if tc != "cancel" {
				// Installed before up, so the parent's entries record this backend and the fork uses it.
				e.deps.Detect = func(ctx context.Context, dir string) (fs.Backend, error) {
					return failingBackend{Backend: fs.NewCopy(), failOn: "b", panic: tc == "panic"}, nil
				}
			}
			root := t.TempDir()
			spec := forkFixture(t, root)
			parent := mustUp(t, e, spec)
			defer cleanupEnv(t, e, parent, spec)
			penv := parent.Env()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch tc {
			case "cancel":
				testHookFrozen = func([]int) { cancel() }
				defer func() { testHookFrozen = nil }()
			}
			func() {
				defer func() { _ = recover() }()
				_, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: penv.ID}})
				if err == nil {
					t.Errorf("fork succeeded")
				}
			}()
			for name, rec := range penv.Services {
				if osproc.Stopped(rec.PID) {
					t.Errorf("parent service %s left frozen", name)
				}
			}
			all, _ := e.deps.Store.List(context.Background())
			if len(all) != 1 {
				t.Errorf("%d envs registered after a failed fork, want only the parent", len(all))
			}
			p, _ := e.deps.Store.Get(context.Background(), penv.ID)
			if len(p.Children) != 0 {
				t.Errorf("parent lists children %v", p.Children)
			}
			matches, _ := filepath.Glob(root + "-*")
			if len(matches) != 0 {
				t.Errorf("child worktree left: %v", matches)
			}
			ents, _ := os.ReadDir(filepath.Join(e.deps.DataRoot, "envs"))
			if len(ents) != 1 {
				t.Errorf("%d data roots after a failed fork, want 1", len(ents))
			}
			assertDoctorClean(t, e)
		})
	}
}

func TestFrozenEnvRefused(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := forkFixture(t, root)
	ctx := context.Background()
	parent := mustUp(t, e, spec)
	defer cleanupEnv(t, e, parent, spec)
	g := parent.Env().Services["idle"].PGID
	if err := osproc.Freeze(ctx, g); err != nil {
		t.Fatal(err)
	}
	defer osproc.Thaw(ctx, g)
	deadline := time.Now().Add(2 * time.Second)
	for !osproc.Stopped(g) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if _, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{Worktree: root}}); !errors.Is(err, ErrFrozen) {
		t.Errorf("fork of a frozen env: %v, want ErrFrozen", err)
	}
	if _, err := e.Save(ctx, SaveOptions{Caller: caller(root), Spec: spec, Target: Target{Worktree: root}}); !errors.Is(err, ErrFrozen) {
		t.Errorf("save of a frozen env: %v, want ErrFrozen", err)
	}
}

func TestForkRefusesUnsupportedModes(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := forkFixture(t, root)
	ctx := context.Background()
	parent := mustUp(t, e, spec)
	defer cleanupEnv(t, e, parent, spec)
	if _, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{Worktree: root}, Worktree: "branch"}); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "R19") {
		t.Errorf("branch mode: %v", err)
	}
	spec.Volumes["a"].Quiesce = "stop"
	if _, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{Worktree: root}}); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "supervised by the daemon") {
		t.Errorf("quiesce stop: %v", err)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := c.Output()
	if err != nil {
		t.Fatalf("git %v in %s: %v", args, dir, err)
	}
	return strings.TrimSpace(string(out))
}

// stripOwn drops the hook marker files the fixture writes into the worktree, which differ by design.
func stripOwn(status string) string {
	var keep []string
	for _, l := range strings.Split(status, "\n") {
		if strings.Contains(l, "fork") || strings.Contains(l, "create.count") {
			continue
		}
		keep = append(keep, l)
	}
	return strings.Join(keep, "\n")
}

// TestGoldenBuildServiceUsesUncapturedEntry is a regression test: a build service may reference a data entry the
// snapshot does not capture; the entry exists in the build env but is not kept.
func TestGoldenBuildServiceUsesUncapturedEntry(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := testSpec(root)
	spec.Name = "uncaptured"
	w := addService(spec, "writer", "writer", map[string]string{"HELPER_FILES": "{{ volumes.a.path }}/n,{{ volumes.b.path }}/n"})
	w.Healthcheck = healthcheck(config.Healthcheck{Log: "writing"})
	addVolume(spec, "a", "writer", "snapshot:seeded")
	addVolume(spec, "b", "", "empty")
	snap := addSnapshot(spec, "seeded", []string{"echo seeded > {{ volumes.a.path }}/seed"}, nil)
	snap.Volumes = []string{"a"}
	s := mustUp(t, e, spec)
	defer cleanupEnv(t, e, s, spec)
	id := s.Env().Bases["a"]
	meta, err := e.store("uncaptured").Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(meta.Entries, ",") != "a" || exists(filepath.Join(e.store("uncaptured").Path(id), "b")) {
		t.Errorf("snapshot entries = %v; b must not be captured", meta.Entries)
	}
	if !exists(filepath.Join(s.Env().Data["a"].Path, "seed")) {
		t.Errorf("a was not restored from the snapshot")
	}
}

// TestSaveWhileWriting: a save taken while a service writes is a consistent cut of every entry (PRD 004 FR-9).
func TestSaveWhileWriting(t *testing.T) {
	backends(t, func(t *testing.T, newEngine func(*testing.T) *Engine) {
		e := newEngine(t)
		root := t.TempDir()
		spec := testSpec(root)
		spec.Name = "saves"
		w := addService(spec, "writer", "writer", map[string]string{"HELPER_FILES": "{{ volumes.a.path }}/n,{{ volumes.b.path }}/n"})
		w.Healthcheck = healthcheck(config.Healthcheck{Log: "writing"})
		idle := addService(spec, "idle", "sleep", nil)
		idle.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
		addVolume(spec, "a", "writer", "empty")
		addVolume(spec, "b", "idle", "empty")
		s := mustUp(t, e, spec)
		defer cleanupEnv(t, e, s, spec)
		time.Sleep(50 * time.Millisecond)
		for i := 1; i <= 3; i++ {
			meta, err := e.Save(context.Background(), SaveOptions{Caller: caller(root), Spec: spec, Target: Target{Worktree: root}, Name: "cut"})
			if err != nil {
				t.Fatal(err)
			}
			if meta.ID != "cut@"+strconv.Itoa(i) {
				t.Errorf("save %d id = %s", i, meta.ID)
			}
			p := e.store("saves").Path(meta.ID)
			na, nb := readInt(t, filepath.Join(p, "a", "n")), readInt(t, filepath.Join(p, "b", "n"))
			if na < 1 || (nb != na && nb != na-1) {
				t.Errorf("save %s: a=%d b=%d, want b in {a-1, a}", meta.ID, na, nb)
			}
		}
		if rec := s.Env().Services["writer"]; osproc.Stopped(rec.PID) {
			t.Errorf("writer left frozen after save")
		}
	})
}

// TestGoldenHashesHoldWithAnEmptyCache is a regression test from the first bench-world run: an env whose entries
// come from one golden snapshot plus an empty, uncaptured cache entry must skip the provision hooks the build ran.
func TestGoldenHashesHoldWithAnEmptyCache(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := goldenFixture(t, root, filepath.Join(t.TempDir(), "steps"))
	cache := addService(spec, "cache", "sleep", nil)
	cache.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	addVolume(spec, "cache", "cache", "empty")
	spec.Snapshots["seeded"].Volumes = []string{"db"}
	ctx := context.Background()
	s := mustUp(t, e, spec)
	defer cleanupEnv(t, e, s, spec)
	env := s.Env()
	if n := countLines(filepath.Join(env.Data["db"].Path, "migrations.log")); n != 1 {
		t.Errorf("migrations ran %d times in total, want 1 (in the build only)", n)
	}
	if !exists(env.Data["cache"].Path) {
		t.Errorf("empty cache entry not created")
	}
	// Reset to bases keeps them valid too.
	_ = s.Stop(ctx)
	s, err := e.Reset(ctx, ResetOptions{Caller: caller(root), Spec: spec, Target: Target{ID: env.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if n := countLines(filepath.Join(env.Data["db"].Path, "migrations.log")); n != 1 {
		t.Errorf("after reset migrations ran %d times in total, want 1", n)
	}
}
