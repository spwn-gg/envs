package doctor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	iofs "io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/drivers/drivertest"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/registry"
)

var update = flag.Bool("update", false, "rewrite golden files")

// TestMain doubles as a fake service: with SPWN_DOCTOR_HELPER set, the test binary sleeps ("sleep") or exits at
// once ("exit") instead of running the tests.
func TestMain(m *testing.M) {
	switch os.Getenv("SPWN_DOCTOR_HELPER") {
	case "sleep":
		time.Sleep(time.Hour)
		os.Exit(0)
	case "exit":
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeEngine records adopt and bring-down calls and does the registry part of each.
type fakeEngine struct {
	store *registry.FileStore
	self  registry.Process

	mu    sync.Mutex
	calls []string
}

func (e *fakeEngine) Adopt(ctx context.Context, id string) error {
	e.record("adopt " + id)
	env, err := e.store.Get(ctx, id)
	if err != nil {
		return err
	}
	self := e.self
	env.Owner = &self
	return e.store.Put(ctx, env)
}

func (e *fakeEngine) BringDown(ctx context.Context, id string) error {
	e.record("down " + id)
	env, err := e.store.Get(ctx, id)
	if err != nil {
		return err
	}
	for _, s := range env.Services {
		if s.PGID > 1 {
			_ = osproc.StopGroup(ctx, s.PGID, syscall.SIGKILL, time.Second)
		}
	}
	if env.DataRoot != "" {
		if err := os.RemoveAll(env.DataRoot); err != nil {
			return err
		}
	}
	return e.store.Delete(ctx, id)
}

func (e *fakeEngine) Park(ctx context.Context, id string) error {
	e.record("park " + id)
	env, err := e.store.Get(ctx, id)
	if err != nil {
		return err
	}
	for _, s := range env.Services {
		if s.PGID > 1 {
			_ = osproc.StopGroup(ctx, s.PGID, syscall.SIGKILL, time.Second)
		}
	}
	return nil
}

func (e *fakeEngine) record(c string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, c)
}

func (e *fakeEngine) Calls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.calls...)
}

type harness struct {
	t      *testing.T
	ctx    context.Context
	base   string
	dirs   paths.Dirs
	store  *registry.FileStore
	fake   *drivertest.Fake
	driver *container.Driver
	engine *fakeEngine
	now    time.Time
	self   registry.Process
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	base := t.TempDir()
	dirs := paths.Dirs{
		State:    filepath.Join(base, "state"),
		DataRoot: filepath.Join(base, "state", "data"),
		Runtime:  filepath.Join(base, "run"),
		Socket:   filepath.Join(base, "run", "daemon.sock"),
	}
	for _, d := range []string{dirs.State, dirs.DataRoot, dirs.Runtime} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h := &harness{t: t, ctx: context.Background(), base: base, dirs: dirs, store: registry.Open(dirs.State),
		fake: drivertest.New(), now: time.Now(), self: selfProcess(t)}
	h.driver = container.New(h.fake)
	h.engine = &fakeEngine{store: h.store, self: h.self}
	return h
}

func (h *harness) opts() Options {
	return Options{Dirs: h.dirs, Store: h.store, Containers: h.driver, Engine: h.engine,
		Now: func() time.Time { return h.now }}
}

func selfProcess(t *testing.T) registry.Process {
	t.Helper()
	st, err := osproc.StartTimeOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	return registry.Process{PID: os.Getpid(), StartTime: st}
}

// deadProcess returns the identity of a process that has exited and been reaped.
func deadProcess(t *testing.T) registry.Process {
	t.Helper()
	p, err := osproc.Start(osproc.Command{Path: os.Args[0], Env: []string{"SPWN_DOCTOR_HELPER=exit"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Wait(); err != nil {
		t.Fatal(err)
	}
	return registry.Process{PID: p.ID.PID, StartTime: p.ID.StartTime}
}

// sleeper starts a long-lived helper process in its own group, killed when the test ends.
func sleeper(t *testing.T) *osproc.Proc {
	t.Helper()
	p, err := osproc.Start(osproc.Command{Path: os.Args[0], Env: []string{"SPWN_DOCTOR_HELPER=sleep"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = osproc.SignalGroup(p.ID.PGID, syscall.SIGKILL)
		_ = osproc.SignalGroup(p.ID.PGID, syscall.SIGCONT)
		_, _ = p.Wait()
	})
	return p
}

func freeze(t *testing.T, p *osproc.Proc) {
	t.Helper()
	if err := osproc.Freeze(context.Background(), p.ID.PGID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "process to stop", func() bool { return osproc.Stopped(p.ID.PID) })
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func svc(p *osproc.Proc) registry.ServiceRecord {
	return registry.ServiceRecord{PID: p.ID.PID, PGID: p.ID.PGID, StartTime: p.ID.StartTime, State: "running"}
}

func (h *harness) put(e *registry.Env) *registry.Env {
	h.t.Helper()
	if e.ID == "" {
		e.ID = registry.NewID(time.Now())
	}
	if e.Slug == "" {
		e.Slug = registry.NewSlug(nil)
	}
	if e.Project == "" {
		e.Project = "orders"
	}
	if e.State == "" {
		e.State = registry.StateStopped
	}
	e.CreatedAt, e.UpdatedAt = time.Now(), time.Now()
	if err := h.store.Put(h.ctx, e); err != nil {
		h.t.Fatal(err)
	}
	return e
}

func (h *harness) get(id string) *registry.Env {
	h.t.Helper()
	e, err := h.store.Get(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return e
}

func (h *harness) docker(args ...string) string {
	h.t.Helper()
	out, err := h.fake.Run(h.ctx, drivers.Call{Args: args})
	if err != nil {
		h.t.Fatalf("fake docker %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// runContainer starts a container in the fake runtime labelled for envID ("" for no spwn label) and returns its id.
func (h *harness) runContainer(name, envID string) string {
	args := []string{"run", "--detach", "--name", name}
	if envID != "" {
		args = append(args, "--label", container.LabelEnv+"="+envID, "--label", container.LabelService+"=api")
	} else {
		args = append(args, "--label", "other.tool=1")
	}
	return h.docker(append(args, "postgres:16")...)
}

func (h *harness) mkfile(p, content string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// problems drops informational findings.
func problems(r Report) []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.Severity != SeverityInfo {
			out = append(out, f)
		}
	}
	return out
}

func kinds(fs []Finding) []Kind {
	out := make([]Kind, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.Kind)
	}
	return out
}

func repeat(k Kind, n int) []Kind {
	out := make([]Kind, n)
	for i := range out {
		out[i] = k
	}
	return out
}

func TestChecks(t *testing.T) {
	type tc struct {
		name string
		kind Kind
		n    int // findings of kind expected (default 1)
		// destructive is whether the findings' fixes are destructive.
		destructive bool
		// unfixable findings stay after Fix.
		unfixable bool
		setup     func(h *harness) (verify func())
	}
	cases := []tc{
		{name: "orphan env", kind: KindOrphanEnv, setup: func(h *harness) func() {
			p := sleeper(h.t)
			dead := deadProcess(h.t)
			e := h.put(&registry.Env{State: registry.StateRunning, Owner: &dead,
				Services: map[string]registry.ServiceRecord{"api": svc(p)}})
			return func() {
				if got := h.engine.Calls(); !reflect.DeepEqual(got, []string{"adopt " + e.ID}) {
					h.t.Errorf("engine calls %v", got)
				}
				if alive, _ := osproc.Alive(h.ctx, p.ID); !alive {
					h.t.Error("adoption restarted or killed the healthy service")
				}
			}
		}},
		{name: "parked env with a live service", kind: KindParkedLive, setup: func(h *harness) func() {
			p := sleeper(h.t)
			e := h.put(&registry.Env{State: registry.StateStopped, StoppedReason: registry.StoppedLock,
				Services: map[string]registry.ServiceRecord{"api": svc(p)}})
			return func() {
				if got := h.engine.Calls(); !reflect.DeepEqual(got, []string{"park " + e.ID}) {
					h.t.Errorf("engine calls %v", got)
				}
				if alive, _ := osproc.Alive(h.ctx, p.ID); alive {
					h.t.Error("the parked env's service still runs")
				}
			}
		}},
		{name: "dead running env", kind: KindDeadEnv, setup: func(h *harness) func() {
			dead := deadProcess(h.t)
			gone := deadProcess(h.t)
			e := h.put(&registry.Env{State: registry.StateRunning, Owner: &dead,
				Services: map[string]registry.ServiceRecord{"api": {PID: gone.PID, PGID: gone.PID, StartTime: gone.StartTime}}})
			return func() {
				got := h.get(e.ID)
				if got.State != registry.StateStopped || got.Owner != nil || got.Failure != "" {
					h.t.Errorf("record after fix: state %s owner %v failure %q", got.State, got.Owner, got.Failure)
				}
			}
		}},
		{name: "dead provisioning env", kind: KindDeadEnv, setup: func(h *harness) func() {
			dead := deadProcess(h.t)
			e := h.put(&registry.Env{State: registry.StateProvisioning, Owner: &dead})
			return func() {
				got := h.get(e.ID)
				if got.State != registry.StateFailed || got.Owner != nil || got.Failure != interruptedFailure {
					h.t.Errorf("record after fix: state %s owner %v failure %q", got.State, got.Owner, got.Failure)
				}
			}
		}},
		{name: "frozen process", kind: KindFrozen, setup: func(h *harness) func() {
			p := sleeper(h.t)
			freeze(h.t, p)
			self := h.self
			h.put(&registry.Env{State: registry.StateRunning, Owner: &self,
				Services: map[string]registry.ServiceRecord{"api": svc(p)}})
			return func() {
				if osproc.Stopped(p.ID.PID) {
					h.t.Error("process still stopped")
				}
			}
		}},
		{name: "paused container", kind: KindFrozen, setup: func(h *harness) func() {
			self := h.self
			e := h.put(&registry.Env{State: registry.StateRunning, Owner: &self})
			id := h.runContainer("spwn-orders-"+e.Slug+"-db", e.ID)
			h.docker("pause", id)
			e.Services = map[string]registry.ServiceRecord{"db": {ContainerID: id, State: "running"}}
			h.put(e)
			return func() {
				if running, paused, err := h.driver.State(h.ctx, nil, id); err != nil || !running || paused {
					h.t.Errorf("container after fix: running %v paused %v err %v", running, paused, err)
				}
			}
		}},
		{name: "dead build", kind: KindDeadBuild, setup: func(h *harness) func() {
			dead := deadProcess(h.t)
			e := &registry.Env{ID: registry.NewID(time.Now()), State: registry.StateStarting, Owner: &dead, Label: "build seed"}
			e.DataRoot = filepath.Join(h.dirs.DataRoot, "builds", e.ID)
			h.mkfile(filepath.Join(e.DataRoot, "pg", "PG_VERSION"), "16\n")
			h.put(e)
			return func() {
				if got := h.engine.Calls(); !reflect.DeepEqual(got, []string{"down " + e.ID}) {
					h.t.Errorf("engine calls %v", got)
				}
			}
		}},
		{name: "unrecorded container", kind: KindContainer, destructive: true, setup: func(h *harness) func() {
			h.runContainer("spwn-orders-p2xd-api", "01GONE")
			return func() {
				if got, _ := h.driver.List(h.ctx, nil); len(got) != 0 {
					h.t.Errorf("containers left: %+v", got)
				}
			}
		}},
		{name: "unrecorded network", kind: KindNetwork, setup: func(h *harness) func() {
			h.docker("network", "create", "--label", container.LabelEnv+"=01GONE", "spwn-orders-p2xd")
			return func() {
				if got, _ := h.driver.Networks(h.ctx, nil); len(got) != 0 {
					h.t.Errorf("networks left: %+v", got)
				}
			}
		}},
		{name: "unrecorded volume", kind: KindVolume, destructive: true, setup: func(h *harness) func() {
			h.fake.AddVolume("orders-p2xd_pgdata", map[string]string{container.LabelEnv: "01GONE"})
			h.fake.AddVolume("theirs", nil)
			return func() {
				if got, _ := h.driver.Volumes(h.ctx, nil); len(got) != 0 {
					h.t.Errorf("labelled volumes left: %+v", got)
				}
				if got := h.fake.Volumes(); len(got) != 1 || got[0] != "theirs" {
					h.t.Errorf("volumes = %v, want only the unlabelled one", got)
				}
			}
		}},
		{name: "unrecorded env data root", kind: KindDataRoot, destructive: true, setup: func(h *harness) func() {
			p := filepath.Join(h.dirs.DataRoot, "envs", "01GONE")
			h.mkfile(filepath.Join(p, "pg", "base", "1"), strings.Repeat("x", 4096))
			// A read-only directory inside must not stop the destroy.
			if err := os.Chmod(filepath.Join(p, "pg", "base"), 0o555); err != nil {
				h.t.Fatal(err)
			}
			return func() {
				if exists(p) {
					h.t.Errorf("%s still exists", p)
				}
			}
		}},
		{name: "unrecorded build data root", kind: KindDataRoot, destructive: true, setup: func(h *harness) func() {
			p := filepath.Join(h.dirs.DataRoot, "builds", "01GONE")
			h.mkfile(filepath.Join(p, "pg", "PG_VERSION"), "16\n")
			return func() {
				if exists(p) {
					h.t.Errorf("%s still exists", p)
				}
			}
		}},
		{name: "fork point", kind: KindForkPoint, destructive: true, setup: func(h *harness) func() {
			live := h.put(&registry.Env{})
			gone := filepath.Join(h.dirs.DataRoot, "snapshots", "orders", "fork@01GONE")
			kept := filepath.Join(h.dirs.DataRoot, "snapshots", "orders", "fork@"+live.ID)
			golden := filepath.Join(h.dirs.DataRoot, "snapshots", "orders", "seed@abc123")
			for _, p := range []string{gone, kept, golden} {
				h.mkfile(filepath.Join(p, "snapshot.json"), "{}\n")
			}
			return func() {
				if exists(gone) || !exists(kept) || !exists(golden) {
					h.t.Errorf("after fix: gone %v kept %v golden %v", exists(gone), exists(kept), exists(golden))
				}
			}
		}},
		{name: "staging of a dead process", kind: KindStaging, destructive: true, setup: func(h *harness) func() {
			dead := deadProcess(h.t)
			p := filepath.Join(h.dirs.DataRoot, "snapshots", "orders", ".tmp-0a1b2c")
			h.mkfile(filepath.Join(p, "pg", "1"), "x")
			h.mkfile(p+".owner", fmt.Sprintf("%d %d\n", dead.PID, dead.StartTime.UnixNano()))
			return func() {
				if exists(p) || exists(p+".owner") {
					h.t.Errorf("staging left: dir %v owner %v", exists(p), exists(p+".owner"))
				}
			}
		}},
		{name: "old staging without owner", kind: KindStaging, destructive: true, setup: func(h *harness) func() {
			p := filepath.Join(h.dirs.DataRoot, "snapshots", "orders", ".tmp-ffeedd")
			h.mkfile(filepath.Join(p, "pg", "1"), "x")
			old := h.now.Add(-2 * time.Hour)
			if err := os.Chtimes(p, old, old); err != nil {
				h.t.Fatal(err)
			}
			return func() {
				if exists(p) {
					h.t.Errorf("%s still exists", p)
				}
			}
		}},
		{name: "index entry", kind: KindIndex, setup: func(h *harness) func() {
			if err := h.store.Index(h.ctx, filepath.Join(h.base, "wt"), "01GONE"); err != nil {
				h.t.Fatal(err)
			}
			return func() {
				if got, _ := h.store.IndexEntries(h.ctx); len(got) != 0 {
					h.t.Errorf("index entries left: %+v", got)
				}
			}
		}},
		{name: "links", kind: KindLink, n: 2, setup: func(h *harness) func() {
			parent := h.put(&registry.Env{Parent: "01GONEPARENT"})
			child := h.put(&registry.Env{Parent: parent.ID})
			parent.Children = []string{"01GONECHILD", child.ID}
			h.put(parent)
			return func() {
				got := h.get(parent.ID)
				if got.Parent != "" || !reflect.DeepEqual(got.Children, []string{child.ID}) {
					h.t.Errorf("parent after fix: parent %q children %v", got.Parent, got.Children)
				}
				if h.get(child.ID).Parent != parent.ID {
					h.t.Error("a valid parent link was cleared")
				}
			}
		}},
		{name: "daemon socket", kind: KindDaemonFile, setup: func(h *harness) func() {
			h.mkfile(h.dirs.Socket, "")
			return func() {
				if exists(h.dirs.Socket) {
					h.t.Error("socket still exists")
				}
			}
		}},
		{name: "port overlap", kind: KindPortOverlap, unfixable: true, setup: func(h *harness) func() {
			h.put(&registry.Env{PortBase: 41000, PortCount: 10})
			h.put(&registry.Env{PortBase: 41005, PortCount: 10})
			h.put(&registry.Env{PortBase: 41015, PortCount: 10}) // adjacent, not overlapping
			return func() {}
		}},
		{name: "unreadable record", kind: KindRegistry, setup: func(h *harness) func() {
			p := filepath.Join(h.dirs.State, "envs", "01BROKEN.json")
			h.mkfile(p, "{not json")
			h.mkfile(filepath.Join(h.dirs.DataRoot, "envs", "01BROKEN", "pg", "1"), "x")
			return func() {
				moved, _ := filepath.Glob(p + corruptSuffix + "*")
				if exists(p) || len(moved) != 1 {
					h.t.Errorf("record after fix: original %v moved %v", exists(p), moved)
				}
				if !exists(filepath.Join(h.dirs.DataRoot, "envs", "01BROKEN")) {
					h.t.Error("the broken record's data root was destroyed")
				}
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			verify := c.setup(h)
			n := c.n
			if n == 0 {
				n = 1
			}
			rep, err := Check(h.ctx, h.opts())
			if err != nil {
				t.Fatal(err)
			}
			got := problems(rep)
			if !reflect.DeepEqual(kinds(got), repeat(c.kind, n)) {
				t.Fatalf("Check found %+v, want %d %s", got, n, c.kind)
			}
			for _, f := range got {
				if f.Destructive != c.destructive {
					t.Errorf("finding %+v: destructive %v, want %v", f, f.Destructive, c.destructive)
				}
				if c.unfixable != (f.Fix == "") {
					t.Errorf("finding %+v: fix %q", f, f.Fix)
				}
				if f.Message == "" {
					t.Errorf("finding %+v has no message", f)
				}
				if f.Destructive && f.Kind != KindContainer && f.Kind != KindVolume && f.Size <= 0 {
					t.Errorf("destructive finding %+v has no size", f)
				}
			}
			fixed, after, err := Fix(h.ctx, h.opts(), FixOptions{Destructive: true})
			if err != nil {
				t.Fatal(err)
			}
			if c.unfixable {
				if len(fixed) != 0 || !reflect.DeepEqual(kinds(problems(after)), repeat(c.kind, n)) || after.OK() {
					t.Fatalf("unfixable finding: fixed %+v, after %+v", fixed, after)
				}
				return
			}
			if !reflect.DeepEqual(kinds(fixed), repeat(c.kind, n)) {
				t.Errorf("Fix fixed %+v, want %d %s", fixed, n, c.kind)
			}
			if !after.OK() {
				t.Fatalf("after Fix: %+v", problems(after))
			}
			verify()
			again, err := Check(h.ctx, h.opts())
			if err != nil || !again.OK() {
				t.Fatalf("Check after Fix: %+v, %v", problems(again), err)
			}
		})
	}
}

// TestNoFalsePositives covers states that look like leftovers but are not.
func TestNoFalsePositives(t *testing.T) {
	h := newHarness(t)
	self := h.self
	p := sleeper(t)
	live := h.put(&registry.Env{State: registry.StateRunning, Owner: &self, PortBase: 41000, PortCount: 10,
		Services: map[string]registry.ServiceRecord{"api": svc(p)}})
	live.DataRoot = filepath.Join(h.dirs.DataRoot, "envs", live.ID)
	h.mkfile(filepath.Join(live.DataRoot, "pg", "1"), "x")
	h.put(live)
	if err := h.store.Index(h.ctx, filepath.Join(h.base, "wt"), live.ID); err != nil {
		t.Fatal(err)
	}
	cid := h.runContainer("spwn-orders-"+live.Slug+"-db", live.ID)
	live.Services["db"] = registry.ServiceRecord{ContainerID: cid}
	h.put(live)
	h.docker("network", "create", "--label", container.LabelEnv+"="+live.ID, "spwn-orders-"+live.Slug)
	// A stopped env with no owner and nothing running is fine, and so is a parked one.
	h.put(&registry.Env{State: registry.StateStopped, PortBase: 41010, PortCount: 10})
	dead := deadProcess(t)
	h.put(&registry.Env{State: registry.StateStopped, StoppedReason: registry.StoppedLock, PortBase: 41020, PortCount: 10,
		Services: map[string]registry.ServiceRecord{"api": {PID: dead.PID, PGID: dead.PID, StartTime: dead.StartTime, State: "stopped"}}})
	// A build whose owner is alive.
	h.put(&registry.Env{State: registry.StateStarting, Owner: &self, Label: "build seed"})
	// A staging path of a live process (this one), and a young one without an owner file.
	snaps := filepath.Join(h.dirs.DataRoot, "snapshots", "orders")
	h.mkfile(filepath.Join(snaps, ".tmp-live", "pg", "1"), "x")
	h.mkfile(filepath.Join(snaps, ".tmp-live.owner"), fmt.Sprintf("%d %d\n", self.PID, self.StartTime.UnixNano()))
	h.mkfile(filepath.Join(snaps, ".tmp-young", "pg", "1"), "x")
	// A socket a live daemon answers on.
	h.mkfile(h.dirs.Socket, "")
	opts := h.opts()
	opts.DaemonAlive = func(context.Context) bool { return true }

	rep, err := Check(h.ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := problems(rep); len(got) != 0 {
		t.Fatalf("Check found %+v, want nothing", got)
	}
}

// failingRuntime is a container CLI whose engine does not answer.
type failingRuntime struct{}

func (failingRuntime) Run(ctx context.Context, c drivers.Call) ([]byte, error) {
	return nil, &drivers.RuntimeError{Args: c.Args, ExitCode: 1, Stderr: "Cannot connect to the Docker daemon"}
}

func TestRuntimeUnreachable(t *testing.T) {
	h := newHarness(t)
	h.driver = container.New(failingRuntime{})
	dead := deadProcess(t)
	h.put(&registry.Env{State: registry.StateRunning, Owner: &dead,
		Services: map[string]registry.ServiceRecord{"db": {ContainerID: "cid0001"}}})
	rep, err := Check(h.ctx, h.opts())
	if err != nil {
		t.Fatal(err)
	}
	if got := problems(rep); len(got) != 0 {
		t.Fatalf("an env whose containers cannot be checked was reported: %+v", got)
	}
	n := 0
	for _, f := range rep.Findings {
		if f.Kind == KindHost && f.Message == "container runtime unreachable; container checks skipped" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("want one unreachable host finding, got %+v", rep.Findings)
	}
	fixed, _, err := Fix(h.ctx, h.opts(), FixOptions{Destructive: true})
	if err != nil || len(fixed) != 0 {
		t.Fatalf("Fix with the runtime down: fixed %+v, err %v", fixed, err)
	}
}

func TestHostFindings(t *testing.T) {
	h := newHarness(t)
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freeAddr := free.Addr().String()
	free.Close()
	h.runContainer("spwn-orders-p2xd-api", "01GONE")

	for _, c := range []struct {
		addr, want string
	}{
		{held.Addr().String(), "proxy address " + held.Addr().String() + " is in use"},
		{freeAddr, "proxy address " + freeAddr + " is free"},
	} {
		opts := h.opts()
		opts.ProxyAddr = c.addr
		rep, err := Check(h.ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		var host []string
		for _, f := range rep.Findings {
			if f.Kind == KindHost {
				if f.Severity != SeverityInfo || f.Fix != "" {
					t.Errorf("host finding %+v is not informational", f)
				}
				host = append(host, f.Message)
			}
		}
		for _, want := range []string{"container runtime reachable", c.want, "data root " + h.dirs.DataRoot + " uses the "} {
			if !slices.ContainsFunc(host, func(m string) bool { return strings.HasPrefix(m, want) }) {
				t.Errorf("host findings %q lack %q", host, want)
			}
		}
		if !slices.ContainsFunc(host, func(m string) bool { return strings.Contains(m, "*.localhost") }) {
			t.Errorf("host findings %q lack the resolver check", host)
		}
	}
}

// treeHash hashes every path under root with its mode and content (not times), so any change shows.
func treeHash(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		fmt.Fprintf(h, "%s %v %d\n", rel, info.Mode(), info.Size())
		switch {
		case info.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			h.Write(b)
		case info.Mode()&iofs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			fmt.Fprintln(h, target)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (h *harness) runtimeState() string {
	h.t.Helper()
	cs, err := h.driver.List(h.ctx, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	ns, err := h.driver.Networks(h.ctx, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	all := h.docker("ps", "--all", "--filter", "label=other.tool", "--format", "x")
	return fmt.Sprintf("%+v %+v %s", cs, ns, all)
}

// messy sets up one of nearly every leftover and returns the frozen process.
func (h *harness) messy() *osproc.Proc {
	t := h.t
	dead := deadProcess(t)
	self := h.self
	orphan := sleeper(t)
	frozen := sleeper(t)
	freeze(t, frozen)
	h.put(&registry.Env{State: registry.StateRunning, Owner: &dead,
		Services: map[string]registry.ServiceRecord{"api": svc(orphan)}})
	h.put(&registry.Env{State: registry.StateRunning, Owner: &dead})
	h.put(&registry.Env{State: registry.StateRunning, Owner: &self,
		Services: map[string]registry.ServiceRecord{"api": svc(frozen)}})
	paused := h.put(&registry.Env{State: registry.StateRunning, Owner: &self})
	pid := h.runContainer("spwn-orders-"+paused.Slug+"-db", paused.ID)
	h.docker("pause", pid)
	paused.Services = map[string]registry.ServiceRecord{"db": {ContainerID: pid}}
	h.put(paused)
	h.put(&registry.Env{State: registry.StateCreating, Owner: &dead, Label: "build seed"})
	h.runContainer("spwn-orders-gone-api", "01GONE")
	h.docker("network", "create", "--label", container.LabelEnv+"=01GONE", "spwn-orders-gone")
	h.mkfile(filepath.Join(h.dirs.DataRoot, "envs", "01GONE", "pg", "1"), "x")
	h.mkfile(filepath.Join(h.dirs.DataRoot, "builds", "01GONEBUILD", "pg", "1"), "x")
	h.mkfile(filepath.Join(h.dirs.DataRoot, "snapshots", "orders", "fork@01GONE", "snapshot.json"), "{}")
	h.mkfile(filepath.Join(h.dirs.DataRoot, "snapshots", "orders", ".tmp-0a1b2c", "pg", "1"), "x")
	h.mkfile(filepath.Join(h.dirs.DataRoot, "snapshots", "orders", ".tmp-0a1b2c.owner"),
		fmt.Sprintf("%d %d\n", dead.PID, dead.StartTime.UnixNano()))
	if err := h.store.Index(h.ctx, filepath.Join(h.base, "wt"), "01GONE"); err != nil {
		t.Fatal(err)
	}
	h.put(&registry.Env{Parent: "01GONEPARENT", Children: []string{"01GONECHILD"}})
	h.mkfile(filepath.Join(h.dirs.State, "envs", "01BROKEN.json"), "{")
	h.mkfile(h.dirs.Socket, "")
	return frozen
}

func TestCheckChangesNothing(t *testing.T) {
	h := newHarness(t)
	frozen := h.messy()
	beforeState, beforeData := treeHash(t, h.dirs.State), treeHash(t, h.dirs.DataRoot)
	beforeRuntime := h.runtimeState()
	calls := len(h.fake.Commands())

	rep, err := Check(h.ctx, h.opts())
	if err != nil {
		t.Fatal(err)
	}
	if len(problems(rep)) < 15 {
		t.Fatalf("messy machine produced only %+v", problems(rep))
	}
	if treeHash(t, h.dirs.State) != beforeState || treeHash(t, h.dirs.DataRoot) != beforeData {
		t.Error("Check changed the state directory or data root")
	}
	if h.runtimeState() != beforeRuntime {
		t.Error("Check changed the containers or networks")
	}
	for _, c := range h.fake.Commands()[calls:] {
		if !strings.HasPrefix(c, "ps ") && !strings.HasPrefix(c, "network ls ") && !strings.HasPrefix(c, "volume ls ") {
			t.Errorf("Check ran a container command that is not a listing: %s", c)
		}
	}
	if !osproc.Stopped(frozen.ID.PID) {
		t.Error("Check thawed a frozen process")
	}
	if len(h.engine.Calls()) != 0 {
		t.Errorf("Check called the engine: %v", h.engine.Calls())
	}
	if exists(filepath.Join(h.dirs.State, "lock")) {
		t.Error("Check took the registry lock")
	}
}

func TestFixLeavesDecoys(t *testing.T) {
	h := newHarness(t)
	h.messy()
	decoy := h.runContainer("someone-elses-db", "")
	outside := filepath.Join(h.base, "elsewhere", "envs", "01GONE")
	h.mkfile(filepath.Join(outside, "keep"), "x")
	worktree := filepath.Join(h.dirs.State, "worktrees", "orders-k7mq")
	h.mkfile(filepath.Join(worktree, "main.go"), "package main\n")
	calls := len(h.fake.Commands())

	_, after, err := Fix(h.ctx, h.opts(), FixOptions{Destructive: true})
	if err != nil {
		t.Fatal(err)
	}
	if !after.OK() {
		t.Fatalf("after Fix: %+v", problems(after))
	}
	for _, c := range h.fake.Commands()[calls:] {
		if strings.Contains(c, decoy) || strings.Contains(c, "someone-elses-db") {
			t.Errorf("Fix touched the decoy container: %s", c)
		}
	}
	if running, _, err := h.driver.State(h.ctx, nil, decoy); err != nil || !running {
		t.Errorf("decoy container: running %v, err %v", running, err)
	}
	for _, p := range []string{filepath.Join(outside, "keep"), filepath.Join(worktree, "main.go")} {
		if !exists(p) {
			t.Errorf("Fix removed %s", p)
		}
	}
}

func TestFixWithoutDestructive(t *testing.T) {
	h := newHarness(t)
	h.messy()
	fixed, after, err := Fix(h.ctx, h.opts(), FixOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fixed {
		if f.Destructive {
			t.Errorf("destructive fix applied without Destructive: %+v", f)
		}
	}
	left := problems(after)
	want := []Kind{KindContainer, KindDataRoot, KindDataRoot, KindForkPoint, KindStaging}
	if !reflect.DeepEqual(kinds(left), want) {
		t.Fatalf("after Fix without Destructive: %+v, want kinds %v", left, want)
	}
	for _, f := range left {
		if !f.Destructive {
			t.Errorf("non-destructive finding left: %+v", f)
		}
	}
	// The network of the unrecorded env is removed even though its container is not.
	if ns, _ := h.driver.Networks(h.ctx, nil); len(ns) != 0 {
		t.Errorf("networks left: %+v", ns)
	}
}

func TestFixWithoutEngine(t *testing.T) {
	h := newHarness(t)
	dead := deadProcess(t)
	p := sleeper(t)
	h.put(&registry.Env{State: registry.StateRunning, Owner: &dead,
		Services: map[string]registry.ServiceRecord{"api": svc(p)}})
	h.put(&registry.Env{State: registry.StateCreating, Owner: &dead, Label: "build seed"})
	opts := h.opts()
	opts.Engine = nil
	rep, err := Check(h.ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range problems(rep) {
		if !strings.HasSuffix(f.Fix, "(needs the engine)") {
			t.Errorf("finding %+v does not say it needs the engine", f)
		}
	}
	fixed, after, err := Fix(h.ctx, opts, FixOptions{Destructive: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(fixed) != 0 || !reflect.DeepEqual(kinds(problems(after)), []Kind{KindDeadBuild, KindOrphanEnv}) &&
		!reflect.DeepEqual(kinds(problems(after)), []Kind{KindOrphanEnv, KindDeadBuild}) {
		t.Fatalf("Fix without an engine: fixed %+v, after %+v", fixed, problems(after))
	}
}

func TestFixTwice(t *testing.T) {
	h := newHarness(t)
	frozen := h.messy()
	fixed, after, err := Fix(h.ctx, h.opts(), FixOptions{Destructive: true})
	if err != nil {
		t.Fatal(err)
	}
	if !after.OK() {
		t.Fatalf("after the first Fix: %+v", problems(after))
	}
	if len(fixed) < 15 {
		t.Fatalf("first Fix fixed only %+v", fixed)
	}
	if osproc.Stopped(frozen.ID.PID) {
		t.Error("frozen process not thawed")
	}
	// Dependency order: thaw before anything else, containers before networks.
	cmds := h.fake.Commands()
	idx := func(prefix string) int {
		return slices.IndexFunc(cmds, func(c string) bool { return strings.HasPrefix(c, prefix) })
	}
	if u, r, n := idx("unpause "), idx("rm "), idx("network rm "); u < 0 || r < 0 || n < 0 || u > r || r > n {
		t.Errorf("fix order: unpause %d, rm %d, network rm %d in %v", u, r, n, cmds)
	}
	order := map[Kind]int{}
	for i, f := range fixed {
		if _, ok := order[f.Kind]; !ok {
			order[f.Kind] = i
		}
	}
	seq := []Kind{KindFrozen, KindRegistry, KindLink, KindDeadEnv, KindOrphanEnv, KindDeadBuild, KindContainer,
		KindNetwork, KindDataRoot, KindForkPoint, KindStaging, KindDaemonFile}
	for i := 1; i < len(seq); i++ {
		a, aok := order[seq[i-1]]
		b, bok := order[seq[i]]
		if !aok || !bok || a > b {
			t.Errorf("fix order: %s (%d, %v) should come before %s (%d, %v)", seq[i-1], a, aok, seq[i], b, bok)
		}
	}

	fixed, after, err = Fix(h.ctx, h.opts(), FixOptions{Destructive: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(fixed) != 0 || !after.OK() {
		t.Fatalf("second Fix: fixed %+v, after %+v", fixed, problems(after))
	}
}

func TestReportJSONGolden(t *testing.T) {
	rep := Report{Findings: []Finding{
		{Kind: KindFrozen, Severity: SeverityWarning, Env: "01JC52AAAAAAAAAAAAAAAAAAAA", Slug: "k7mq",
			Path: "spwn-orders-k7mq-postgres", Message: "service postgres (container spwn-orders-k7mq-postgres) is paused",
			Fix: "unpause it"},
		{Kind: KindContainer, Severity: SeverityWarning, Env: "01JC52BBBBBBBBBBBBBBBBBBBB", Path: "spwn-orders-p2xd-api",
			Message: "container spwn-orders-p2xd-api is labelled for env 01JC52BBBBBBBBBBBBBBBBBBBB, which has no record",
			Fix:     "remove the container", Destructive: true},
		{Kind: KindDataRoot, Severity: SeverityWarning, Env: "01JC52CCCCCCCCCCCCCCCCCCCC",
			Path:    "/home/u/.local/state/spwn/data/envs/01JC52CCCCCCCCCCCCCCCCCCCC",
			Message: "data root has no env record (412.0 MiB)", Fix: "destroy it (412.0 MiB)", Destructive: true,
			Size: 412 << 20},
		{Kind: KindPortOverlap, Severity: SeverityError, Env: "01JC52DDDDDDDDDDDDDDDDDDDD", Slug: "m3nb",
			Message: "ports 41000-41009 overlap env q8rt (01JC52EEEEEEEEEEEEEEEEEEEE) ports 41005-41014; bring one of them down"},
		{Kind: KindHost, Severity: SeverityInfo, Message: "data root /home/u/.local/state/spwn/data uses the btrfs backend"},
	}}
	got, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	golden := filepath.Join("testdata", "report.golden.json")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if string(got) != string(want) {
		t.Fatalf("report JSON differs from %s:\n%s", golden, got)
	}
	if rep.OK() {
		t.Error("a report with warnings is OK")
	}
	if !(Report{Findings: rep.Findings[4:]}).OK() {
		t.Error("a report with only host findings is not OK")
	}
	empty, _ := json.Marshal(Report{Findings: []Finding{}})
	if string(empty) != `{"findings":[]}` {
		t.Errorf("empty report JSON %s", empty)
	}
}

func TestCheckRejectsBadOptions(t *testing.T) {
	h := newHarness(t)
	for name, mod := range map[string]func(*Options){
		"no store":          func(o *Options) { o.Store = nil },
		"relative state":    func(o *Options) { o.Dirs.State = "state" },
		"relative dataroot": func(o *Options) { o.Dirs.DataRoot = "" },
	} {
		opts := h.opts()
		mod(&opts)
		if _, err := Check(h.ctx, opts); err == nil {
			t.Errorf("%s: Check succeeded", name)
		}
		if _, _, err := Fix(h.ctx, opts, FixOptions{Destructive: true}); err == nil {
			t.Errorf("%s: Fix succeeded", name)
		}
	}
}

func TestWithin(t *testing.T) {
	for _, c := range []struct {
		p    string
		want bool
	}{
		{"/a/b/c", true}, {"/a/b", false}, {"/a/bc", false}, {"/a", false}, {"/a/b/../c", false}, {"/a/b/c/../d", true},
	} {
		if got := within("/a/b", c.p); got != c.want {
			t.Errorf("within(/a/b, %s) = %v, want %v", c.p, got, c.want)
		}
	}
}
