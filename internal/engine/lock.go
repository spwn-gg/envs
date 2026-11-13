package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/registry"
)

// The env lock (PRD 013) caps how many envs of a repo run at once. A holder's env runs; every other env is parked
// (stopped with its data, ports, worktree and URL kept) or waiting in a FIFO queue. The record lives in the registry
// (registry.Lock) and only the daemon writes it; waiters, open MCP transports and in-flight resumes live in memory.
//
// Every decision about one repo's lock runs under that repo's mutex. A release parks the old holder first and then
// writes the lock once with the holder removed and the next waiter granted, so a crash in between leaves at most a
// free slot, never two envs over the cap (NFR-3).

// Lock states reported in status (FR-13).
const (
	LockActive  = "active"
	LockParked  = "parked"
	LockWaiting = "waiting"
	LockNone    = "none"
)

// DefaultLockTimeout is how long lock and up wait for a slot when the caller sets no timeout (FR-4).
const DefaultLockTimeout = 10 * time.Minute

// ErrLockLost means the env's lock was taken from it, or the env is parked, and it must ask again (FR-6).
var ErrLockLost = errors.New("lock lost")

// ErrLockTimeout means a wait for a slot timed out; the env stays queued (FR-4).
var ErrLockTimeout = errors.New("timed out waiting for the env lock")

// lockError carries the lock error codes over the daemon's wire protocol.
type lockError struct {
	code string
	msg  string
	is   error
}

func (e *lockError) Error() string        { return e.msg }
func (e *lockError) Is(target error) bool { return target == e.is }

// Code is the error code jobs report (job.ErrorOf).
func (e *lockError) Code() string { return e.code }

// LockView is the lock object of `spwn status --json`, `spwn list --json` and env_status (FR-13).
type LockView struct {
	State string `json:"state"`
	// Holder is the env whose slot this env uses (active) or waits for (waiting, parked): slugs, comma-separated.
	Holder string `json:"holder,omitempty"`
	// Position is the 1-based place in the queue of a waiting env.
	Position int `json:"position,omitempty"`
	// ExpiresAt is when the holding lease ends without activity; absent while only an MCP session holds it.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Lost says why the env lost its lock, until it asks again (FR-6).
	Lost string `json:"lost,omitempty"`
}

// LockRequest makes up take a slot of the env lock before it starts services (FR-8). Session is set when an MCP
// server asks: its lock then lasts as long as its transport (FR-6).
type LockRequest struct {
	NoWait  bool
	Timeout time.Duration
	Session *registry.LockSession
}

// LockOptions configures Lock.
type LockOptions struct {
	Caller Caller
	// Spec is the caller's spec; nil loads the env's own.
	Spec   *config.Spec
	Target Target
	// Session is the MCP server asking; nil for the CLI, whose lock is a lease.
	Session *registry.LockSession
	// Wait blocks until the slot is granted or Timeout (default DefaultLockTimeout) passes.
	Wait    bool
	Timeout time.Duration
	Log     io.Writer
}

// LockResult is what lock returns (FR-4, MCP env_lock).
type LockResult struct {
	State     string            `json:"state"`
	Env       string            `json:"env"`
	Holder    string            `json:"holder,omitempty"`
	Position  int               `json:"position,omitempty"`
	ExpiresAt *time.Time        `json:"expires_at,omitempty"`
	Ports     map[string]int    `json:"ports,omitempty"`
	URLs      map[string]string `json:"urls,omitempty"`
}

// UnlockOptions configures Unlock.
type UnlockOptions struct {
	Caller Caller
	Target Target
	// KeepRunning releases only when someone waits (FR-5): the CLI's default.
	KeepRunning bool
	// Force releases another session's lock; the former holder sees ErrLockLost (FR-7).
	Force bool
	Log   io.Writer
}

// UnlockResult is what unlock returns (FR-5, MCP env_unlock).
type UnlockResult struct {
	State string `json:"state"`
	Env   string `json:"env"`
	// Next is the env that got the slot, if any.
	Next *string `json:"next"`
}

// LockStatusView is `spwn lock status` (FR-13).
type LockStatusView struct {
	Project string `json:"project"`
	// Active is the cap; Over is how many envs run beyond it (after the cap was lowered).
	Active  int                 `json:"active"`
	Over    int                 `json:"over,omitempty"`
	Holders []LockHolderView    `json:"holders"`
	Queue   []LockWaiterView    `json:"queue"`
	Parked  []LockParkedView    `json:"parked"`
	Lost    []registry.LockLoss `json:"lost,omitempty"`
}

// LockHolderView is one holder in `spwn lock status`.
type LockHolderView struct {
	Env        string     `json:"env"`
	Slug       string     `json:"slug"`
	State      string     `json:"state"`
	HeldBy     string     `json:"held_by"` // "cli", "mcp" or "cli+mcp"
	Sessions   []string   `json:"sessions,omitempty"`
	Since      time.Time  `json:"since"`
	LastActive time.Time  `json:"last_active"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

// LockWaiterView is one waiter in `spwn lock status`, in queue order.
type LockWaiterView struct {
	Env         string    `json:"env"`
	Slug        string    `json:"slug"`
	Position    int       `json:"position"`
	RequestedAt time.Time `json:"requested_at"`
	Failed      bool      `json:"failed,omitempty"`
}

// LockParkedView is one parked env in `spwn lock status`.
type LockParkedView struct {
	Env   string    `json:"env"`
	Slug  string    `json:"slug"`
	Since time.Time `json:"since"`
}

// JobFunc is work the engine hands to its job runner.
type JobFunc func(ctx context.Context, log io.Writer) error

// JobRunner runs fn as a job serialized with other jobs on envID and returns a function that waits for its result.
// The daemon runs these in its job table; the default runs them on a goroutine.
type JobRunner func(verb, envID string, fn JobFunc) (wait func(ctx context.Context) error)

// lockWaiter is a caller blocked until its env is granted a slot.
type lockWaiter struct {
	granted chan struct{}
	// outcome is set under lockMem.mu before granted closes: "granted" or "removed".
	outcome string
}

// lockMem is the lock's in-memory side.
type lockMem struct {
	mu       sync.Mutex
	proj     map[string]*sync.Mutex
	waiters  map[string][]*lockWaiter // env id → blocked callers
	callers  map[string]Caller        // env id → last caller that asked for it, for resumes nobody waits on
	sessions map[string]registry.LockSession
	attached map[string]int  // session id → open transports
	resuming map[string]bool // env ids granted and not yet up
	run      JobRunner
	// Without a JobRunner, jobs run on goroutines serialized per env (envJobs) and counted (jobs), so a resume
	// never races another job on its env and the engine can wait for its own work to finish.
	envJobs map[string]*sync.Mutex
	jobs    sync.WaitGroup
}

func newLockMem() lockMem {
	return lockMem{proj: map[string]*sync.Mutex{}, waiters: map[string][]*lockWaiter{}, callers: map[string]Caller{},
		sessions: map[string]registry.LockSession{}, attached: map[string]int{}, resuming: map[string]bool{},
		envJobs: map[string]*sync.Mutex{}}
}

// waitJobs waits for every job started without a JobRunner to finish.
func (e *Engine) waitJobs() { e.lk.jobs.Wait() }

// SetJobRunner makes the engine run resumes and releases through run (the daemon's job table) so they are
// serialized with other jobs on the same env.
func (e *Engine) SetJobRunner(run JobRunner) {
	e.lk.mu.Lock()
	e.lk.run = run
	e.lk.mu.Unlock()
}

func (e *Engine) runJob(verb, envID string, fn JobFunc) func(ctx context.Context) error {
	e.lk.mu.Lock()
	run := e.lk.run
	e.lk.mu.Unlock()
	if run != nil {
		return run(verb, envID, fn)
	}
	e.lk.mu.Lock()
	mu := e.lk.envJobs[envID]
	if mu == nil {
		mu = &sync.Mutex{}
		e.lk.envJobs[envID] = mu
	}
	e.lk.jobs.Add(1)
	e.lk.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		defer e.lk.jobs.Done()
		mu.Lock()
		defer mu.Unlock()
		done <- fn(context.Background(), nil)
	}()
	return func(ctx context.Context) error {
		select {
		case err := <-done:
			done <- err
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (e *Engine) projectMu(project string) *sync.Mutex {
	e.lk.mu.Lock()
	defer e.lk.mu.Unlock()
	m := e.lk.proj[project]
	if m == nil {
		m = &sync.Mutex{}
		e.lk.proj[project] = m
	}
	return m
}

func (e *Engine) rememberCaller(id string, c Caller) {
	if c.Environ == nil {
		return
	}
	e.lk.mu.Lock()
	e.lk.callers[id] = c
	e.lk.mu.Unlock()
}

func (e *Engine) callerFor(id string) Caller {
	e.lk.mu.Lock()
	defer e.lk.mu.Unlock()
	if c, ok := e.lk.callers[id]; ok {
		return c
	}
	return Caller{Environ: os.Environ()}
}

func (e *Engine) setResuming(id string, on bool) {
	e.lk.mu.Lock()
	defer e.lk.mu.Unlock()
	if on {
		e.lk.resuming[id] = true
	} else {
		delete(e.lk.resuming, id)
	}
}

func (e *Engine) isResuming(id string) bool {
	e.lk.mu.Lock()
	defer e.lk.mu.Unlock()
	return e.lk.resuming[id]
}

// lockOn reports whether spec turns the env lock on.
func lockOn(spec *config.Spec) bool { return spec != nil && spec.Limits.Active >= 1 }

func lockIdle(spec *config.Spec) time.Duration {
	if spec == nil || spec.Limits.LockIdle <= 0 {
		return 30 * time.Minute
	}
	return spec.Limits.LockIdle
}

func (e *Engine) getLock(ctx context.Context, project string) (*registry.Lock, error) {
	return e.deps.Store.GetLock(ctx, project)
}

// putLock writes lk when it differs from before.
func (e *Engine) putLock(ctx context.Context, before, lk *registry.Lock) error {
	if before != nil && lockEqual(before, lk) {
		return nil
	}
	lk.UpdatedAt = e.deps.Clock.Now()
	return e.deps.Store.PutLock(ctx, lk)
}

func lockEqual(a, b *registry.Lock) bool {
	ac, bc := *a, *b
	ac.UpdatedAt, bc.UpdatedAt = time.Time{}, time.Time{}
	return fmt.Sprintf("%+v", ac) == fmt.Sprintf("%+v", bc)
}

// coveringHolder returns the holder whose slot env uses: env itself, else its nearest holding ancestor (a fork made
// by a holder shares its slot, FR-9).
func (e *Engine) coveringHolder(ctx context.Context, lk *registry.Lock, env *registry.Env) (*registry.LockHolder, *registry.Env) {
	seen := map[string]bool{}
	for x := env; x != nil && !seen[x.ID]; {
		seen[x.ID] = true
		if h := lk.Holder(x.ID); h != nil {
			return h, x
		}
		if x.Parent == "" {
			break
		}
		p, err := e.deps.Store.Get(ctx, x.Parent)
		if err != nil {
			break
		}
		x = p
	}
	return nil, nil
}

// renew marks a holder active now and extends its lease, or adds an MCP session to it.
func (e *Engine) renew(h *registry.LockHolder, sess *registry.LockSession, idle time.Duration) {
	now := e.deps.Clock.Now()
	h.LastActive = now
	if idle > 0 {
		h.LockIdle = idle
	}
	if sess != nil {
		if !slices.ContainsFunc(h.Sessions, func(s registry.LockSession) bool { return s.ID == sess.ID }) {
			h.Sessions = append(h.Sessions, *sess)
		}
		return
	}
	h.LeaseExpires = now.Add(h.LockIdle)
}

// grantLocked moves waiters from the head of the queue into free slots and returns the granted env ids. Waiters
// whose env is gone are dropped. Caller holds the project mutex.
func (e *Engine) grantLocked(ctx context.Context, lk *registry.Lock) []string {
	var granted []string
	for lk.Active <= 0 || len(lk.Holders) < lk.Active {
		i := slices.IndexFunc(lk.Queue, func(w registry.LockWaiter) bool { return !w.Failed })
		if i < 0 {
			break
		}
		w := lk.Queue[i]
		lk.Queue = slices.Delete(lk.Queue, i, i+1)
		if _, err := e.deps.Store.Get(ctx, w.EnvID); err != nil {
			continue
		}
		now := e.deps.Clock.Now()
		h := registry.LockHolder{EnvID: w.EnvID, Slug: w.Slug, Since: now, LastActive: now, LockIdle: lk.LockIdleOr()}
		e.lk.mu.Lock()
		sess, hasSess := e.lk.sessions["env:"+w.EnvID]
		delete(e.lk.sessions, "env:"+w.EnvID)
		e.lk.resuming[w.EnvID] = true
		e.lk.mu.Unlock()
		if hasSess {
			h.Sessions = []registry.LockSession{sess}
		} else {
			h.LeaseExpires = now.Add(h.LockIdle)
		}
		lk.Holders = append(lk.Holders, h)
		lk.Lost = slices.DeleteFunc(lk.Lost, func(l registry.LockLoss) bool { return l.EnvID == w.EnvID })
		granted = append(granted, w.EnvID)
	}
	return granted
}

// notifyGranted wakes the callers waiting for each granted env; an env nobody waits for is resumed by a job.
func (e *Engine) notifyGranted(ids []string, except string) {
	for _, id := range ids {
		if id == except {
			continue
		}
		if e.wake(id, "granted") {
			continue
		}
		e.runJob("resume", id, func(ctx context.Context, log io.Writer) error {
			return e.ResumeGranted(ctx, id, e.callerFor(id), log)
		})
	}
}

// wake ends every wait on env with outcome and reports whether anyone was waiting.
func (e *Engine) wake(id, outcome string) bool {
	e.lk.mu.Lock()
	ws := e.lk.waiters[id]
	delete(e.lk.waiters, id)
	for _, w := range ws {
		w.outcome = outcome
		close(w.granted)
	}
	e.lk.mu.Unlock()
	return len(ws) > 0
}

func (e *Engine) addWaiter(id string) *lockWaiter {
	w := &lockWaiter{granted: make(chan struct{})}
	e.lk.mu.Lock()
	e.lk.waiters[id] = append(e.lk.waiters[id], w)
	e.lk.mu.Unlock()
	return w
}

// dropWaiter removes w and returns its outcome if it was already decided.
func (e *Engine) dropWaiter(id string, w *lockWaiter) string {
	e.lk.mu.Lock()
	defer e.lk.mu.Unlock()
	e.lk.waiters[id] = slices.DeleteFunc(e.lk.waiters[id], func(x *lockWaiter) bool { return x == w })
	if len(e.lk.waiters[id]) == 0 {
		delete(e.lk.waiters, id)
	}
	return w.outcome
}

// acquire decides a request for env's slot: renew when env (or an ancestor) holds one, grant when one is free,
// else queue it. With wait it registers a waiter before the decision is written, so no grant is missed. It returns
// whether env is active now and, when not, its waiter (nil without wait).
func (e *Engine) acquire(ctx context.Context, env *registry.Env, spec *config.Spec, sess *registry.LockSession, caller Caller, wait, queue bool) (active bool, w *lockWaiter, lk *registry.Lock, err error) {
	e.rememberCaller(env.ID, caller)
	mu := e.projectMu(env.Project)
	mu.Lock()
	lk, err = e.getLock(ctx, env.Project)
	if err != nil {
		mu.Unlock()
		return false, nil, nil, err
	}
	before := lk.Clone()
	lk.Active = spec.Limits.Active
	lk.LockIdle = lockIdle(spec)
	lk.Lost = slices.DeleteFunc(lk.Lost, func(l registry.LockLoss) bool { return l.EnvID == env.ID })
	var granted []string
	if h, _ := e.coveringHolder(ctx, lk, env); h != nil {
		e.renew(h, sess, lk.LockIdle)
		active = true
	} else {
		if i := lk.Position(env.ID); i > 0 {
			lk.Queue[i-1].Failed = false
		} else if queue {
			lk.Queue = append(lk.Queue, registry.LockWaiter{EnvID: env.ID, Slug: env.Slug, RequestedAt: e.deps.Clock.Now()})
		}
		if sess != nil {
			e.lk.mu.Lock()
			e.lk.sessions["env:"+env.ID] = *sess
			e.lk.mu.Unlock()
		}
		probe := !queue && lk.Position(env.ID) == 0
		if probe {
			// An env that already runs takes a free slot ahead of the queue, but never queues.
			lk.Queue = append([]registry.LockWaiter{{EnvID: env.ID, Slug: env.Slug, RequestedAt: e.deps.Clock.Now()}}, lk.Queue...)
		}
		granted = e.grantLocked(ctx, lk)
		if probe {
			lk.Queue = slices.DeleteFunc(lk.Queue, func(w registry.LockWaiter) bool { return w.EnvID == env.ID })
			e.setResuming(env.ID, false)
		}
		if h := lk.Holder(env.ID); h != nil {
			active = true
			if sess == nil && h.LeaseExpires.IsZero() {
				e.renew(h, nil, lk.LockIdle)
			}
		} else if wait {
			w = e.addWaiter(env.ID)
		}
	}
	if err := e.putLock(ctx, before, lk); err != nil {
		mu.Unlock()
		if w != nil {
			e.dropWaiter(env.ID, w)
		}
		return false, nil, nil, err
	}
	mu.Unlock()
	e.notifyGranted(granted, env.ID)
	return active, w, lk, nil
}

// waitGrant blocks until w is granted. On timeout the env stays queued; on cancellation it leaves the queue, and a
// grant that raced the cancellation is handed back.
func (e *Engine) waitGrant(ctx context.Context, env *registry.Env, w *lockWaiter, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = DefaultLockTimeout
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-w.granted:
	case <-t.C:
		if e.dropWaiter(env.ID, w) == "" {
			return e.timeoutError(ctx, env, timeout)
		}
	case <-ctx.Done():
		outcome := e.dropWaiter(env.ID, w)
		if outcome == "granted" && len(e.waitersOf(env.ID)) == 0 {
			_ = e.giveBack(context.WithoutCancel(ctx), env)
		} else if outcome == "" {
			_ = e.leaveQueue(context.WithoutCancel(ctx), env)
		}
		return ctx.Err()
	}
	if w.outcome == "removed" {
		return &lockError{code: "lock_lost", is: ErrLockLost,
			msg: fmt.Sprintf("env %s left the lock queue (unlocked or brought down) while waiting", env.Slug)}
	}
	return nil
}

func (e *Engine) waitersOf(id string) []*lockWaiter {
	e.lk.mu.Lock()
	defer e.lk.mu.Unlock()
	return e.lk.waiters[id]
}

func (e *Engine) timeoutError(ctx context.Context, env *registry.Env, timeout time.Duration) error {
	lk, _ := e.getLock(ctx, env.Project)
	holder, pos, n := "", 0, 0
	if lk != nil {
		holder = holderDesc(lk, e.deps.Clock.Now())
		pos, n = lk.Position(env.ID), len(lk.Queue)
	}
	return &lockError{code: "lock_timeout", is: ErrLockTimeout,
		msg: fmt.Sprintf("timed out after %s waiting for the env lock of %s: slot held by %s; %s is at position %d of %d "+
			"and stays queued (call env_lock or `spwn lock` again to wait, or `spwn unlock --force --env <holder>`)",
			timeout, env.Project, holder, env.Slug, pos, n)}
}

// holderDesc names the holders with their lease, for messages.
func holderDesc(lk *registry.Lock, now time.Time) string {
	if len(lk.Holders) == 0 {
		return "nobody"
	}
	var parts []string
	for _, h := range lk.Holders {
		s := h.Slug
		switch {
		case len(h.Sessions) > 0:
			s += " (mcp session)"
		case !h.LeaseExpires.IsZero():
			s += fmt.Sprintf(" (lease expires in %s)", h.LeaseExpires.Sub(now).Round(time.Second))
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}

func holderSlugs(lk *registry.Lock) string {
	var s []string
	for _, h := range lk.Holders {
		s = append(s, h.Slug)
	}
	return strings.Join(s, ", ")
}

// leaveQueue removes env from the queue (Ctrl-C while waiting, FR-4).
func (e *Engine) leaveQueue(ctx context.Context, env *registry.Env) error {
	return e.editLock(ctx, env.Project, func(lk *registry.Lock) {
		lk.Queue = slices.DeleteFunc(lk.Queue, func(w registry.LockWaiter) bool { return w.EnvID == env.ID })
	})
}

// giveBack releases a slot granted to an env that is not running (its waiter gave up at the same moment).
func (e *Engine) giveBack(ctx context.Context, env *registry.Env) error {
	e.setResuming(env.ID, false)
	return e.editLock(ctx, env.Project, func(lk *registry.Lock) {
		lk.Holders = slices.DeleteFunc(lk.Holders, func(h registry.LockHolder) bool { return h.EnvID == env.ID })
	})
}

// editLock applies fn to a project's lock under its mutex, grants free slots and notifies.
func (e *Engine) editLock(ctx context.Context, project string, fn func(lk *registry.Lock)) error {
	mu := e.projectMu(project)
	mu.Lock()
	lk, err := e.getLock(ctx, project)
	if err != nil {
		mu.Unlock()
		return err
	}
	before := lk.Clone()
	fn(lk)
	granted := e.grantLocked(ctx, lk)
	err = e.putLock(ctx, before, lk)
	mu.Unlock()
	if err == nil {
		e.notifyGranted(granted, "")
	}
	return err
}

// Lock acquires the env lock for an env (FR-4): a free slot is granted at once and a parked env resumed; otherwise
// the env is queued and, with Wait, the call blocks until it is granted and running. Locking a held lock renews it.
// With [limits].active = 0 it does nothing and reports "none".
func (e *Engine) Lock(ctx context.Context, opts LockOptions) (*LockResult, error) {
	env, err := e.lookup(ctx, opts.Target.ID, opts.Target.Worktree)
	if err != nil {
		return nil, err
	}
	spec := specFor(opts.Spec, env)
	if spec == nil {
		if spec, err = e.deps.LoadSpec(ctx, env); err != nil {
			return nil, err
		}
	}
	res := &LockResult{State: LockNone, Env: env.Slug, Ports: env.Ports, URLs: urls(spec, env, e)}
	if !lockOn(spec) {
		logf(opts.Log, "lock     off ([limits] active = 0); %s needs no lock", env.Slug)
		return res, nil
	}
	active, w, lk, err := e.acquire(ctx, env, spec, opts.Session, opts.Caller, opts.Wait, true)
	if err != nil {
		return nil, err
	}
	if !active {
		res.State, res.Holder, res.Position = LockWaiting, holderSlugs(lk), lk.Position(env.ID)
		logf(opts.Log, "waiting: slot held by %s, position %d of %d", holderDesc(lk, e.deps.Clock.Now()), res.Position, len(lk.Queue))
		if w == nil {
			return res, nil
		}
		if err := e.waitGrant(ctx, env, w, opts.Timeout); err != nil {
			return nil, err
		}
	}
	if err := e.resumeSerialized(ctx, env.ID, opts.Caller, opts.Log); err != nil {
		return nil, err
	}
	fresh, err := e.deps.Store.Get(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	lk, err = e.getLock(ctx, env.Project)
	if err != nil {
		return nil, err
	}
	v := e.lockView(ctx, fresh, lk)
	res.State, res.Holder, res.ExpiresAt = v.State, v.Holder, v.ExpiresAt
	res.Ports, res.URLs = fresh.Ports, urls(specFor(spec, fresh), fresh, e)
	logf(opts.Log, "granted: %s is active", env.Slug)
	return res, nil
}

// resumeSerialized brings a granted env up through the job runner, so it never races another job on the env.
func (e *Engine) resumeSerialized(ctx context.Context, id string, caller Caller, log io.Writer) error {
	wait := e.runJob("resume", id, func(jctx context.Context, jlog io.Writer) error {
		return e.ResumeGranted(jctx, id, caller, multiWriter(log, jlog))
	})
	return wait(ctx)
}

func multiWriter(ws ...io.Writer) io.Writer {
	var out []io.Writer
	for _, w := range ws {
		if w != nil {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return io.MultiWriter(out...)
}

// ResumeGranted brings up an env that holds (or shares) a slot, through the idempotent up path (FR-2): nothing
// happens when it already runs. When the resume fails the env is failed, its slot goes to the next waiter and it
// keeps its place at the head of the queue (PRD 013 edge case).
func (e *Engine) ResumeGranted(ctx context.Context, id string, caller Caller, log io.Writer) error {
	defer e.setResuming(id, false)
	env, err := e.deps.Store.Get(ctx, id)
	if errors.Is(err, registry.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return e.forget(ctx, &registry.Env{ID: id, Project: e.projectOf(ctx, id)})
	}
	if err != nil {
		return err
	}
	lk, err := e.getLock(ctx, env.Project)
	if err != nil {
		return err
	}
	if h, _ := e.coveringHolder(ctx, lk, env); h == nil {
		return nil // released before it came up
	}
	if s := e.session(id); s != nil && liveState(s.Env().State) {
		return nil
	}
	spec, err := e.deps.LoadSpec(ctx, env)
	if err != nil {
		e.resumeFailed(ctx, env, err)
		return err
	}
	s, err := e.upExisting(ctx, spec, env, caller, log)
	if err != nil {
		if ctx.Err() == nil {
			// The env gives its slot up, so nothing it started may keep running (NFR-2): stop what the failed
			// resume brought up, leaving the env failed with its error.
			if s != nil {
				if serr := s.Stop(context.WithoutCancel(ctx)); serr != nil {
					logf(log, "warning: stopping %s after its failed resume: %v", env.Slug, serr)
				}
			}
			e.resumeFailed(context.WithoutCancel(ctx), env, err)
		}
		return err
	}
	e.Keep(s)
	return nil
}

func (e *Engine) projectOf(ctx context.Context, id string) string {
	locks, _ := e.deps.Store.ListLocks(ctx)
	for _, lk := range locks {
		if lk.Holder(id) != nil || lk.Position(id) > 0 {
			return lk.Project
		}
	}
	return ""
}

// resumeFailed hands the slot of an env whose resume failed to the next waiter and puts the env back at the head
// of the queue, marked failed so it is not granted again until it asks.
func (e *Engine) resumeFailed(ctx context.Context, env *registry.Env, cause error) {
	_ = e.editLock(ctx, env.Project, func(lk *registry.Lock) {
		if lk.Holder(env.ID) == nil {
			return
		}
		lk.Holders = slices.DeleteFunc(lk.Holders, func(h registry.LockHolder) bool { return h.EnvID == env.ID })
		lk.Queue = slices.DeleteFunc(lk.Queue, func(w registry.LockWaiter) bool { return w.EnvID == env.ID })
		lk.Queue = append([]registry.LockWaiter{{EnvID: env.ID, Slug: env.Slug, RequestedAt: e.deps.Clock.Now(), Failed: true}}, lk.Queue...)
	})
}

// upExisting brings a registered env up by id: the resume path of up, which also serves forks' children that share
// their parent's worktree. Hook points left pending while the env was parked run now.
func (e *Engine) upExisting(ctx context.Context, spec *config.Spec, env *registry.Env, caller Caller, log io.Writer) (*Session, error) {
	if err := CheckSupported(spec); err != nil {
		return nil, err
	}
	if err := e.checkRuntime(ctx, spec, caller); err != nil {
		return nil, err
	}
	rec, err := e.allocateFor(ctx, spec, env.ID, env.Profiles) // a resume keeps the recorded selection
	if err != nil {
		return nil, err
	}
	s := e.newSession(spec, rec, log)
	lc := lifecycle{}
	if slices.Contains(rec.PendingHooks, string(config.HookPostFork)) {
		lc.postFork, lc.skipCreate = true, !spec.Fork.RerunCreate
	}
	if slices.Contains(rec.PendingHooks, string(config.HookPostReset)) {
		lc.postReset = true
	}
	logf(log, "resume   %s (ports %d-%d)", rec.Slug, rec.PortBase, rec.PortBase+rec.PortCount-1)
	return s, s.run(ctx, caller, lc)
}

// Unlock gives an env's slot back (FR-5): the env and its live forks are parked (services stopped, no teardown
// hooks) and the head of the queue is granted and resumed. An env that only waits leaves the queue. Unlocking a
// lock the env does not hold is a no-op; with KeepRunning it is a no-op while nobody waits.
func (e *Engine) Unlock(ctx context.Context, opts UnlockOptions) (*UnlockResult, error) {
	env, err := e.lookup(ctx, opts.Target.ID, opts.Target.Worktree)
	if err != nil {
		return nil, err
	}
	res := &UnlockResult{Env: env.Slug}
	mu := e.projectMu(env.Project)
	mu.Lock()
	lk, err := e.getLock(ctx, env.Project)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	switch {
	case lk.Holder(env.ID) == nil && lk.Position(env.ID) > 0:
		before := lk.Clone()
		lk.Queue = slices.DeleteFunc(lk.Queue, func(w registry.LockWaiter) bool { return w.EnvID == env.ID })
		err := e.putLock(ctx, before, lk)
		mu.Unlock()
		if err != nil {
			return nil, err
		}
		e.wake(env.ID, "removed")
		logf(opts.Log, "unlock   %s left the queue", env.Slug)
		res.State = e.lockView(ctx, env, lk).State
		return res, nil
	case lk.Holder(env.ID) == nil:
		mu.Unlock()
		res.State = e.lockView(ctx, env, lk).State
		logf(opts.Log, "unlock   %s holds no lock; nothing to do", env.Slug)
		return res, nil
	case opts.KeepRunning && !opts.Force && !slices.ContainsFunc(lk.Queue, func(w registry.LockWaiter) bool { return !w.Failed }):
		mu.Unlock()
		res.State = LockActive
		logf(opts.Log, "unlock   nobody waits; %s keeps running (--keep-running=false parks it)", env.Slug)
		return res, nil
	}
	reason := ""
	if opts.Force {
		reason = "released by `spwn unlock --force`"
	}
	granted, err := e.releaseLocked(ctx, env, opts.Caller, reason, opts.Log)
	mu.Unlock()
	if err != nil {
		return nil, err
	}
	res.State = LockParked
	if len(granted) > 0 {
		if g, err := e.deps.Store.Get(ctx, granted[0]); err == nil {
			res.Next = &g.Slug
		}
		logf(opts.Log, "granted: %s parked, %s resumes", env.Slug, *res.Next)
	} else {
		logf(opts.Log, "unlock   %s parked; nobody waits", env.Slug)
	}
	e.notifyGranted(granted, "")
	return res, nil
}

// releaseLocked parks env and its live forks, then in one write removes its holder, records the loss when reason
// is set (an involuntary release) and grants free slots. Caller holds the project mutex and notifies the granted.
func (e *Engine) releaseLocked(ctx context.Context, env *registry.Env, caller Caller, reason string, log io.Writer) ([]string, error) {
	lk, err := e.getLock(ctx, env.Project)
	if err != nil {
		return nil, err
	}
	if err := e.park(ctx, env, lk, caller, log); err != nil {
		return nil, err
	}
	lk, err = e.getLock(ctx, env.Project)
	if err != nil {
		return nil, err
	}
	before := lk.Clone()
	lk.Holders = slices.DeleteFunc(lk.Holders, func(h registry.LockHolder) bool { return h.EnvID == env.ID })
	granted := e.grantLocked(ctx, lk)
	if reason != "" {
		loss := registry.LockLoss{EnvID: env.ID, Reason: reason, At: e.deps.Clock.Now()}
		if len(granted) > 0 {
			loss.By = slugOfHolder(lk, granted[0])
		}
		lk.Lost = append(slices.DeleteFunc(lk.Lost, func(l registry.LockLoss) bool { return l.EnvID == env.ID }), loss)
	}
	if err := e.putLock(ctx, before, lk); err != nil {
		return nil, err
	}
	return granted, nil
}

func slugOfHolder(lk *registry.Lock, id string) string {
	if h := lk.Holder(id); h != nil {
		return h.Slug
	}
	return id
}

// park stops env and its live descendants that hold no slot of their own, deepest first, keeping data, ports,
// worktree and URL (FR-5, FR-9).
func (e *Engine) park(ctx context.Context, env *registry.Env, lk *registry.Lock, caller Caller, log io.Writer) error {
	desc, err := e.descendants(ctx, env)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range desc {
		if lk.Holder(c.ID) != nil || !liveState(c.State) {
			continue
		}
		if err := e.parkOne(ctx, c, caller, log); err != nil {
			errs = append(errs, err)
		}
	}
	if err := e.parkOne(ctx, env, caller, log); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Park stops an env's services and marks it parked, keeping everything else: what release does to one env, and
// doctor's fix for a parked env with live services (NFR-2).
func (e *Engine) Park(ctx context.Context, envID string, caller Caller, log io.Writer) error {
	env, err := e.lookup(ctx, envID, "")
	if err != nil {
		return err
	}
	return e.parkOne(ctx, env, caller, log)
}

func (e *Engine) parkOne(ctx context.Context, env *registry.Env, caller Caller, log io.Writer) error {
	if s := e.session(env.ID); s != nil {
		s.mu.Lock()
		s.env.StoppedReason = registry.StoppedLock
		s.mu.Unlock()
		if err := e.Release(ctx, env.ID, true); err != nil {
			logf(log, "warning: stopping %s: %v", env.Slug, err)
		}
	}
	fresh, err := e.deps.Store.Get(ctx, env.ID)
	if err != nil {
		return err
	}
	if fresh.Owner != nil && fresh.Owner.PID != e.deps.Self.PID {
		if alive, _ := osproc.Alive(ctx, osproc.Identity{PID: fresh.Owner.PID, StartTime: fresh.Owner.StartTime}); alive {
			// A foreground `spwn up` ignores the lock (FR-12); it is not ours to stop.
			logf(log, "park     %s is owned by foreground pid %d; left running", fresh.Slug, fresh.Owner.PID)
			return nil
		}
	}
	spec, _ := e.deps.LoadSpec(ctx, fresh)
	if err := e.stopRecorded(ctx, spec, fresh, caller.Environ, log); err != nil {
		return err
	}
	_, err = e.update(ctx, env.ID, func(r *registry.Env) {
		if r.State != registry.StateFailed {
			r.State = registry.StateStopped
			r.StoppedReason = registry.StoppedLock
		}
		r.Owner = nil
		for n, rec := range r.Services {
			rec.Ready = false
			if rec.State != "failed" {
				rec.State = "stopped"
			}
			r.Services[n] = rec
		}
	})
	if err == nil {
		logf(log, "parked   %s (data, ports and URL kept)", env.Slug)
	}
	return err
}

// forget removes an env from its repo's lock (it was brought down or vanished): a slot it held goes to the next
// waiter (PRD 013 edge cases).
func (e *Engine) forget(ctx context.Context, env *registry.Env) error {
	if env.Project == "" || !e.deps.Daemon {
		return nil
	}
	e.wake(env.ID, "removed")
	e.lk.mu.Lock()
	delete(e.lk.callers, env.ID)
	delete(e.lk.sessions, "env:"+env.ID)
	e.lk.mu.Unlock()
	return e.editLock(ctx, env.Project, func(lk *registry.Lock) {
		lk.Holders = slices.DeleteFunc(lk.Holders, func(h registry.LockHolder) bool { return h.EnvID == env.ID })
		lk.Queue = slices.DeleteFunc(lk.Queue, func(w registry.LockWaiter) bool { return w.EnvID == env.ID })
		lk.Lost = slices.DeleteFunc(lk.Lost, func(l registry.LockLoss) bool { return l.EnvID == env.ID })
	})
}

// TouchLock renews the lease of the lock env uses after activity on it (FR-6): a verb, MCP call, hook run or proxy
// request. It never blocks behind a hand-off in progress, and writes at most every few seconds per holder.
func (e *Engine) TouchLock(ctx context.Context, id string) {
	env, err := e.lookup(ctx, id, "")
	if err != nil {
		return
	}
	mu := e.projectMu(env.Project)
	if !mu.TryLock() {
		return
	}
	defer mu.Unlock()
	lk, err := e.getLock(ctx, env.Project)
	if err != nil {
		return
	}
	h, _ := e.coveringHolder(ctx, lk, env)
	if h == nil {
		return
	}
	throttle := h.LockIdle / 10
	if throttle > 10*time.Second {
		throttle = 10 * time.Second
	}
	if e.deps.Clock.Now().Sub(h.LastActive) < throttle {
		return
	}
	before := lk.Clone()
	h.LastActive = e.deps.Clock.Now()
	if !h.LeaseExpires.IsZero() {
		h.LeaseExpires = h.LastActive.Add(h.LockIdle)
	}
	_ = e.putLock(ctx, before, lk)
}

// AttachSession records an open MCP transport; EndSession its close. A lock that only a session holds is released
// when the last transport of that session closes (FR-6).
func (e *Engine) AttachSession(id string) {
	e.lk.mu.Lock()
	e.lk.attached[id]++
	e.lk.mu.Unlock()
}

// EndSession drops an MCP session from every lock it holds and releases what nothing else holds.
func (e *Engine) EndSession(ctx context.Context, id string) {
	e.lk.mu.Lock()
	if e.lk.attached[id] > 1 {
		e.lk.attached[id]--
		e.lk.mu.Unlock()
		return
	}
	delete(e.lk.attached, id)
	var queued []string
	for k, s := range e.lk.sessions {
		if s.ID == id {
			delete(e.lk.sessions, k)
			queued = append(queued, strings.TrimPrefix(k, "env:"))
		}
	}
	e.lk.mu.Unlock()
	locks, err := e.deps.Store.ListLocks(ctx)
	if err != nil {
		return
	}
	// A request the session left in the queue goes with it: nobody is left to use the env.
	for _, l := range locks {
		for _, envID := range queued {
			if l.Position(envID) > 0 && l.Holder(envID) == nil {
				_ = e.leaveQueue(ctx, &registry.Env{ID: envID, Project: l.Project})
			}
		}
	}
	for _, l := range locks {
		for _, h := range l.Holders {
			if slices.ContainsFunc(h.Sessions, func(s registry.LockSession) bool { return s.ID == id }) {
				e.expireLater(l.Project, h.EnvID, id)
			}
		}
	}
}

// expireLater re-checks a holder in a job on its env and releases it when nothing holds it any more.
func (e *Engine) expireLater(project, envID, endedSession string) {
	e.runJob("unlock", envID, func(ctx context.Context, log io.Writer) error {
		return e.expire(ctx, project, envID, endedSession, log)
	})
}

// expire releases envID's slot if its lease ran out and no MCP session holds it (FR-6). endedSession, when set, is
// a session known to be closed.
func (e *Engine) expire(ctx context.Context, project, envID, endedSession string, log io.Writer) error {
	mu := e.projectMu(project)
	mu.Lock()
	lk, err := e.getLock(ctx, project)
	if err != nil {
		mu.Unlock()
		return err
	}
	h := lk.Holder(envID)
	if h == nil {
		mu.Unlock()
		return nil
	}
	before := lk.Clone()
	now := e.deps.Clock.Now()
	h.Sessions = slices.DeleteFunc(h.Sessions, func(s registry.LockSession) bool {
		return s.ID == endedSession || !e.sessionAlive(ctx, s)
	})
	if len(h.Sessions) > 0 || (!h.LeaseExpires.IsZero() && now.Before(h.LeaseExpires)) {
		err := e.putLock(ctx, before, lk)
		mu.Unlock()
		return err
	}
	reason := fmt.Sprintf("its lease expired after %s of silence", h.LockIdle)
	if len(before.Holder(envID).Sessions) > 0 {
		reason = "its MCP session ended"
	}
	if err := e.putLock(ctx, before, lk); err != nil {
		mu.Unlock()
		return err
	}
	env, err := e.deps.Store.Get(ctx, envID)
	if err != nil {
		mu.Unlock()
		return e.forget(ctx, &registry.Env{ID: envID, Project: project})
	}
	granted, err := e.releaseLocked(ctx, env, e.callerFor(envID), reason, log)
	mu.Unlock()
	if err != nil {
		return err
	}
	logf(log, "lock     %s lost its lock: %s", env.Slug, reason)
	e.notifyGranted(granted, "")
	return nil
}

// sessionAlive reports whether an MCP session's transport may still be open: it is attached to this daemon, or its
// process lives (a restarted daemon waits for that to be confirmed gone, NFR-3).
func (e *Engine) sessionAlive(ctx context.Context, s registry.LockSession) bool {
	e.lk.mu.Lock()
	n := e.lk.attached[s.ID]
	e.lk.mu.Unlock()
	if n > 0 {
		return true
	}
	if s.PID <= 0 {
		return false
	}
	alive, err := osproc.Alive(ctx, osproc.Identity{PID: s.PID, StartTime: s.StartTime})
	return alive || err != nil
}

// LockTick reconciles every lock with the machine (FR-6, NFR-3): it drops holders whose env is gone or parked
// (a crash between a park and the hand-off write), waiters whose env or worktree is gone, schedules the release of
// holders whose lease expired with no session left, and grants free slots. The daemon runs it on start and once a
// second.
func (e *Engine) LockTick(ctx context.Context) error {
	locks, err := e.deps.Store.ListLocks(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, l := range locks {
		if err := e.tickProject(ctx, l.Project); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) tickProject(ctx context.Context, project string) error {
	mu := e.projectMu(project)
	if !mu.TryLock() {
		return nil // a hand-off is in progress; the next tick looks again
	}
	lk, err := e.getLock(ctx, project)
	if err != nil {
		mu.Unlock()
		return err
	}
	before := lk.Clone()
	now := e.deps.Clock.Now()
	var expired []string
	lk.Holders = slices.DeleteFunc(lk.Holders, func(h registry.LockHolder) bool {
		env, err := e.deps.Store.Get(ctx, h.EnvID)
		if err != nil {
			return errors.Is(err, registry.ErrNotFound) || errors.Is(err, os.ErrNotExist)
		}
		return env.Parked() && !e.isResuming(h.EnvID)
	})
	for i := range lk.Holders {
		h := &lk.Holders[i]
		live := slices.DeleteFunc(slices.Clone(h.Sessions), func(s registry.LockSession) bool { return !e.sessionAlive(ctx, s) })
		if len(live) > 0 || (!h.LeaseExpires.IsZero() && now.Before(h.LeaseExpires)) {
			continue
		}
		expired = append(expired, h.EnvID)
	}
	lk.Queue = slices.DeleteFunc(lk.Queue, func(w registry.LockWaiter) bool {
		env, err := e.deps.Store.Get(ctx, w.EnvID)
		if err != nil {
			return errors.Is(err, registry.ErrNotFound) || errors.Is(err, os.ErrNotExist)
		}
		if _, err := os.Stat(env.Worktree); errors.Is(err, os.ErrNotExist) {
			return true
		}
		return false
	})
	lk.Lost = slices.DeleteFunc(lk.Lost, func(l registry.LockLoss) bool {
		_, err := e.deps.Store.Get(ctx, l.EnvID)
		return err != nil
	})
	granted := e.grantLocked(ctx, lk)
	err = e.putLock(ctx, before, lk)
	mu.Unlock()
	if err != nil {
		return err
	}
	e.notifyGranted(granted, "")
	for _, id := range expired {
		e.expireLater(project, id, "")
	}
	return nil
}

// lockView is env's lock object (FR-13).
func (e *Engine) lockView(ctx context.Context, env *registry.Env, lk *registry.Lock) *LockView {
	v := &LockView{State: LockNone}
	if lk == nil {
		return v
	}
	if l := lk.Loss(env.ID); l != nil {
		v.Lost = lossText(env, l)
	}
	if h, by := e.coveringHolder(ctx, lk, env); h != nil && (by.ID == env.ID || liveState(env.State)) {
		v.State, v.Holder = LockActive, h.Slug
		if !h.LeaseExpires.IsZero() {
			t := h.LeaseExpires
			v.ExpiresAt = &t
		}
		return v
	}
	if pos := lk.Position(env.ID); pos > 0 {
		v.State, v.Holder, v.Position = LockWaiting, holderSlugs(lk), pos
		return v
	}
	if env.Parked() {
		v.State, v.Holder = LockParked, holderSlugs(lk)
	}
	return v
}

func lossText(env *registry.Env, l *registry.LockLoss) string {
	s := fmt.Sprintf("env %s lost its lock: %s", env.Slug, l.Reason)
	if l.By != "" {
		s += "; " + l.By + " holds it now"
	}
	return s + "; call env_lock (or `spwn lock`) to get it back"
}

// CheckActive refuses work that needs the env's services when the env is parked (FR-6, FR-10: env_exec). The error
// names who holds the lock now.
func (e *Engine) CheckActive(ctx context.Context, target Target) error {
	env, err := e.lookup(ctx, target.ID, target.Worktree)
	if err != nil {
		return err
	}
	if !env.Parked() {
		return nil
	}
	return e.parkedError(ctx, env)
}

func (e *Engine) parkedError(ctx context.Context, env *registry.Env) error {
	lk, err := e.getLock(ctx, env.Project)
	if err != nil {
		return err
	}
	if l := lk.Loss(env.ID); l != nil {
		return &lockError{code: "lock_lost", is: ErrLockLost, msg: lossText(env, l)}
	}
	holder := holderSlugs(lk)
	if holder == "" {
		holder = "nobody"
	}
	return &lockError{code: "lock_lost", is: ErrLockLost,
		msg: fmt.Sprintf("env %s is parked; %s holds the lock; call env_lock (or `spwn lock`) to get it back", env.Slug, holder)}
}

// LockStatus reports a repo's lock: holders with their lease, the queue in order and the parked envs (FR-13).
func (e *Engine) LockStatus(ctx context.Context, project string, spec *config.Spec) (*LockStatusView, error) {
	lk, err := e.getLock(ctx, project)
	if err != nil {
		return nil, err
	}
	v := &LockStatusView{Project: project, Active: lk.Active, Holders: []LockHolderView{}, Queue: []LockWaiterView{},
		Parked: []LockParkedView{}, Lost: lk.Lost}
	if spec != nil {
		v.Active = spec.Limits.Active
	}
	all, err := e.deps.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]*registry.Env{}
	for _, x := range all {
		byID[x.ID] = x
	}
	for _, h := range lk.Holders {
		hv := LockHolderView{Env: h.EnvID, Slug: h.Slug, Since: h.Since, LastActive: h.LastActive, HeldBy: "cli"}
		if x := byID[h.EnvID]; x != nil {
			hv.State = string(x.State)
		}
		for _, s := range h.Sessions {
			hv.Sessions = append(hv.Sessions, s.ID)
		}
		switch {
		case len(h.Sessions) > 0 && !h.LeaseExpires.IsZero():
			hv.HeldBy = "cli+mcp"
		case len(h.Sessions) > 0:
			hv.HeldBy = "mcp"
		}
		if !h.LeaseExpires.IsZero() {
			t := h.LeaseExpires
			hv.ExpiresAt = &t
		}
		v.Holders = append(v.Holders, hv)
	}
	for i, w := range lk.Queue {
		v.Queue = append(v.Queue, LockWaiterView{Env: w.EnvID, Slug: w.Slug, Position: i + 1, RequestedAt: w.RequestedAt, Failed: w.Failed})
	}
	live := 0
	for _, x := range all {
		if x.Project != project || isBuildEnv(x) {
			continue
		}
		if x.Parked() && lk.Position(x.ID) == 0 {
			v.Parked = append(v.Parked, LockParkedView{Env: x.ID, Slug: x.Slug, Since: x.UpdatedAt})
		}
		if liveState(x.State) {
			if h, by := e.coveringHolder(ctx, lk, x); h == nil || by.ID == x.ID {
				live++
			}
		}
	}
	if v.Active > 0 && live > v.Active {
		v.Over = live - v.Active
	}
	sort.Slice(v.Parked, func(i, j int) bool { return v.Parked[i].Slug < v.Parked[j].Slug })
	return v, nil
}

// gateUp is up's step into the env lock (FR-8): with a slot it returns at once; without one the env, already
// allocated and created, is parked before provisioning, and up either returns (NoWait) or waits for the grant and
// carries on from there.
func (e *Engine) gateUp(ctx context.Context, s *Session, req LockRequest, caller Caller) error {
	env := s.Env()
	// A waiter is registered even with NoWait, so a grant that lands before the env is parked wakes this call
	// instead of starting a resume that would race it.
	active, w, lk, err := e.acquire(ctx, &env, s.spec, req.Session, caller, true, true)
	if err != nil {
		return &StepError{Step: "lock", Err: err}
	}
	if active {
		return nil
	}
	s.parkAtGate(ctx)
	logf(s.log, "waiting: slot held by %s, position %d of %d", holderDesc(lk, e.deps.Clock.Now()), lk.Position(env.ID), len(lk.Queue))
	if req.NoWait {
		if e.dropWaiter(env.ID, w) == "granted" {
			s.claim(ctx)
			logf(s.log, "granted: %s gets the lock", env.Slug)
			return nil
		}
		logf(s.log, "parked   %s until it gets the lock (`spwn lock` waits for it)", env.Slug)
		return nil
	}
	if err := e.waitGrant(ctx, &env, w, req.Timeout); err != nil {
		if ctx.Err() == nil {
			s.mu.Lock()
			s.parked = true
			s.mu.Unlock()
		}
		return err
	}
	s.claim(ctx)
	logf(s.log, "granted: %s gets the lock", env.Slug)
	return nil
}

// parkAtGate leaves the session's env parked and ownerless.
func (s *Session) parkAtGate(ctx context.Context) {
	s.mu.Lock()
	s.env.State = registry.StateStopped
	s.env.StoppedReason = registry.StoppedLock
	s.env.Owner = nil
	s.parked = true
	s.mu.Unlock()
	if err := s.persist(ctx, true); err != nil {
		logf(s.log, "warning: writing env record: %v", err)
	}
}

// claim takes a granted env back from parked to creating, owned by this process.
func (s *Session) claim(ctx context.Context) {
	self := s.e.deps.Self
	s.mu.Lock()
	s.env.State = registry.StateCreating
	s.env.StoppedReason = ""
	s.env.Owner = &self
	s.parked = false
	s.mu.Unlock()
	if err := s.persist(ctx, false); err != nil {
		logf(s.log, "warning: writing env record: %v", err)
	}
}
