package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/client"
	"github.com/spwn-gg/envs/internal/doctor"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/drivers/drivertest"
	"github.com/spwn-gg/envs/internal/engine"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/proxy"
	"github.com/spwn-gg/envs/internal/registry"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

type harness struct {
	opts   Options
	cancel context.CancelFunc
	done   chan error
	c      *client.Client
}

func startDaemon(t *testing.T, idle time.Duration) *harness {
	t.Helper()
	return startDaemonOn(t, idle, freePort(t))
}

func startDaemonOn(t *testing.T, idle time.Duration, proxyPort int) *harness {
	t.Helper()
	base := t.TempDir()
	dirs := paths.Dirs{State: filepath.Join(base, "state"), DataRoot: filepath.Join(base, "state", "data"),
		Socket: filepath.Join(os.TempDir(), "spwn-dt-"+filepath.Base(base), "d.sock")}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(dirs.Socket)) })
	opts := Options{Dirs: dirs, IdleTimeout: idle, Version: "test",
		User:    paths.UserConfig{PortLow: 45000, PortHigh: 45999, ProxyListen: proxyPort},
		Runtime: drivertest.New()}
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{opts: opts, cancel: cancel, done: make(chan error, 1), c: client.New(dirs.Socket)}
	go func() { h.done <- Serve(ctx, opts) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := h.c.Status(context.Background()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not come up")
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() { cancel(); <-h.done })
	return h
}

func writeSpec(t *testing.T, root string) string {
	t.Helper()
	p := filepath.Join(root, "spwn.toml")
	err := os.WriteFile(p, []byte(`version = 1
name = "dtest"

[ports.web]

[services.worker]
run = "echo up; exec sleep 1000"
ready = { log = "up" }
`), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func request(t *testing.T, verb, cwd string, args any) api.Request {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return api.Request{Verb: verb, Cwd: cwd, Environ: append(os.Environ(), "FROM_CLIENT=yes"), Args: b}
}

func TestStatusAndSocketPermissions(t *testing.T) {
	h := startDaemon(t, time.Hour)
	st, err := h.c.Status(context.Background())
	if err != nil || st.PID != os.Getpid() || st.Version != "test" || !st.ProxyServing {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if fi, _ := os.Stat(filepath.Dir(h.opts.Dirs.Socket)); fi.Mode().Perm() != 0o700 {
		t.Errorf("socket dir mode = %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(h.opts.Dirs.Socket); fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %v", fi.Mode().Perm())
	}
	// A second daemon on the same state dir refuses to start.
	if err := Serve(context.Background(), h.opts); !errors.Is(err, ErrRunning) {
		t.Errorf("second daemon: %v", err)
	}
}

func TestUpThroughDaemonThenDown(t *testing.T) {
	h := startDaemon(t, time.Hour)
	root := t.TempDir()
	spec := writeSpec(t, root)
	ctx := context.Background()
	var logs []string
	final, err := h.c.Run(ctx, request(t, api.VerbUp, root, api.UpArgs{Spec: spec}), func(ev api.JobEvent) {
		if ev.Kind == api.JobLog {
			logs = append(logs, ev.Message)
		}
	})
	if err != nil || final.Kind != api.JobDone {
		t.Fatalf("up: %+v %v\n%s", final, err, strings.Join(logs, "\n"))
	}
	var st struct {
		ID       string `json:"id"`
		State    string `json:"state"`
		OwnerPID int    `json:"owner_pid"`
	}
	if err := json.Unmarshal(final.Result, &st); err != nil || st.State != "running" || st.OwnerPID != os.Getpid() {
		t.Fatalf("result = %s", final.Result)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "start    worker ready") {
		t.Errorf("progress not streamed:\n%s", strings.Join(logs, "\n"))
	}
	// The proxy knows the env's routes as soon as up returns, not on the next refresh tick.
	routes, err := h.c.Routes(ctx)
	if err != nil || len(routes) == 0 {
		t.Errorf("routes right after up = %v, %v", routes, err)
	}
	ds, _ := h.c.Status(ctx)
	if len(ds.Envs) != 1 {
		t.Errorf("daemon supervises %v", ds.Envs)
	}
	rec, err := registry.Open(h.opts.Dirs.State).Get(ctx, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	pgid := rec.Services["worker"].PGID

	final, err = h.c.Run(ctx, request(t, api.VerbDown, root, api.DownArgs{Target: api.Target{Worktree: root}, Spec: spec}), nil)
	if err != nil || final.Kind != api.JobDone {
		t.Fatalf("down: %+v %v", final, err)
	}
	time.Sleep(200 * time.Millisecond)
	if osproc.GroupAlive(pgid) {
		t.Errorf("worker survived down (the supervisor restarted it?)")
	}
	if ds, _ := h.c.Status(ctx); len(ds.Envs) != 0 {
		t.Errorf("still supervising %v", ds.Envs)
	}
}

func TestShutdownLeavesServicesAndIdleExit(t *testing.T) {
	h := startDaemon(t, 300*time.Millisecond)
	root := t.TempDir()
	spec := writeSpec(t, root)
	ctx := context.Background()
	final, err := h.c.Run(ctx, request(t, api.VerbUp, root, api.UpArgs{Spec: spec}), nil)
	if err != nil || final.Kind != api.JobDone {
		t.Fatalf("up: %+v %v", final, err)
	}
	var st struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(final.Result, &st)
	rec, _ := registry.Open(h.opts.Dirs.State).Get(ctx, st.ID)
	pgid := rec.Services["worker"].PGID
	// With an env supervised the daemon does not go idle.
	time.Sleep(600 * time.Millisecond)
	if _, err := h.c.Status(ctx); err != nil {
		t.Fatalf("daemon exited while supervising: %v", err)
	}
	if err := h.c.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-h.done:
		if err != nil {
			t.Fatal(err)
		}
		h.done <- nil // for the cleanup
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop")
	}
	if !osproc.GroupAlive(pgid) {
		t.Fatalf("service died with the daemon")
	}
	_ = osproc.StopGroup(ctx, pgid, 15, time.Second)

	// A daemon with nothing to supervise exits after its idle timeout.
	h2 := startDaemon(t, 200*time.Millisecond)
	select {
	case <-h2.done:
		h2.done <- nil
	case <-time.After(5 * time.Second):
		t.Fatal("idle daemon did not exit")
	}
}

func TestCancelAndAttach(t *testing.T) {
	h := startDaemon(t, time.Hour)
	root := t.TempDir()
	p := filepath.Join(root, "spwn.toml")
	_ = os.WriteFile(p, []byte(`version = 1
name = "slow"

[[hooks.create]]
run = "sleep 30"
`), 0o644)
	ctx := context.Background()
	id, err := h.c.Start(ctx, request(t, api.VerbUp, root, api.UpArgs{Spec: p}))
	if err != nil || id == "" {
		t.Fatalf("start: %q %v", id, err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := h.c.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	final, err := h.c.Attach(ctx, id, nil)
	if err != nil || final.Kind != api.JobFailed || final.Error == nil || final.Error.Code != "cancelled" {
		t.Fatalf("attach after cancel: %+v %v", final, err)
	}
	all, _ := registry.Open(h.opts.Dirs.State).List(ctx)
	if len(all) != 1 || all[0].State != registry.StateStopped {
		t.Errorf("cancelled up left %+v", all)
	}
}

// TestProxyPortTaken is PRD 008's criterion: with the proxy port held by another process, up still succeeds and
// the daemon reports the proxy as unavailable.
func TestProxyPortTaken(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	h := startDaemonOn(t, time.Hour, l.Addr().(*net.TCPAddr).Port)
	ctx := context.Background()
	var st api.DaemonStatus
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, _ = h.c.Status(ctx)
		if strings.HasPrefix(st.Proxy, "unavailable") || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st.ProxyServing || !strings.Contains(st.Proxy, "in use") {
		t.Fatalf("proxy status = %q serving=%v", st.Proxy, st.ProxyServing)
	}
	root := t.TempDir()
	spec := writeSpec(t, root)
	final, err := h.c.Run(ctx, request(t, api.VerbUp, root, api.UpArgs{Spec: spec}), nil)
	if err != nil || final.Kind != api.JobDone {
		t.Fatalf("up with the proxy port taken: %+v %v", final, err)
	}
	if final, err := h.c.Run(ctx, request(t, api.VerbDown, root, api.DownArgs{Target: api.Target{Worktree: root}, Spec: spec}), nil); err != nil || final.Kind != api.JobDone {
		t.Fatalf("down: %+v %v", final, err)
	}
}

// TestFailureAtEachStepThroughDaemon is PRD 007's failure-injection criterion: up through the daemon fails at each
// step, down through the daemon removes everything, and doctor.Check (PRD 009's oracle) finds nothing left.
func TestFailureAtEachStepThroughDaemon(t *testing.T) {
	h := startDaemon(t, time.Hour)
	ctx := context.Background()
	for _, failAt := range []string{"create", "infra", "provision", "app", "ready"} {
		t.Run(failAt, func(t *testing.T) {
			root := t.TempDir()
			hook := func(point string) string {
				if point == failAt {
					return "exit 1"
				}
				return "true"
			}
			readyLog := func(stage string) string {
				if stage == failAt {
					return `{ log = "never printed", timeout = "300ms" }`
				}
				return `{ log = "up" }`
			}
			spec := filepath.Join(root, "spwn.toml")
			body := fmt.Sprintf(`version = 1
name = "fail"

[ports.web]

[[hooks.create]]
run = %q

[[hooks.provision]]
run = %q

[[hooks.ready]]
run = %q

[services.db]
stage = "infra"
run = "echo up; exec sleep 1000"
data = "store"
ready = %s

[services.web]
run = "echo up; exec sleep 1000"
ready = %s

[data.store]
kind = "dir"
service = "db"
`, hook("create"), hook("provision"), hook("ready"), readyLog("infra"), readyLog("app"))
			if err := os.WriteFile(spec, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			final, err := h.c.Run(ctx, request(t, api.VerbUp, root, api.UpArgs{Spec: spec}), nil)
			if err != nil || final.Kind != api.JobFailed {
				t.Fatalf("up: %+v %v, want a failed job", final, err)
			}
			final, err = h.c.Run(ctx, request(t, api.VerbDown, root, api.DownArgs{Target: api.Target{Worktree: root}, Spec: spec}), nil)
			if err != nil || final.Kind != api.JobDone {
				t.Fatalf("down: %+v %v", final, err)
			}
			if ds, _ := h.c.Status(ctx); len(ds.Envs) != 0 {
				t.Errorf("still supervising %v", ds.Envs)
			}
			rep, err := doctor.Check(ctx, doctor.Options{Dirs: h.opts.Dirs, Store: registry.Open(h.opts.Dirs.State),
				Containers: container.New(h.opts.Runtime), DaemonAlive: func(context.Context) bool { return true }})
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range rep.Findings {
				if f.Severity != doctor.SeverityInfo {
					t.Errorf("left behind: %s %s: %s", f.Kind, f.Slug, f.Message)
				}
			}
		})
	}
}

// TestRoutesRebuildOnlyOnChange checks the route table is rebuilt when the registry changes (including a record
// written without the daemon, as --foreground does) and not on idle ticks.
func TestRoutesRebuildOnlyOnChange(t *testing.T) {
	state := t.TempDir()
	store := registry.Open(state)
	eng := engine.New(engine.Deps{Store: store, DataRoot: filepath.Join(state, "data"), Runtime: drivertest.New(),
		ProxyListen: 8642})
	d := &daemon{opts: Options{Dirs: paths.Dirs{State: state}, Log: io.Discard}, eng: eng, store: store,
		prx: proxy.New(proxy.Options{Addr: "127.0.0.1:0"})}
	ctx := context.Background()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "spwn.toml"), []byte("version = 1\nname = \"r\"\n[ports.web]\n[services.web]\nrun = \"true\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.refreshRoutes(ctx, false)
	if n := len(d.prx.Routes()); n != 0 {
		t.Fatalf("%d routes with an empty registry", n)
	}
	env := &registry.Env{ID: registry.NewID(time.Now()), Slug: "rt01", State: registry.StateRunning, Worktree: root,
		Ports: map[string]int{"web": 41000}}
	if err := store.Put(ctx, env); err != nil {
		t.Fatal(err)
	}
	d.refreshRoutes(ctx, false)
	if n := len(d.prx.Routes()); n == 0 {
		t.Fatal("a record written outside the daemon got no route")
	}
	// Once the directory's timestamp is old enough to trust, idle ticks rebuild nothing.
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(filepath.Join(state, "envs"), old, old); err != nil {
		t.Fatal(err)
	}
	d.refreshRoutes(ctx, false)
	before := d.rebuilds
	for range 5 {
		d.refreshRoutes(ctx, false)
	}
	if d.rebuilds != before {
		t.Errorf("idle ticks rebuilt the routes %d times", d.rebuilds-before)
	}
	d.refreshRoutes(ctx, true)
	if d.rebuilds != before+1 {
		t.Errorf("a forced refresh (after a job) did not rebuild")
	}
	if err := store.Delete(ctx, env.ID); err != nil {
		t.Fatal(err)
	}
	d.refreshRoutes(ctx, false)
	if n := len(d.prx.Routes()); n != 0 {
		t.Errorf("%d routes after the record was removed", n)
	}
}
