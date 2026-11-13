package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/registry"
)

// deadOwner is a pid no process has, so envs it "owns" look orphaned.
var deadOwner = registry.Process{PID: 1 << 22}

// daemonPair returns an engine standing in for a daemon that will die (its Self is a dead pid) and one for the
// next daemon (this test process), sharing a registry and data root.
func daemonPair(t *testing.T) (first, next *Engine) {
	t.Helper()
	state := t.TempDir()
	first = newTestEngine(t, state)
	first.deps.Self = deadOwner
	next = newTestEngine(t, state)
	return first, next
}

func supervisedSpec(t *testing.T, root string) *config.Spec {
	t.Helper()
	spec := testSpec(root)
	spec.Name = "sup"
	addPort(spec, "web", "web", config.ProtocolHTTP)
	web := addService(spec, "web", "serve", map[string]string{"HELPER_PORTVAR": "WEB_PORT"})
	web.Healthcheck = healthcheck(config.Healthcheck{HTTP: "/"})
	worker := addService(spec, "worker", "sleep", nil)
	worker.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	return spec
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestDetachThenAdopt(t *testing.T) {
	first, next := daemonPair(t)
	root := t.TempDir()
	spec := supervisedSpec(t, root)
	next.deps.LoadSpec = func(_ context.Context, env *registry.Env) (*config.Spec, error) { return specFor(spec, env), nil }
	ctx := context.Background()
	s, err := first.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	first.Keep(s)
	before := s.Env()
	first.DetachAll() // the daemon exits; services keep running (PRD 007 FR-9)
	for name, rec := range before.Services {
		if alive, _ := osproc.Alive(ctx, osproc.Identity{PID: rec.PID, StartTime: rec.StartTime}); !alive {
			t.Fatalf("%s died when the daemon detached", name)
		}
	}

	// While no daemon runs, the worker dies.
	_ = syscall.Kill(-before.Services["worker"].PGID, syscall.SIGKILL)
	waitFor(t, "worker to die", func() bool { return !osproc.GroupAlive(before.Services["worker"].PGID) })

	if err := next.AdoptOrphans(ctx, caller(root), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = next.Release(ctx, before.ID, true)
		_ = next.Down(ctx, DownOptions{Caller: caller(root), ID: before.ID, Spec: spec})
	})
	adopted, _ := next.deps.Store.Get(ctx, before.ID)
	if adopted.Owner == nil || adopted.Owner.PID != os.Getpid() {
		t.Errorf("owner after adoption = %+v", adopted.Owner)
	}
	if adopted.Services["web"].PID != before.Services["web"].PID {
		t.Errorf("healthy web was restarted on adoption")
	}
	if adopted.Services["worker"].Restarts != 1 || adopted.Services["worker"].PID == before.Services["worker"].PID {
		t.Errorf("dead worker not restarted on adoption: %+v", adopted.Services["worker"])
	}
	if got := httpGet(t, before.Ports["web"]); got != before.Slug+" " {
		t.Errorf("web answered %q", got)
	}

	// An adopted (non-child) web that dies is restarted by polling supervision.
	_ = syscall.Kill(-adopted.Services["web"].PGID, syscall.SIGKILL)
	waitFor(t, "web restart", func() bool {
		r, _ := next.deps.Store.Get(ctx, before.ID)
		return r.Services["web"].Restarts == 1 && r.Services["web"].Ready
	})
}

func TestAdoptSkipsLiveOwnersAndBuilds(t *testing.T) {
	_, next := daemonPair(t)
	ctx := context.Background()
	live := &registry.Env{ID: registry.NewID(time.Now()), Slug: "live", State: registry.StateRunning, Worktree: t.TempDir(),
		Owner: &registry.Process{PID: os.Getppid()}}
	build := &registry.Env{ID: registry.NewID(time.Now()), Slug: "bld1", State: registry.StateRunning, Worktree: t.TempDir(),
		Label: "build seeded", Owner: &deadOwner}
	for _, env := range []*registry.Env{live, build} {
		if err := next.deps.Store.Put(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	if err := next.AdoptOrphans(ctx, caller(""), nil); err != nil {
		t.Fatal(err)
	}
	if n := len(next.Supervised()); n != 0 {
		t.Errorf("adopted %d envs, want none", n)
	}
}

func TestDownReleasesSupervision(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := supervisedSpec(t, root)
	ctx := context.Background()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	e.Keep(s)
	env := s.Env()
	if err := e.Down(ctx, DownOptions{Caller: caller(root), ID: env.ID, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, e, env)
	if n := len(e.Supervised()); n != 0 {
		t.Errorf("%d sessions still supervised", n)
	}
	time.Sleep(300 * time.Millisecond)
	for name, rec := range env.Services {
		if osproc.GroupAlive(rec.PGID) {
			t.Errorf("%s came back after down", name)
		}
	}
}

func TestResetInPlace(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := goldenFixture(t, root, filepath.Join(t.TempDir(), "steps"))
	ctx := context.Background()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	e.Keep(s)
	env := s.Env()
	_ = os.WriteFile(filepath.Join(env.Data["db"].Path, "rows.txt"), []byte("broken\n"), 0o644)
	var log strings.Builder
	s2, err := e.Reset(ctx, ResetOptions{Caller: caller(root), Spec: spec, Target: Target{ID: env.ID}, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	e.Keep(s2)
	t.Cleanup(func() { _ = e.Down(ctx, DownOptions{Caller: caller(root), ID: env.ID, Spec: spec}) })
	if strings.Contains(log.String(), "taking over") {
		t.Errorf("reset of a supervised env took it over:\n%s", log.String())
	}
	if b, _ := os.ReadFile(filepath.Join(env.Data["db"].Path, "rows.txt")); string(b) != "v1\n" {
		t.Errorf("rows = %q", b)
	}
	if got := s2.Env(); got.ID != env.ID || got.PortBase != env.PortBase || got.State != registry.StateRunning {
		t.Errorf("after reset: %+v", got)
	}
	if n := len(e.Supervised()); n != 1 {
		t.Errorf("%d supervised after reset, want 1", n)
	}
}

func TestForkQuiesceStop(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := forkFixture(t, root)
	spec.Hooks[config.HookCreate] = nil
	spec.Volumes["a"].Quiesce = "stop"
	ctx := context.Background()
	parent, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	e.Keep(parent)
	penv := parent.Env()
	t.Cleanup(func() {
		_ = e.Down(ctx, DownOptions{Caller: caller(root), ID: penv.ID, Spec: spec, RemoveWorktree: true})
	})
	time.Sleep(30 * time.Millisecond)
	child, res, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: penv.ID}})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	e.Keep(child)
	after, _ := e.deps.Store.Get(ctx, penv.ID)
	w := after.Services["writer"]
	if w.PID == penv.Services["writer"].PID {
		t.Errorf("writer was not stopped and started (quiesce = stop)")
	}
	if w.Restarts != 0 || after.State != registry.StateRunning {
		t.Errorf("stop counted as a failure: restarts %d, state %s", w.Restarts, after.State)
	}
	fp := e.store("forky").Path("fork@" + res.ID)
	if na, nb := readInt(t, filepath.Join(fp, "a", "n")), readInt(t, filepath.Join(fp, "b", "n")); nb != na && nb != na-1 {
		t.Errorf("fork point a=%d b=%d", na, nb)
	}
}

func TestRoutes(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := supervisedSpec(t, root)
	addPort(spec, "web", "admin", config.ProtocolHTTP)
	if err := os.WriteFile(filepath.Join(root, "spwn.toml"), []byte(`version = 1
name = "sup"
[services.web]
run = "true"
ports = ["web", "admin", "pg/tcp"]
`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	env := &registry.Env{ID: registry.NewID(time.Now()), Slug: "abcd", State: registry.StateRunning, Worktree: root,
		Ports: map[string]int{"web": 41000, "admin": 41001, "pg": 41002}}
	stopped := &registry.Env{ID: registry.NewID(time.Now()), Slug: "zzzz", State: registry.StateStopped, Worktree: root,
		Ports: map[string]int{"web": 41010}}
	_ = e.deps.Store.Put(ctx, env)
	_ = e.deps.Store.Put(ctx, stopped)
	got := map[string]string{}
	for _, r := range e.Routes(ctx) {
		got[r.Host] = r.Upstream
	}
	want := map[string]string{
		"web.abcd.localhost":   "127.0.0.1:41000",
		"admin.abcd.localhost": "127.0.0.1:41001",
		"abcd.localhost":       "127.0.0.1:41000",
	}
	if len(got) != len(want) {
		t.Errorf("routes = %v, want %v", got, want)
	}
	for h, u := range want {
		if got[h] != u {
			t.Errorf("route %s = %q, want %q", h, got[h], u)
		}
	}
}

// TestAdoptedServiceRestartsThenDegrades is PRD 007's criterion for adopted services: one that is not the
// daemon's child and exits is restarted up to maxRestarts times, then the env is degraded.
func TestAdoptedServiceRestartsThenDegrades(t *testing.T) {
	first, next := daemonPair(t)
	root := t.TempDir()
	spec := testSpec(root)
	spec.Name = "flaky"
	addService(spec, "flaky", "exit", map[string]string{"HELPER_CODE": "1", "HELPER_DELAY": "1h"})
	steady := addService(spec, "steady", "sleep", nil)
	steady.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	// After adoption the service fails fast every time it is started.
	failing := testSpec(root)
	failing.Name = "flaky"
	addService(failing, "flaky", "exit", map[string]string{"HELPER_CODE": "1", "HELPER_DELAY": "200ms"})
	s2 := addService(failing, "steady", "sleep", nil)
	s2.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	next.deps.LoadSpec = func(_ context.Context, env *registry.Env) (*config.Spec, error) { return specFor(failing, env), nil }

	ctx := context.Background()
	s, err := first.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	first.Keep(s)
	before := s.Env()
	first.DetachAll()
	if err := next.AdoptOrphans(ctx, caller(root), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = next.Release(ctx, before.ID, true)
		_ = next.Down(ctx, DownOptions{Caller: caller(root), ID: before.ID, Spec: failing})
	})
	if r, _ := next.deps.Store.Get(ctx, before.ID); r.Services["flaky"].PID != before.Services["flaky"].PID {
		t.Fatalf("healthy flaky was restarted on adoption")
	}
	// The adopted process (not a child of next) exits with a failure.
	_ = syscall.Kill(-before.Services["flaky"].PGID, syscall.SIGKILL)
	waitFor(t, "degraded", func() bool {
		r, _ := next.deps.Store.Get(ctx, before.ID)
		return r.State == registry.StateDegraded
	})
	r, _ := next.deps.Store.Get(ctx, before.ID)
	if got := r.Services["flaky"].Restarts; got != maxRestarts {
		t.Errorf("restarts = %d, want %d", got, maxRestarts)
	}
	if alive, _ := osproc.Alive(ctx, osproc.Identity{PID: r.Services["steady"].PID, StartTime: r.Services["steady"].StartTime}); !alive {
		t.Errorf("steady stopped when flaky degraded")
	}
}

// TestAdoptLegacyRecord is PRD 014 NFR-3: an env recorded by the previous binary (the registry's on-disk "data" and
// "data_root" keys are unchanged) is read, adopted and torn down by this one.
func TestAdoptLegacyRecord(t *testing.T) {
	stateDir := t.TempDir()
	e := newTestEngine(t, stateDir)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "spwn.toml"), []byte("version = 1\nname = \"legacy\"\n[services.db]\nrun = \"sleep 1000\"\nvolumes = [\"pgdata\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := registry.NewID(time.Now())
	dataRoot := filepath.Join(e.deps.DataRoot, "envs", id)
	if err := os.MkdirAll(filepath.Join(dataRoot, "pgdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{
  "id": %q, "slug": "lgcy", "project": "legacy", "worktree": %q, "state": "running",
  "port_base": 46100, "port_count": 10, "ports": {},
  "data_root": %q,
  "data": {"pgdata": {"path": %q, "backend": "copy"}},
  "bases": {"pgdata": "empty"},
  "services": {},
  "state_dir": %q,
  "owner": {"pid": %d, "start_time": "2026-01-01T00:00:00Z"},
  "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"
}`, id, root, dataRoot, filepath.Join(dataRoot, "pgdata"), filepath.Join(root, ".spwn"), deadOwner.PID)
	if err := os.MkdirAll(filepath.Join(stateDir, "envs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "envs", id+".json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	env, err := e.deps.Store.Get(ctx, id)
	if err != nil || env.Data["pgdata"].Path != filepath.Join(dataRoot, "pgdata") || env.Data["pgdata"].Backend != "copy" {
		t.Fatalf("legacy record read as %+v (%v)", env, err)
	}
	if err := e.deps.Store.Index(ctx, root, id); err != nil {
		t.Fatal(err)
	}
	if err := e.Adopt(ctx, id, caller(root), nil); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	st, err := e.Status(ctx, id, "", nil)
	if err != nil || len(st.Volumes) != 1 || st.Volumes[0].Name != "pgdata" {
		t.Fatalf("status = %+v (%v)", st, err)
	}
	if err := e.Down(ctx, DownOptions{Caller: caller(root), ID: id}); err != nil {
		t.Fatalf("down: %v", err)
	}
	if exists(dataRoot) {
		t.Errorf("data root left behind")
	}
	assertGone(t, e, *env)
}
