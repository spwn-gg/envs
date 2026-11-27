package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/drivers/drivertest"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/ports"
	"github.com/spwn-gg/envs/internal/registry"
)

// fakeClock is a settable clock for lease expiry.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// lockWorld is a daemon-side engine with an env lock on and specs it loads by worktree.
type lockWorld struct {
	t     *testing.T
	e     *Engine
	state string
	clock *fakeClock
	mu    sync.Mutex
	specs map[string]*config.Spec
}

func newLockWorld(t *testing.T) *lockWorld {
	t.Helper()
	w := &lockWorld{t: t, state: t.TempDir(), clock: &fakeClock{t: time.Now()}, specs: map[string]*config.Spec{}}
	w.e = w.engine(registry.Process{PID: os.Getpid()})
	return w
}

// engine returns another engine on the same registry, as a restarted daemon would have.
func (w *lockWorld) engine(self registry.Process) *Engine {
	if self.PID == os.Getpid() {
		if st, err := osproc.StartTimeOf(self.PID); err == nil {
			self.StartTime = st
		}
	}
	return New(Deps{
		Store: registry.Open(w.state), PortRange: ports.Range{Low: 47000, High: 47999}, Self: self,
		DataRoot: filepath.Join(w.state, "data"), Runtime: drivertest.New(), Clock: w.clock, Daemon: true,
		LoadSpec: func(_ context.Context, env *registry.Env) (*config.Spec, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			for root, s := range w.specs {
				if root == env.Worktree {
					return specFor(s, env), nil
				}
			}
			return nil, errors.New("no spec for " + env.Worktree)
		},
	})
}

// worktree makes a worktree whose spec has the lock on.
func (w *lockWorld) worktree(active int) (string, *config.Spec) {
	w.t.Helper()
	root := w.t.TempDir()
	spec := testSpec(root)
	spec.Name = "locky"
	spec.Limits.Active, spec.Limits.LockIdle = active, time.Minute
	spec.Fork = config.Fork{Worktree: "shared"}
	addPort(spec, "web", "web", config.ProtocolHTTP)
	web := addService(spec, "web", "serve", map[string]string{"HELPER_PORTVAR": "WEB_PORT"})
	web.Healthcheck = healthcheck(config.Healthcheck{HTTP: "/"})
	worker := addService(spec, "worker", "sleep", nil)
	worker.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	if err := os.WriteFile(filepath.Join(root, "deps.txt"), []byte("v1"), 0o644); err != nil {
		w.t.Fatal(err)
	}
	h := addHook(spec, config.HookCreate, "deps", "echo create >> create.count")
	h.Inputs = []string{"deps.txt"}
	addHook(spec, config.HookReady, "ready", "echo ready >> ready.count")
	w.mu.Lock()
	w.specs[root] = spec
	w.mu.Unlock()
	return root, spec
}

func (w *lockWorld) up(spec *config.Spec, req *LockRequest) *Session {
	w.t.Helper()
	s, err := w.e.Up(context.Background(), UpOptions{Caller: caller(spec.Root), Spec: spec, Lock: req})
	if err != nil {
		w.t.Fatalf("up %s: %v", spec.Root, err)
	}
	if !s.Parked() {
		w.e.Keep(s)
	}
	envID := s.Env().ID
	w.t.Cleanup(func() {
		ctx := context.Background()
		// The daemon serializes a resume with a down of the same env; here, let the engine's own jobs finish first.
		w.e.waitJobs()
		_ = w.e.Release(ctx, envID, true)
		_ = w.e.Down(ctx, DownOptions{Caller: caller(spec.Root), ID: envID, Spec: spec, Force: true})
	})
	return s
}

func (w *lockWorld) env(id string) *registry.Env {
	w.t.Helper()
	env, err := w.e.deps.Store.Get(context.Background(), id)
	if err != nil {
		w.t.Fatalf("env %s: %v", id, err)
	}
	return env
}

func (w *lockWorld) lock() *registry.Lock {
	w.t.Helper()
	lk, err := w.e.deps.Store.GetLock(context.Background(), "locky")
	if err != nil {
		w.t.Fatal(err)
	}
	return lk
}

func (w *lockWorld) view(id string) *LockView {
	w.t.Helper()
	st, err := w.e.Status(context.Background(), id, "", nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return st.Lock
}

func (w *lockWorld) waitState(id string, want registry.State) {
	w.t.Helper()
	waitFor(w.t, "env "+id+" "+string(want), func() bool {
		env, err := w.e.deps.Store.Get(context.Background(), id)
		return err == nil && env.State == want
	})
}

// assertParked checks NFR-2: a parked env runs nothing, and keeps its id, ports, URL and worktree.
func (w *lockWorld) assertParked(before registry.Env) {
	w.t.Helper()
	env := w.env(before.ID)
	if !env.Parked() {
		w.t.Fatalf("env %s is %s (%q), want parked", env.Slug, env.State, env.StoppedReason)
	}
	if env.PortBase != before.PortBase || env.Worktree != before.Worktree || env.Owner != nil {
		w.t.Errorf("parked env lost its block or worktree or kept an owner: %+v", env)
	}
	for name, rec := range before.Services {
		if rec.PGID > 0 && osproc.GroupAlive(rec.PGID) {
			w.t.Errorf("service %s of parked env %s still runs", name, env.Slug)
		}
	}
	if w.e.session(env.ID) != nil {
		w.t.Errorf("parked env %s is still supervised", env.Slug)
	}
}

func count(t *testing.T, path string) int {
	t.Helper()
	b, _ := os.ReadFile(path)
	return strings.Count(string(b), "\n")
}

func TestLockSecondUpParksBeforeProvisioning(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	s1 := w.up(spec1, &LockRequest{NoWait: true})
	s2 := w.up(spec2, &LockRequest{NoWait: true})
	e1, e2 := s1.Env(), s2.Env()
	if e1.State != registry.StateRunning || s1.Parked() {
		t.Fatalf("first env is %s", e1.State)
	}
	if !s2.Parked() {
		t.Fatal("second up did not park")
	}
	rec := w.env(e2.ID)
	if !rec.Parked() || rec.PortCount == 0 || len(rec.Ports) == 0 {
		t.Fatalf("second env = %+v", rec)
	}
	if id, _ := w.e.deps.Store.ByWorktree(context.Background(), spec2.Root); id != e2.ID {
		t.Errorf("parked env not indexed for its worktree")
	}
	if u := urls(spec2, rec, w.e); u["web"] == "" {
		t.Errorf("parked env has no URL")
	}
	// Created (create hook ran) but nothing provisioned or started.
	if count(t, filepath.Join(spec2.Root, "create.count")) != 1 || count(t, filepath.Join(spec2.Root, "ready.count")) != 0 {
		t.Errorf("hooks of the parked env: create %d ready %d", count(t, filepath.Join(spec2.Root, "create.count")),
			count(t, filepath.Join(spec2.Root, "ready.count")))
	}
	for name, r := range rec.Services {
		if r.PID != 0 {
			t.Errorf("service %s of the parked env started", name)
		}
	}
	lk := w.lock()
	if len(lk.Holders) != 1 || lk.Holders[0].EnvID != e1.ID || lk.Position(e2.ID) != 1 || lk.Active != 1 {
		t.Fatalf("lock = %+v", lk)
	}
	if v := w.view(e1.ID); v.State != LockActive || v.Holder != e1.Slug || v.ExpiresAt == nil {
		t.Errorf("holder view = %+v", v)
	}
	if v := w.view(e2.ID); v.State != LockWaiting || v.Position != 1 || v.Holder != e1.Slug {
		t.Errorf("waiter view = %+v", v)
	}
	// Repeating up --no-wait is idempotent: the queue never holds an env twice (NFR-4).
	w.up(spec2, &LockRequest{NoWait: true})
	if lk := w.lock(); len(lk.Queue) != 1 || len(lk.Holders) != 1 {
		t.Errorf("after a second up --no-wait: %+v", lk)
	}
}

func TestLockOffChangesNothing(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(0)
	_, spec2 := w.worktree(0)
	s1 := w.up(spec1, &LockRequest{NoWait: true})
	s2 := w.up(spec2, &LockRequest{NoWait: true})
	if s1.Parked() || s2.Parked() || s2.Env().State != registry.StateRunning {
		t.Fatal("active = 0 parked an env")
	}
	res, err := w.e.Lock(context.Background(), LockOptions{Caller: caller(spec1.Root), Target: Target{ID: s1.Env().ID}, Wait: true})
	if err != nil || res.State != LockNone {
		t.Fatalf("lock with active = 0: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(w.state, "locks")); !os.IsNotExist(err) {
		t.Errorf("active = 0 recorded lock state")
	}
	if v := w.view(s1.Env().ID); v.State != LockNone {
		t.Errorf("view = %+v", v)
	}
}

func TestLockWaitHandOverAndResume(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	ctx := context.Background()
	s1 := w.up(spec1, &LockRequest{NoWait: true})
	s2 := w.up(spec2, &LockRequest{NoWait: true})
	e1, e2 := s1.Env(), s2.Env()

	// A waiter's unlock leaves the queue; then keep-running with nobody waiting is a no-op (FR-5).
	if res, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}}); err != nil || res.State != LockParked {
		t.Fatalf("unlock of a waiter: %+v %v", res, err)
	}
	if w.lock().Position(e2.ID) != 0 {
		t.Fatal("unlock of a waiter left it queued")
	}
	if res, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}, KeepRunning: true}); err != nil || res.State != LockActive {
		t.Fatalf("keep-running unlock with nobody waiting: %+v %v", res, err)
	}
	if w.env(e1.ID).State != registry.StateRunning {
		t.Fatal("keep-running unlock parked the env")
	}

	// A waiting lock blocks until the holder unlocks, then returns ports and URLs.
	type result struct {
		res *LockResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}, Wait: true, Timeout: 20 * time.Second})
		done <- result{res, err}
	}()
	waitFor(t, "env2 queued", func() bool { return w.lock().Position(e2.ID) == 1 })
	select {
	case r := <-done:
		t.Fatalf("lock returned while the slot was held: %+v %v", r.res, r.err)
	case <-time.After(200 * time.Millisecond):
	}
	res, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}, KeepRunning: true})
	if err != nil || res.State != LockParked || res.Next == nil || *res.Next != e2.Slug {
		t.Fatalf("unlock with a waiter: %+v %v", res, err)
	}
	r := <-done
	if r.err != nil || r.res.State != LockActive || r.res.Ports["web"] != e2.Ports["web"] || r.res.URLs["web"] == "" {
		t.Fatalf("lock result = %+v %v", r.res, r.err)
	}
	w.assertParked(e1)
	if got := httpGet(t, e2.Ports["web"]); !strings.HasPrefix(got, e2.Slug) {
		t.Errorf("resumed env answered %q", got)
	}
	if v := w.view(e1.ID); v.State != LockParked || v.Holder != e2.Slug {
		t.Errorf("former holder view = %+v", v)
	}
	assertDoctorClean(t, w.e)

	// Resume from parked: hooks with unchanged inputs do not run again; ready hooks do (FR-2).
	begin := time.Now()
	r2, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}, Wait: false})
	if err != nil || r2.State != LockWaiting {
		t.Fatalf("lock while held: %+v %v", r2, err)
	}
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}}); err != nil {
		t.Fatal(err)
	}
	w.waitState(e1.ID, registry.StateRunning)
	if d := time.Since(begin); d > 10*time.Second {
		t.Errorf("resume took %s, over the up target", d)
	}
	if n := count(t, filepath.Join(spec1.Root, "create.count")); n != 1 {
		t.Errorf("create hook ran %d times, want once (inputs unchanged)", n)
	}
	if n := count(t, filepath.Join(spec1.Root, "ready.count")); n != 2 {
		t.Errorf("ready hook ran %d times, want twice", n)
	}
	w.assertParked(e2)
	if lk := w.lock(); len(lk.Holders) != 1 || lk.Holders[0].EnvID != e1.ID || len(lk.Queue) != 0 {
		t.Errorf("lock after the second hand-over = %+v", lk)
	}
	// Unlocking a lock the env does not hold is a no-op (NFR-4).
	if res, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}}); err != nil || res.State != LockParked {
		t.Errorf("unlock of a parked env: %+v %v", res, err)
	}
	// Locking a held lock renews it.
	w.clock.Advance(30 * time.Second)
	before := w.lock().Holders[0].LeaseExpires
	if res, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}}); err != nil || res.State != LockActive {
		t.Fatalf("relock: %+v %v", res, err)
	}
	if after := w.lock().Holders[0].LeaseExpires; !after.After(before) {
		t.Errorf("relock did not renew the lease: %v -> %v", before, after)
	}
}

func TestLockUpWaitsAndTimesOut(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	ctx := context.Background()
	s1 := w.up(spec1, &LockRequest{NoWait: true})
	e1 := s1.Env()

	// up without --no-wait waits; on timeout the env stays parked and queued, not failed.
	s2, err := w.e.Up(ctx, UpOptions{Caller: caller(spec2.Root), Spec: spec2, Lock: &LockRequest{Timeout: 200 * time.Millisecond}})
	if !errors.Is(err, ErrLockTimeout) || s2 == nil || !s2.Parked() {
		t.Fatalf("up timeout: %v", err)
	}
	if !strings.Contains(err.Error(), e1.Slug) || !strings.Contains(err.Error(), "position 1 of 1") {
		t.Errorf("timeout error does not name the holder and position: %v", err)
	}
	e2 := s2.Env()
	t.Cleanup(func() {
		_ = w.e.Down(ctx, DownOptions{Caller: caller(spec2.Root), ID: e2.ID, Spec: spec2, Force: true})
	})
	if rec := w.env(e2.ID); !rec.Parked() || w.lock().Position(e2.ID) != 1 {
		t.Fatalf("after timeout: %+v queue %+v", rec, w.lock().Queue)
	}

	// up that waits gets the slot when the holder unlocks and carries on to running.
	done := make(chan error, 1)
	go func() {
		s, err := w.e.Up(ctx, UpOptions{Caller: caller(spec2.Root), Spec: spec2, Lock: &LockRequest{Timeout: 20 * time.Second}})
		if err == nil {
			w.e.Keep(s)
		}
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("waiting up: %v", err)
	}
	if rec := w.env(e2.ID); rec.State != registry.StateRunning || rec.StoppedReason != "" {
		t.Errorf("waiting up left %s (%q)", rec.State, rec.StoppedReason)
	}
	w.assertParked(e1)

	// Ctrl-C while waiting leaves the queue (FR-4).
	cctx, cancel := context.WithCancel(ctx)
	errc := make(chan error, 1)
	go func() {
		_, err := w.e.Lock(cctx, LockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}, Wait: true})
		errc <- err
	}()
	waitFor(t, "env1 queued", func() bool { return w.lock().Position(e1.ID) == 1 })
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled lock: %v", err)
	}
	if w.lock().Position(e1.ID) != 0 {
		t.Errorf("cancelled waiter is still queued")
	}
}

func TestLockLeaseExpiresAndForce(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	_, spec3 := w.worktree(1)
	ctx := context.Background()
	s1 := w.up(spec1, &LockRequest{NoWait: true})
	s2 := w.up(spec2, &LockRequest{NoWait: true})
	e1, e2 := s1.Env(), s2.Env()

	// Activity renews the lease; silence for lock_idle releases it (FR-6).
	w.clock.Advance(50 * time.Second)
	w.e.TouchLock(ctx, e1.ID)
	w.clock.Advance(50 * time.Second)
	if err := w.e.LockTick(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if w.lock().Holder(e1.ID) == nil {
		t.Fatal("a touched lease expired early")
	}
	w.clock.Advance(61 * time.Second)
	if err := w.e.LockTick(ctx); err != nil {
		t.Fatal(err)
	}
	w.waitState(e2.ID, registry.StateRunning)
	w.assertParked(e1)
	lk := w.lock()
	if lk.Holder(e2.ID) == nil || lk.Loss(e1.ID) == nil || lk.Loss(e1.ID).By != e2.Slug {
		t.Fatalf("lock after expiry = %+v", lk)
	}
	// The former holder's next verb fails with the error naming the new holder.
	_, _, err := w.e.Fork(ctx, ForkOptions{Caller: caller(spec1.Root), Spec: spec1, Parent: Target{ID: e1.ID}})
	if !errors.Is(err, ErrLockLost) || !strings.Contains(err.Error(), e2.Slug) || !strings.Contains(err.Error(), "env_lock") {
		t.Fatalf("fork after losing the lock: %v", err)
	}
	if err := w.e.CheckActive(ctx, Target{ID: e1.ID}); !errors.Is(err, ErrLockLost) || !strings.Contains(err.Error(), "lease expired") {
		t.Errorf("CheckActive = %v", err)
	}
	if v := w.view(e1.ID); !strings.Contains(v.Lost, e2.Slug) {
		t.Errorf("lost not in the view: %+v", v)
	}
	if err := w.e.CheckActive(ctx, Target{ID: e2.ID}); err != nil {
		t.Errorf("CheckActive on the holder = %v", err)
	}

	// --force releases another env's lock and hands it over; the former holder learns why (FR-7).
	s3 := w.up(spec3, &LockRequest{NoWait: true})
	e3 := s3.Env()
	res, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec3.Root), Target: Target{ID: e2.ID}, Force: true, KeepRunning: true})
	if err != nil || res.Next == nil || *res.Next != e3.Slug {
		t.Fatalf("force unlock: %+v %v", res, err)
	}
	w.waitState(e3.ID, registry.StateRunning)
	w.assertParked(e2)
	if err := w.e.CheckActive(ctx, Target{ID: e2.ID}); err == nil || !strings.Contains(err.Error(), "--force") ||
		!strings.Contains(err.Error(), e3.Slug) {
		t.Errorf("forced holder's error = %v", err)
	}
	// Asking again clears the loss.
	if _, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}}); err != nil {
		t.Fatal(err)
	}
	if w.lock().Loss(e2.ID) != nil {
		t.Errorf("loss kept after asking again")
	}
	assertDoctorClean(t, w.e)
}

func TestLockMCPSessionHoldsUntilTransportCloses(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	ctx := context.Background()
	s1 := w.up(spec1, &LockRequest{NoWait: true})
	s2 := w.up(spec2, &LockRequest{NoWait: true})
	e1, e2 := s1.Env(), s2.Env()
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}}); err != nil {
		t.Fatal(err)
	}
	w.waitState(e2.ID, registry.StateRunning)

	// An MCP server takes the lock for env1 (it waits behind env2's lease), holding it by its transport.
	sess := &registry.LockSession{ID: "sess-1", PID: os.Getpid()}
	w.e.AttachSession(sess.ID)
	done := make(chan error, 1)
	go func() {
		_, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}, Session: sess, Wait: true, Timeout: 20 * time.Second})
		done <- err
	}()
	waitFor(t, "env1 queued", func() bool { return w.lock().Position(e1.ID) == 1 })
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	h := w.lock().Holder(e1.ID)
	if h == nil || len(h.Sessions) != 1 || !h.LeaseExpires.IsZero() {
		t.Fatalf("mcp holder = %+v", h)
	}
	// A session-held lock does not expire with silence.
	w.clock.Advance(time.Hour)
	_ = w.e.LockTick(ctx)
	time.Sleep(100 * time.Millisecond)
	if w.lock().Holder(e1.ID) == nil {
		t.Fatal("an open session's lock expired")
	}
	// env2 queues; closing the transport releases env1 and resumes env2.
	if _, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}}); err != nil {
		t.Fatal(err)
	}
	w.e.EndSession(ctx, sess.ID)
	w.waitState(e2.ID, registry.StateRunning)
	w.assertParked(e1)
	if l := w.lock().Loss(e1.ID); l == nil || !strings.Contains(l.Reason, "session ended") {
		t.Errorf("loss = %+v", l)
	}
}

func TestLockSessionOfDeadProcessReleasedOnTick(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	ctx := context.Background()
	s1 := w.up(spec1, &LockRequest{NoWait: true, Session: &registry.LockSession{ID: "gone", PID: deadOwner.PID}})
	s2 := w.up(spec2, &LockRequest{NoWait: true})
	e1, e2 := s1.Env(), s2.Env()
	if h := w.lock().Holder(e1.ID); h == nil || len(h.Sessions) != 1 {
		t.Fatalf("holder = %+v", h)
	}
	// After a daemon restart nothing is attached; a session whose process is gone is confirmed gone (NFR-3).
	if err := w.e.LockTick(ctx); err != nil {
		t.Fatal(err)
	}
	w.waitState(e2.ID, registry.StateRunning)
	w.assertParked(e1)
}

func TestLockForkSharesSlot(t *testing.T) {
	w := newLockWorld(t)
	_, spec := w.worktree(1)
	_, spec2 := w.worktree(1)
	ctx := context.Background()
	s := w.up(spec, &LockRequest{NoWait: true})
	parent := s.Env()
	child, res, err := w.e.Fork(ctx, ForkOptions{Caller: caller(spec.Root), Spec: spec, Parent: Target{ID: parent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	w.e.Keep(child)
	cenv := child.Env()
	if cenv.State != registry.StateRunning || res.Lock == nil || res.Lock.State != LockActive || res.Lock.Holder != parent.Slug {
		t.Fatalf("child %s, lock %+v", cenv.State, res.Lock)
	}
	if lk := w.lock(); len(lk.Holders) != 1 || len(lk.Queue) != 0 {
		t.Fatalf("fork took a slot: %+v", lk)
	}
	// Unlock parks parent and child together and hands over.
	s2 := w.up(spec2, &LockRequest{NoWait: true})
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec.Root), Target: Target{ID: parent.ID}}); err != nil {
		t.Fatal(err)
	}
	w.waitState(s2.Env().ID, registry.StateRunning)
	w.assertParked(parent)
	w.assertParked(cenv)
	if v := w.view(cenv.ID); v.State != LockParked {
		t.Errorf("parked child view = %+v", v)
	}

	// A fork of a parked env is created parked; its post_fork waits for its first grant.
	gc, gres, err := w.e.Fork(ctx, ForkOptions{Caller: caller(spec.Root), Spec: spec, Parent: Target{ID: parent.ID}})
	if err != nil || gc != nil || gres.Lock == nil || gres.Lock.State != LockParked {
		t.Fatalf("fork of a parked env: %v %v %+v", gc, err, gres)
	}
	if rec := w.env(gres.ID); !rec.Parked() || len(rec.PendingHooks) != 1 {
		t.Fatalf("parked fork = %+v", rec)
	}

	// Granting the parent resumes only the parent; a child resumes on its own lock, sharing the parent's slot.
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec2.Root), Target: Target{ID: s2.Env().ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec.Root), Target: Target{ID: parent.ID}, Wait: true}); err != nil {
		t.Fatal(err)
	}
	if w.env(parent.ID).State != registry.StateRunning || !w.env(cenv.ID).Parked() {
		t.Fatalf("grant resumed parent %s child %s", w.env(parent.ID).State, w.env(cenv.ID).State)
	}
	cres, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec.Root), Target: Target{ID: gres.ID}, Wait: true})
	if err != nil || cres.State != LockActive || cres.Holder != parent.Slug {
		t.Fatalf("child lock: %+v %v", cres, err)
	}
	grec := w.env(gres.ID)
	if grec.State != registry.StateRunning || len(grec.PendingHooks) != 0 {
		t.Errorf("parked fork after its lock: %s pending %v", grec.State, grec.PendingHooks)
	}
	if lk := w.lock(); len(lk.Holders) != 1 {
		t.Errorf("child lock took a slot: %+v", lk)
	}
	t.Cleanup(func() {
		_ = w.e.Release(ctx, gres.ID, true)
		_ = w.e.Release(ctx, cenv.ID, true)
	})
}

func TestLockDownHandsOverAndLeavesQueue(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	_, spec3 := w.worktree(1)
	ctx := context.Background()
	e1 := w.up(spec1, &LockRequest{NoWait: true}).Env()
	e2 := w.up(spec2, &LockRequest{NoWait: true}).Env()
	e3 := w.up(spec3, &LockRequest{NoWait: true}).Env()
	// A waiting lock call learns its env was brought down.
	errc := make(chan error, 1)
	go func() {
		_, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}, Wait: true})
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := w.e.Down(ctx, DownOptions{Caller: caller(spec2.Root), ID: e2.ID, Spec: spec2, Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; !errors.Is(err, ErrLockLost) {
		t.Errorf("waiter of a destroyed env: %v", err)
	}
	if lk := w.lock(); lk.Position(e2.ID) != 0 || lk.Position(e3.ID) != 1 {
		t.Fatalf("queue after down of a waiter: %+v", lk.Queue)
	}
	_ = w.e.Release(ctx, e1.ID, true)
	if err := w.e.Down(ctx, DownOptions{Caller: caller(spec1.Root), ID: e1.ID, Spec: spec1, Force: true}); err != nil {
		t.Fatal(err)
	}
	w.waitState(e3.ID, registry.StateRunning)
	if lk := w.lock(); lk.Holder(e3.ID) == nil || lk.Holder(e1.ID) != nil {
		t.Errorf("lock after down of the holder: %+v", lk)
	}
}

func TestLockResumeFailureHandsSlotOn(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	_, spec3 := w.worktree(1)
	ctx := context.Background()
	e1 := w.up(spec1, &LockRequest{NoWait: true}).Env()
	e2 := w.up(spec2, &LockRequest{NoWait: true}).Env()
	e3 := w.up(spec3, &LockRequest{NoWait: true}).Env()
	// env2 breaks while parked: its worker now exits before it is ready.
	w.mu.Lock()
	spec2.Services["worker"].Environment["SPWN_ENGINE_HELPER"] = "exit"
	spec2.Services["worker"].Restart = config.RestartNo
	w.mu.Unlock()
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}}); err != nil {
		t.Fatal(err)
	}
	w.waitState(e3.ID, registry.StateRunning)
	w.e.waitJobs()
	rec := w.env(e2.ID)
	if rec.State != registry.StateFailed {
		t.Errorf("broken env is %s", rec.State)
	}
	// The failed resume gave its slot up, so nothing it started may still run (NFR-2).
	if rec.Owner != nil {
		t.Errorf("failed env kept an owner: %+v", rec.Owner)
	}
	for name, svc := range rec.Services {
		if svc.PGID > 0 && osproc.GroupAlive(svc.PGID) {
			t.Errorf("service %s (pgid %d) of the env whose resume failed still runs", name, svc.PGID)
		}
	}
	if w.e.session(e2.ID) != nil {
		t.Errorf("env whose resume failed is still supervised")
	}
	lk := w.lock()
	if lk.Holder(e3.ID) == nil || len(lk.Queue) != 1 || lk.Queue[0].EnvID != e2.ID || !lk.Queue[0].Failed {
		t.Fatalf("lock after a failed resume: %+v", lk)
	}
	if lk.Position(e1.ID) != 0 {
		t.Errorf("released env queued itself")
	}
}

func TestLockCrashRecovery(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	_, spec3 := w.worktree(1)
	ctx := context.Background()
	// First daemon: env1 active, env2 parked (out of the queue), env3 waiting.
	first := w.engine(deadOwner)
	w.e = first
	e1 := w.up(spec1, &LockRequest{NoWait: true}).Env()
	e2 := w.up(spec2, &LockRequest{NoWait: true}).Env()
	if _, err := first.Unlock(ctx, UnlockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}}); err != nil {
		t.Fatal(err)
	}
	e3 := w.up(spec3, &LockRequest{NoWait: true}).Env()
	want, err := first.LockStatus(ctx, "locky", nil)
	if err != nil {
		t.Fatal(err)
	}
	first.DetachAll() // kill -9: services keep running, memory is gone

	next := w.engine(registry.Process{PID: os.Getpid()})
	w.e = next
	if err := next.AdoptOrphans(ctx, caller(""), nil); err != nil {
		t.Fatal(err)
	}
	if err := next.LockTick(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := next.LockStatus(ctx, "locky", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Holders) != 1 || got.Holders[0].Env != e1.ID || !got.Holders[0].ExpiresAt.Equal(*want.Holders[0].ExpiresAt) ||
		len(got.Queue) != 1 || got.Queue[0].Env != e3.ID || len(got.Parked) != 1 || got.Parked[0].Env != e2.ID {
		t.Fatalf("lock status after restart:\ngot  %+v\nwant %+v", got, want)
	}
	if w.env(e1.ID).State != registry.StateRunning || next.session(e1.ID) == nil {
		t.Errorf("holder not adopted")
	}
	assertDoctorClean(t, next)

	// A crash between parking the holder and the hand-off write leaves a parked holder: the next daemon frees the
	// slot and grants the queue (PRD 013 edge case).
	if err := next.Park(ctx, e1.ID, caller(spec1.Root), nil); err != nil {
		t.Fatal(err)
	}
	third := w.engine(registry.Process{PID: os.Getpid()})
	w.e = third
	if err := third.LockTick(ctx); err != nil {
		t.Fatal(err)
	}
	w.waitState(e3.ID, registry.StateRunning)
	if lk := w.lock(); lk.Holder(e1.ID) != nil || lk.Holder(e3.ID) == nil || len(lk.Holders) != 1 {
		t.Errorf("lock after the half hand-off: %+v", lk)
	}
	if lk := w.lock(); lk.Loss(e1.ID) != nil {
		t.Errorf("a crash recorded a loss")
	}
}

func TestLockWaiterWithRemovedWorktreeDropped(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	root2, spec2 := w.worktree(1)
	ctx := context.Background()
	w.up(spec1, &LockRequest{NoWait: true})
	e2 := w.up(spec2, &LockRequest{NoWait: true}).Env()
	if err := os.RemoveAll(root2); err != nil {
		t.Fatal(err)
	}
	if err := w.e.LockTick(ctx); err != nil {
		t.Fatal(err)
	}
	if w.lock().Position(e2.ID) != 0 {
		t.Errorf("waiter with a removed worktree still queued")
	}
}

func TestLockResetOfParkedEnv(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	ctx := context.Background()
	w.up(spec1, &LockRequest{NoWait: true})
	s2 := w.up(spec2, &LockRequest{NoWait: true})
	e2 := s2.Env()
	sess, err := w.e.Reset(ctx, ResetOptions{Caller: caller(spec2.Root), Spec: spec2, Target: Target{ID: e2.ID}})
	if err != nil || sess != nil {
		t.Fatalf("reset of a parked env: %v %v", sess, err)
	}
	rec := w.env(e2.ID)
	if !rec.Parked() || len(rec.PendingHooks) != 1 || rec.PendingHooks[0] != "post_reset" {
		t.Fatalf("after reset: %+v", rec)
	}
	if w.lock().Position(e2.ID) != 1 {
		t.Errorf("reset took the env out of the queue")
	}
	for name, r := range rec.Services {
		if r.PGID > 0 && osproc.GroupAlive(r.PGID) {
			t.Errorf("reset started %s", name)
		}
	}
}

func TestLockStatusOverCap(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(2)
	_, spec2 := w.worktree(2)
	ctx := context.Background()
	w.up(spec1, &LockRequest{NoWait: true})
	w.up(spec2, &LockRequest{NoWait: true})
	spec1.Limits.Active = 1
	st, err := w.e.LockStatus(ctx, "locky", spec1)
	if err != nil || st.Active != 1 || st.Over != 1 || len(st.Holders) != 2 {
		t.Fatalf("lowered cap: %+v %v", st, err)
	}
	// Nothing is parked retroactively; the cap applies to the next grant.
	_, spec3 := w.worktree(1)
	if s3 := w.up(spec3, &LockRequest{NoWait: true}); !s3.Parked() {
		t.Errorf("an env over the lowered cap started")
	}
}

func TestLockEndedSessionLeavesTheQueue(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	ctx := context.Background()
	w.up(spec1, &LockRequest{NoWait: true})
	e2 := w.up(spec2, &LockRequest{NoWait: true}).Env()
	w.e.AttachSession("s2")
	if _, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID},
		Session: &registry.LockSession{ID: "s2", PID: os.Getpid()}}); err != nil {
		t.Fatal(err)
	}
	w.e.EndSession(ctx, "s2")
	if w.lock().Position(e2.ID) != 0 {
		t.Errorf("an ended session's request is still queued")
	}
}

func TestLockSecretsResolvedOnResumeNeverOnDisk(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	root2, spec2 := w.worktree(1)
	web := spec2.Services["web"]
	web.Environment["SECRET_TOKEN"] = "{{ secrets.TOKEN }}"
	web.Secrets = []string{"TOKEN"}
	addSecret(spec2, "TOKEN", "MY_TOKEN")
	ctx := context.Background()
	e1 := w.up(spec1, &LockRequest{NoWait: true}).Env()
	s2, err := w.e.Up(ctx, UpOptions{Caller: caller(root2, "MY_TOKEN=first-s3cr3t"), Spec: spec2, Lock: &LockRequest{NoWait: true}})
	if err != nil || !s2.Parked() {
		t.Fatalf("up: %v", err)
	}
	e2 := s2.Env()
	t.Cleanup(func() {
		_ = w.e.Release(ctx, e2.ID, true)
		_ = w.e.Down(ctx, DownOptions{Caller: caller(root2), ID: e2.ID, Spec: spec2, Force: true})
	})
	// The waiting lock call carries the caller's environment; the resume resolves the secret from it.
	done := make(chan error, 1)
	go func() {
		_, err := w.e.Lock(ctx, LockOptions{Caller: caller(root2, "MY_TOKEN=second-s3cr3t"), Target: Target{ID: e2.ID}, Wait: true,
			Timeout: 20 * time.Second})
		done <- err
	}()
	waitFor(t, "env2 waiting", func() bool { return len(w.e.waitersOf(e2.ID)) == 1 })
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := httpGet(t, e2.Ports["web"]); got != e2.Slug+" second-s3cr3t" {
		t.Errorf("resumed web sees %q", got)
	}
	// Park it again: no file under the state dir or the worktree holds a secret.
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(root2), Target: Target{ID: e2.ID}}); err != nil {
		t.Fatal(err)
	}
	w.assertParked(e2)
	for _, dir := range []string{w.state, root2} {
		_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err != nil || fi.IsDir() {
				return nil
			}
			b, _ := os.ReadFile(p)
			if strings.Contains(string(b), "s3cr3t") {
				t.Errorf("%s holds a secret value", p)
			}
			return nil
		})
	}
}

func TestLockAgentContextOpensWithRule(t *testing.T) {
	w := newLockWorld(t)
	root1, spec1 := w.worktree(1)
	root0, spec0 := w.worktree(0)
	// env_exec is in the list but not built: the Tools line names only what the MCP server serves (PRD 015 FR-6).
	spec1.Agent.Tools = []string{"env_status", "env_exec", "env_fork", "env_lock", "env_unlock", "env_destroy"}
	spec0.Agent.Tools = spec1.Agent.Tools
	w.up(spec1, &LockRequest{NoWait: true})
	w.up(spec0, &LockRequest{NoWait: true})
	locked, _ := os.ReadFile(filepath.Join(root1, ".spwn", "AGENT.md"))
	if !strings.HasPrefix(string(locked), "## Before you use this env: take the lock") || !strings.Contains(string(locked), "`env_fork`, `env_lock`, `env_status`, `env_unlock`") {
		t.Errorf("AGENT.md with active = 1:\n%s", locked)
	}
	open, _ := os.ReadFile(filepath.Join(root0, ".spwn", "AGENT.md"))
	if strings.Contains(string(open), "take the lock") || strings.Contains(string(open), "`env_lock`") || strings.Contains(string(open), "env_destroy") ||
		strings.Contains(string(open), "env_exec") || !strings.Contains(string(open), "`env_fork`, `env_status`") {
		t.Errorf("AGENT.md with active = 0:\n%s", open)
	}
	if !strings.HasPrefix(string(open), "# spwn env ") {
		t.Errorf("AGENT.md with active = 0 does not open with the env:\n%s", open)
	}
}
