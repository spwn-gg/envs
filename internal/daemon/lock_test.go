package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/client"
	"github.com/spwn-gg/envs/internal/engine"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/registry"
)

// writeLockSpec writes a spec of project "dlock" with the env lock on.
func writeLockSpec(t *testing.T, root string) string {
	t.Helper()
	p := filepath.Join(root, "spwn.toml")
	err := os.WriteFile(p, []byte(`version = 1
name = "dlock"

[services.worker]
run = "echo up; exec sleep 1000"
ports = ["web"]
healthcheck = { log = "up" }

[limits]
active = 1
lock_idle = "1h"
`), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

type lockedEnv struct {
	root, spec string
	view       engine.StatusView
}

func (h *harness) run(t *testing.T, verb, cwd string, args any) api.JobEvent {
	t.Helper()
	final, err := h.c.Run(context.Background(), request(t, verb, cwd, args), nil)
	if err != nil {
		t.Fatalf("%s: %v", verb, err)
	}
	return final
}

func (h *harness) upLocked(t *testing.T) lockedEnv {
	t.Helper()
	root := t.TempDir()
	spec := writeLockSpec(t, root)
	final := h.run(t, api.VerbUp, root, api.UpArgs{Spec: spec, NoWait: true})
	if final.Kind != api.JobDone {
		t.Fatalf("up: %+v", final.Error)
	}
	var st engine.StatusView
	if err := json.Unmarshal(final.Result, &st); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = h.c.Run(context.Background(), request(t, api.VerbDown, root, api.DownArgs{Target: api.Target{ID: st.ID}, Force: true}), nil)
	})
	return lockedEnv{root: root, spec: spec, view: st}
}

func (h *harness) state(t *testing.T, id string) *registry.Env {
	t.Helper()
	env, err := registry.Open(h.opts.Dirs.State).Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func (h *harness) waitState(t *testing.T, id string, want registry.State) *registry.Env {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		env := h.state(t, id)
		if env.State == want {
			return env
		}
		if time.Now().After(deadline) {
			t.Fatalf("env %s is %s, want %s", env.Slug, env.State, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func lockResult(t *testing.T, ev api.JobEvent) engine.LockResult {
	t.Helper()
	if ev.Kind != api.JobDone {
		t.Fatalf("job failed: %+v", ev.Error)
	}
	var r engine.LockResult
	if err := json.Unmarshal(ev.Result, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLockThroughDaemonMCPSessionAndHandOver(t *testing.T) {
	h := startDaemon(t, time.Hour)
	ctx := context.Background()
	a := h.upLocked(t)
	b := h.upLocked(t)
	if a.view.State != registry.StateRunning || a.view.Lock.State != engine.LockActive {
		t.Fatalf("first up: %s %+v", a.view.State, a.view.Lock)
	}
	if b.view.State != registry.StateStopped || b.view.Lock.State != engine.LockWaiting || b.view.Lock.Position != 1 ||
		b.view.Lock.Holder != a.view.Slug {
		t.Fatalf("second up: %s %+v", b.view.State, b.view.Lock)
	}

	// A's CLI lease goes away; B gets the slot.
	h.run(t, api.VerbUnlock, a.root, api.UnlockArgs{Target: api.Target{ID: a.view.ID}})
	h.waitState(t, b.view.ID, registry.StateRunning)

	// An MCP server for A opens its session and asks for the lock without waiting: it queues.
	sess := api.Session{ID: "mcp-a", PID: os.Getpid()}
	stream, err := h.c.OpenSession(ctx, sess)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if r := lockResult(t, h.run(t, api.VerbLock, a.root, api.LockArgs{Target: api.Target{ID: a.view.ID}, NoWait: true, Session: &sess})); r.State != engine.LockWaiting || r.Position != 1 {
		t.Fatalf("mcp lock --no-wait: %+v", r)
	}
	// B's MCP-style unlock (keep_running off) parks B and resumes A, held by the session only.
	ur := h.run(t, api.VerbUnlock, b.root, api.UnlockArgs{Target: api.Target{ID: b.view.ID}})
	var unl engine.UnlockResult
	if err := json.Unmarshal(ur.Result, &unl); err != nil || unl.State != engine.LockParked || unl.Next == nil || *unl.Next != a.view.Slug {
		t.Fatalf("unlock: %s %v", ur.Result, err)
	}
	h.waitState(t, a.view.ID, registry.StateRunning)

	// B waits on a streamed lock job; it blocks until A's transport closes.
	done := make(chan api.JobEvent, 1)
	go func() {
		final, _ := h.c.Run(ctx, request(t, api.VerbLock, b.root, api.LockArgs{Target: api.Target{ID: b.view.ID}, Timeout: "30s"}), nil)
		done <- final
	}()
	time.Sleep(300 * time.Millisecond)
	select {
	case ev := <-done:
		t.Fatalf("lock returned while A's session held the slot: %+v", ev)
	default:
	}
	if ds, _ := h.c.Status(ctx); ds.Jobs == 0 {
		t.Errorf("the waiter is not a job")
	}
	closed := time.Now()
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	aEnv := h.waitState(t, a.view.ID, registry.StateStopped)
	if took := time.Since(closed); took > LockTickInterval+5*time.Second {
		t.Errorf("release after the transport closed took %s", took)
	}
	r := lockResult(t, <-done)
	if r.State != engine.LockActive || r.Ports["web"] != b.view.Ports["web"] {
		t.Fatalf("waiting lock: %+v", r)
	}
	if !aEnv.Parked() {
		t.Errorf("A after its session closed: %s %q", aEnv.State, aEnv.StoppedReason)
	}
	for name, s := range aEnv.Services {
		if s.PGID > 0 && osproc.GroupAlive(s.PGID) {
			t.Errorf("A's %s still runs", name)
		}
	}
	// env_status on the former holder reports parked.
	st, err := engine.New(engine.Deps{Store: registry.Open(h.opts.Dirs.State)}).Status(ctx, a.view.ID, "", nil)
	if err != nil || st.Lock.State != engine.LockParked || !strings.Contains(st.Lock.Lost, "session ended") {
		t.Errorf("status of A: %+v %v", st.Lock, err)
	}
	if ds, _ := h.c.Status(ctx); len(ds.Envs) != 1 {
		t.Errorf("daemon supervises %v, want B only", ds.Envs)
	}
}

func TestParkedEnvAnswers503(t *testing.T) {
	port := freePort(t)
	h := startDaemonOn(t, time.Hour, port)
	a := h.upLocked(t)
	b := h.upLocked(t)
	ctx := context.Background()
	routes, err := h.c.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var parked string
	for _, r := range routes {
		if r.Env == b.view.Slug && r.Parked {
			parked = r.Host
		}
	}
	if parked == "" {
		t.Fatalf("no parked route for %s in %+v", b.view.Slug, routes)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/", nil)
	req.Host = parked
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "spwn lock --env "+b.view.Slug) {
		t.Errorf("parked env answered %d %q", resp.StatusCode, body)
	}
	// The proxy did not activate it.
	time.Sleep(200 * time.Millisecond)
	if env := h.state(t, b.view.ID); !env.Parked() {
		t.Errorf("a proxy request activated the parked env")
	}
	_ = a
}

func TestDaemonRestartKeepsLockState(t *testing.T) {
	h := startDaemon(t, time.Hour)
	ctx := context.Background()
	a := h.upLocked(t)
	b := h.upLocked(t)
	h.run(t, api.VerbUnlock, b.root, api.UnlockArgs{Target: api.Target{ID: b.view.ID}}) // B leaves the queue: parked
	c := h.upLocked(t)                                                                  // C waits
	store := registry.Open(h.opts.Dirs.State)
	view := engine.New(engine.Deps{Store: store})
	before, err := view.LockStatus(ctx, "dlock", nil)
	if err != nil {
		t.Fatal(err)
	}

	// The daemon stops (its services keep running) and a new one starts on the same state.
	h.cancel()
	h.done <- <-h.done // keep the result for the harness's own cleanup
	h2 := restartDaemon(t, h.opts)
	after, err := view.LockStatus(ctx, "dlock", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Holders) != 1 || after.Holders[0].Env != a.view.ID || !after.Holders[0].ExpiresAt.Equal(*before.Holders[0].ExpiresAt) ||
		len(after.Queue) != 1 || after.Queue[0].Env != c.view.ID || len(after.Parked) != 1 || after.Parked[0].Env != b.view.ID {
		t.Fatalf("lock after restart:\nbefore %+v\nafter  %+v", before, after)
	}
	if ds, _ := h2.c.Status(ctx); len(ds.Envs) != 1 {
		t.Errorf("new daemon supervises %v", ds.Envs)
	}
	// The hand-off still works on the new daemon.
	h2.run(t, api.VerbUnlock, a.root, api.UnlockArgs{Target: api.Target{ID: a.view.ID}})
	h2.waitState(t, c.view.ID, registry.StateRunning)
	h2.run(t, api.VerbDown, a.root, api.DownArgs{Target: api.Target{ID: a.view.ID}, Force: true})
	h2.run(t, api.VerbDown, b.root, api.DownArgs{Target: api.Target{ID: b.view.ID}, Force: true})
	h2.run(t, api.VerbDown, c.root, api.DownArgs{Target: api.Target{ID: c.view.ID}, Force: true})
}

// restartDaemon starts another daemon with opts, as the next `spwn` verb would after a crash.
func restartDaemon(t *testing.T, opts Options) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{opts: opts, cancel: cancel, done: make(chan error, 1), c: client.New(opts.Dirs.Socket)}
	go func() { h.done <- Serve(ctx, opts) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := h.c.Status(context.Background()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not come back")
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() { cancel(); <-h.done })
	return h
}

func TestLockOffUpAndUnlockAreNoOps(t *testing.T) {
	h := startDaemon(t, time.Hour)
	root := t.TempDir()
	spec := writeSpec(t, root)
	final := h.run(t, api.VerbUp, root, api.UpArgs{Spec: spec, NoWait: true})
	var st engine.StatusView
	if err := json.Unmarshal(final.Result, &st); err != nil || st.State != registry.StateRunning || st.Lock.State != engine.LockNone {
		t.Fatalf("up --no-wait with active = 0: %s", final.Result)
	}
	ur := h.run(t, api.VerbUnlock, root, api.UnlockArgs{Target: api.Target{ID: st.ID}})
	var u engine.UnlockResult
	if err := json.Unmarshal(ur.Result, &u); err != nil || u.State != engine.LockNone {
		t.Fatalf("unlock with active = 0: %s", ur.Result)
	}
	if env := h.state(t, st.ID); env.State != registry.StateRunning {
		t.Errorf("unlock with active = 0 stopped the env")
	}
	if _, err := os.Stat(filepath.Join(h.opts.Dirs.State, "locks")); !os.IsNotExist(err) {
		t.Errorf("lock state recorded with active = 0")
	}
	h.run(t, api.VerbDown, root, api.DownArgs{Target: api.Target{ID: st.ID}, Force: true})
}
