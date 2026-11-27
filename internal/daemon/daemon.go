package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/doctor"
	"github.com/spwn-gg/envs/internal/drivers"
	composedrv "github.com/spwn-gg/envs/internal/drivers/compose"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/engine"
	"github.com/spwn-gg/envs/internal/job"
	"github.com/spwn-gg/envs/internal/logrotate"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/ports"
	"github.com/spwn-gg/envs/internal/proxy"
	"github.com/spwn-gg/envs/internal/registry"
)

// DefaultIdleTimeout is how long a daemon with no live envs and no jobs waits before exiting (PRD 007 FR-3).
const DefaultIdleTimeout = 10 * time.Minute

// ErrRunning means another daemon holds the lock.
var ErrRunning = errors.New("a spwn daemon is already running")

// Options configures Serve.
type Options struct {
	Dirs paths.Dirs
	User paths.UserConfig
	// IdleTimeout defaults to DefaultIdleTimeout.
	IdleTimeout time.Duration
	// Log receives the daemon's own lines (adoption, proxy, shutdown); job output goes to clients only.
	Log io.Writer
	// Version is this binary's fingerprint (api.BinaryVersion).
	Version string
	// Runtime overrides the container CLI (tests); nil uses docker.
	Runtime drivers.Runtime
}

type daemon struct {
	opts    Options
	eng     *engine.Engine
	store   *registry.FileStore
	jobs    *job.Table
	started time.Time
	self    registry.Process

	proxyMu     sync.Mutex
	proxyStatus string
	proxyUp     bool
	prx         *proxy.Server

	routesMu    sync.Mutex
	conflicts   map[string]bool // host conflicts already logged
	routesStamp time.Time       // envs directory modification time at the last rebuild
	routesBuilt bool
	rebuilds    int // route table rebuilds, for tests

	stop     chan string // "" for shutdown, a binary path for re-exec
	stopOnce sync.Once
	// quit closes when the daemon stops, ending held MCP session streams without releasing their locks: the next
	// daemon keeps them while their processes live (PRD 013 NFR-3).
	quit chan struct{}
	// sessions counts open MCP session streams; an open one keeps the daemon from idling out.
	sessions atomic.Int64

	touchMu sync.Mutex
	touched map[string]time.Time // env slug → last proxy-request lease renewal
}

// LockTickInterval is how often the daemon expires leases and grants free slots of the env lock (PRD 013 FR-6).
const LockTickInterval = time.Second

// Serve runs the daemon until ctx is done, it is idle, or a client asks it to stop or re-exec (PRD 007).
func Serve(ctx context.Context, opts Options) error {
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = DefaultIdleTimeout
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if err := os.MkdirAll(opts.Dirs.State, 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(opts.Dirs.State, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return ErrRunning
	}

	self := registry.Process{PID: os.Getpid()}
	if st, err := osproc.StartTimeOf(self.PID); err == nil {
		self.StartTime = st
	}
	store := registry.Open(opts.Dirs.State)
	eng := engine.New(engine.Deps{
		Store: store, PortRange: ports.Range{Low: opts.User.PortLow, High: opts.User.PortHigh}, Self: self,
		ProxyListen: opts.User.ProxyListen, DataRoot: opts.Dirs.DataRoot, Runtime: opts.Runtime,
		NetworkPool: opts.User.NetworkPool, Daemon: true,
	})
	d := &daemon{opts: opts, eng: eng, store: store, jobs: job.NewTable(), started: time.Now(), self: self,
		stop: make(chan string, 1), quit: make(chan struct{}), touched: map[string]time.Time{}}

	ln, err := listen(opts.Dirs.Socket)
	if err != nil {
		return err
	}
	defer os.Remove(opts.Dirs.Socket)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	eng.SetJobRunner(d.jobRunner(runCtx))
	d.startProxy(runCtx)
	// daemon.log is this process's stderr, opened in append mode by the client that started it.
	go logrotate.Loop(runCtx, logrotate.DefaultInterval, logrotate.DefaultMax, func() []string {
		return []string{filepath.Join(opts.Dirs.State, "daemon.log")}
	})

	logf(opts.Log, "daemon %d started (version %s), socket %s", self.PID, opts.Version, opts.Dirs.Socket)
	if err := eng.AdoptOrphans(runCtx, engine.Caller{Environ: os.Environ()}, opts.Log); err != nil {
		logf(opts.Log, "adoption: %v", err)
	}
	// The env lock is rebuilt from the registry: holders and queue as recorded, leases with their expiry, and
	// anything a crash left half handed over is reconciled on the first tick (PRD 013 NFR-3).
	go d.lockLoop(runCtx)

	srv := &http.Server{Handler: d.mux(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	go d.idle(runCtx)

	var reexec string
	select {
	case <-ctx.Done():
	case reexec = <-d.stop:
	}
	logf(opts.Log, "daemon %d stopping", self.PID)
	close(d.quit)
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = srv.Shutdown(sctx)
	scancel()
	cancel() // stops the proxy and the route refresher
	eng.DetachAll()
	_ = os.Remove(opts.Dirs.Socket)
	if reexec != "" {
		// Re-execute as the client's binary; the lock is released by close-on-exec and the new process adopts
		// every env (PRD 007 FR-6).
		logf(opts.Log, "daemon %d re-executing %s", self.PID, reexec)
		lock.Close()
		return syscall.Exec(reexec, []string{reexec, "daemon"}, os.Environ())
	}
	return nil
}

// listen opens the socket in a 0700 directory and makes it 0600 (PRD 007 FR-2). We hold the daemon lock, so an
// existing socket file is stale.
func listen(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(dir); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
			return nil, fmt.Errorf("socket directory %s belongs to another user", dir)
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func (d *daemon) startProxy(ctx context.Context) {
	addr := "127.0.0.1:" + strconv.Itoa(d.opts.User.ProxyListen)
	d.prx = proxy.New(proxy.Options{Addr: addr, OnRequest: func(rt proxy.Route) { d.touchBySlug(rt.Env) }})
	d.setProxy(addr, true)
	go func() {
		err := d.prx.ListenAndServe(ctx)
		if err != nil && ctx.Err() == nil {
			// The daemon keeps running without the proxy (PRD 008 FR-8).
			reason := err.Error()
			if errors.Is(err, proxy.ErrAddrInUse) {
				reason = addr + " in use"
			}
			d.setProxy("unavailable: "+reason, false)
			logf(d.opts.Log, "proxy unavailable: %v", err)
		}
	}()
	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			d.refreshRoutes(ctx, false)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// refreshRoutes rebuilds the proxy's route table from the registry: always after a job (force), and on the ticker
// only when the registry's envs directory changed. Every record write renames a file into that directory, so its
// modification time moves; that one stat replaces reading every record twice a second. Envs brought up with
// --foreground write the registry without the daemon, which is why the ticker stays. A host conflict is logged once,
// when it appears.
func (d *daemon) refreshRoutes(ctx context.Context, force bool) {
	d.routesMu.Lock()
	defer d.routesMu.Unlock()
	fi, err := os.Stat(filepath.Join(d.opts.Dirs.State, "envs"))
	var stamp time.Time
	if err == nil {
		stamp = fi.ModTime()
	}
	// On a filesystem with coarse timestamps, a write in the same tick as the last rebuild keeps the same time, so a
	// recent stamp is never trusted.
	recent := time.Since(stamp) < 2*time.Second
	if !force && !recent && d.routesBuilt && stamp.Equal(d.routesStamp) {
		return
	}
	d.routesStamp, d.routesBuilt = stamp, true
	d.rebuilds++
	seen := map[string]bool{}
	for _, c := range d.prx.SetRoutes(d.eng.Routes(ctx)) {
		key := c.Host + " " + c.Env
		seen[key] = true
		if !d.conflicts[key] {
			logf(d.opts.Log, "proxy: host %s of env %s is taken by another env", c.Host, c.Env)
		}
	}
	d.conflicts = seen
}

func (d *daemon) setProxy(status string, up bool) {
	d.proxyMu.Lock()
	d.proxyStatus, d.proxyUp = status, up
	d.proxyMu.Unlock()
}

// idle exits the daemon after IdleTimeout with no supervised env and no job (PRD 007 FR-3).
func (d *daemon) idle(ctx context.Context) {
	last := time.Now()
	check := d.opts.IdleTimeout / 10
	if check > 5*time.Second {
		check = 5 * time.Second
	}
	if check < 50*time.Millisecond {
		check = 50 * time.Millisecond
	}
	t := time.NewTicker(check)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if len(d.eng.Supervised()) > 0 || d.jobs.Active() > 0 || d.sessions.Load() > 0 {
			last = time.Now()
			continue
		}
		if time.Since(last) >= d.opts.IdleTimeout {
			logf(d.opts.Log, "idle for %s; exiting", d.opts.IdleTimeout)
			d.requestStop("")
			return
		}
	}
}

func (d *daemon) requestStop(reexec string) {
	d.stopOnce.Do(func() { d.stop <- reexec })
}

func (d *daemon) status() api.DaemonStatus {
	st := api.DaemonStatus{PID: d.self.PID, Version: d.opts.Version, Started: d.started, Jobs: d.jobs.Active()}
	for _, env := range d.eng.Supervised() {
		st.Envs = append(st.Envs, env.Slug)
	}
	d.proxyMu.Lock()
	st.Proxy, st.ProxyServing = d.proxyStatus, d.proxyUp
	d.proxyMu.Unlock()
	return st
}

func (d *daemon) mux() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, d.status()) })
	m.HandleFunc("GET /v1/routes", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, d.prx.Routes()) })
	m.HandleFunc("GET /v1/jobs", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, d.jobs.List()) })
	m.HandleFunc("POST /v1/jobs", d.handleStart)
	m.HandleFunc("GET /v1/jobs/{id}/events", func(w http.ResponseWriter, r *http.Request) { d.stream(w, r, r.PathValue("id")) })
	m.HandleFunc("POST /v1/jobs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		if err := d.jobs.Cancel(r.PathValue("id")); err != nil {
			writeError(w, http.StatusNotFound, api.CodeNotFound, err.Error())
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	m.HandleFunc("POST /v1/sessions", d.handleSession)
	m.HandleFunc("POST /v1/touch", func(w http.ResponseWriter, r *http.Request) {
		var t api.Target
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
			writeError(w, http.StatusBadRequest, api.CodeUsage, "bad request: "+err.Error())
			return
		}
		if env, err := d.lookup(r.Context(), t); err == nil {
			d.eng.TouchLock(r.Context(), env.ID)
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	m.HandleFunc("POST /v1/shutdown", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]bool{"ok": true})
		go d.requestStop("")
	})
	m.HandleFunc("POST /v1/reexec", func(w http.ResponseWriter, r *http.Request) {
		var a api.ReexecArgs
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil || !filepath.IsAbs(a.Binary) {
			writeError(w, http.StatusBadRequest, api.CodeUsage, "reexec needs an absolute binary path")
			return
		}
		if fi, err := os.Stat(a.Binary); err != nil || fi.IsDir() {
			writeError(w, http.StatusBadRequest, api.CodeUsage, "no such binary: "+a.Binary)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
		go d.requestStop(a.Binary)
	})
	return m
}

// handleSession holds an MCP server's session open for as long as its stdio transport is (PRD 013 FR-6): when the
// stream closes, the locks only that session held are released. A daemon that stops leaves them for the next one.
func (d *daemon) handleSession(w http.ResponseWriter, r *http.Request) {
	var s api.Session
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil || s.ID == "" {
		writeError(w, http.StatusBadRequest, api.CodeUsage, "a session needs an id")
		return
	}
	d.sessions.Add(1)
	defer d.sessions.Add(-1)
	d.eng.AttachSession(s.ID)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	select {
	case <-r.Context().Done():
		d.eng.EndSession(context.WithoutCancel(r.Context()), s.ID)
	case <-d.quit:
	}
}

// lockLoop runs the env lock's reconciliation now and every LockTickInterval.
func (d *daemon) lockLoop(ctx context.Context) {
	t := time.NewTicker(LockTickInterval)
	defer t.Stop()
	for {
		if err := d.eng.LockTick(ctx); err != nil && ctx.Err() == nil {
			logf(d.opts.Log, "env lock: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// jobRunner runs the engine's own lock work (resumes, releases) as jobs, serialized with clients' jobs on the
// same env and visible in `spwn job list`.
func (d *daemon) jobRunner(ctx context.Context) engine.JobRunner {
	return func(verb, envID string, fn engine.JobFunc) func(context.Context) error {
		var mu sync.Mutex
		var ferr error
		id, err := d.jobs.Start(ctx, verb, envID, func(jctx context.Context, log func(string)) (any, error) {
			e := fn(jctx, lineWriter(log))
			d.refreshRoutes(context.WithoutCancel(jctx), true)
			mu.Lock()
			ferr = e
			mu.Unlock()
			return nil, e
		})
		return func(wctx context.Context) error {
			if err != nil {
				return err
			}
			if err := d.jobs.Wait(wctx, id); err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			return ferr
		}
	}
}

// touchBySlug renews the lease of the env a proxy request reached, at most once a second per env (PRD 013 FR-6).
func (d *daemon) touchBySlug(slug string) {
	d.touchMu.Lock()
	if time.Since(d.touched[slug]) < time.Second {
		d.touchMu.Unlock()
		return
	}
	d.touched[slug] = time.Now()
	d.touchMu.Unlock()
	go d.eng.TouchLock(context.Background(), slug)
}

func (d *daemon) handleStart(w http.ResponseWriter, r *http.Request) {
	var req api.Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, api.CodeUsage, "bad request: "+err.Error())
		return
	}
	fn, key, err := d.jobFor(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, api.CodeUsage, err.Error())
		return
	}
	run := func(ctx context.Context, log func(string)) (any, error) {
		res, err := fn(ctx, log)
		d.refreshRoutes(context.WithoutCancel(ctx), true)
		return res, err
	}
	// Jobs outlive the request that started them; only the daemon's own lifetime bounds them.
	id, err := d.jobs.Start(context.WithoutCancel(r.Context()), req.Verb, key, run)
	if err != nil {
		writeError(w, http.StatusInternalServerError, api.CodeInternal, err.Error())
		return
	}
	if r.URL.Query().Get("detach") == "1" {
		writeJSON(w, api.Response{JobID: id})
		return
	}
	d.stream(w, r, id)
}

// stream writes a job's events as JSON lines, starting with a "started" event naming the job.
func (d *daemon) stream(w http.ResponseWriter, r *http.Request, id string) {
	ch, err := d.jobs.Subscribe(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, api.CodeNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	flusher, _ := w.(http.Flusher)
	_ = enc.Encode(api.JobEvent{JobID: id, Kind: api.JobStarted, Time: time.Now()})
	if flusher != nil {
		flusher.Flush()
	}
	for ev := range ch {
		if err := enc.Encode(ev); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// jobFor turns a request into a job function and the key that serializes it with other jobs on the same env.
func (d *daemon) jobFor(ctx context.Context, req api.Request) (job.Func, string, error) {
	caller := engine.Caller{Environ: req.Environ, Cwd: req.Cwd}
	// recorded is the profile selection the env for t was brought up with (PRD 014 FR-20).
	recorded := func(t api.Target) []string {
		if env, err := d.lookup(ctx, t); err == nil {
			return env.Profiles
		}
		return nil
	}
	loadSpecWith := func(path string, profiles []string) (*config.Spec, error) {
		if path == "" {
			return nil, nil
		}
		spec, diags, err := config.Load(ctx, path, config.LoadOptions{Profiles: profiles, LocalOverrides: true, Environ: req.Environ})
		if err != nil {
			return nil, err
		}
		if config.HasErrors(diags) || spec == nil {
			return nil, fmt.Errorf("%s has errors; run `spwn check`", path)
		}
		return spec, nil
	}
	key := func(t api.Target) string {
		if env, err := d.lookup(ctx, t); err == nil {
			return env.ID
		}
		return "wt:" + t.Worktree + t.ID
	}
	switch req.Verb {
	case api.VerbUp:
		var a api.UpArgs
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, "", err
		}
		profiles := a.Profiles
		if len(profiles) == 0 && a.Spec != "" {
			profiles = recorded(api.Target{Worktree: filepath.Dir(a.Spec)})
		}
		spec, err := loadSpecWith(a.Spec, profiles)
		if err != nil {
			return nil, "", err
		}
		timeout, err := parseTimeout(a.Timeout)
		if err != nil {
			return nil, "", err
		}
		return func(ctx context.Context, log func(string)) (any, error) {
			sess, err := d.eng.Up(ctx, engine.UpOptions{Caller: caller, Spec: spec, Profiles: profiles, Log: lineWriter(log),
				Lock: &engine.LockRequest{NoWait: a.NoWait, Timeout: timeout}})
			if err != nil {
				return nil, err
			}
			if !sess.Parked() {
				d.eng.Keep(sess)
			}
			return d.eng.Status(ctx, sess.Env().ID, "", spec)
		}, key(api.Target{Worktree: spec.Root}), nil
	case api.VerbFork:
		var a api.ForkArgs
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, "", err
		}
		spec, err := loadSpecWith(a.Spec, recorded(a.Target))
		if err != nil {
			return nil, "", err
		}
		return func(ctx context.Context, log func(string)) (any, error) {
			d.touch(ctx, a.Target)
			sess, res, err := d.eng.Fork(ctx, engine.ForkOptions{Caller: caller, Spec: spec, Label: a.Label, Worktree: a.Mode,
				Parent: engine.Target{ID: a.ID, Worktree: a.Target.Worktree}, Log: lineWriter(log)})
			if err != nil {
				return nil, err
			}
			if sess != nil { // nil: a fork of a parked env is created parked (PRD 013 FR-10)
				d.eng.Keep(sess)
			}
			return res, nil
		}, key(a.Target), nil
	case api.VerbReset:
		var a api.ResetArgs
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, "", err
		}
		spec, err := loadSpecWith(a.Spec, recorded(a.Target))
		if err != nil {
			return nil, "", err
		}
		return func(ctx context.Context, log func(string)) (any, error) {
			d.touch(ctx, a.Target)
			sess, err := d.eng.Reset(ctx, engine.ResetOptions{Caller: caller, Spec: spec, To: a.To,
				Target: engine.Target{ID: a.ID, Worktree: a.Target.Worktree}, Log: lineWriter(log)})
			if err != nil {
				return nil, err
			}
			if sess == nil { // a parked env's reset acts on data only (PRD 013 FR-10)
				return d.eng.Status(ctx, a.ID, a.Target.Worktree, spec)
			}
			d.eng.Keep(sess)
			return d.eng.Status(ctx, sess.Env().ID, "", spec)
		}, key(a.Target), nil
	case api.VerbSnapshot:
		var a api.SnapshotArgs
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, "", err
		}
		spec, err := loadSpecWith(a.Spec, recorded(a.Target))
		if err != nil {
			return nil, "", err
		}
		return func(ctx context.Context, log func(string)) (any, error) {
			d.touch(ctx, a.Target)
			return d.eng.Save(ctx, engine.SaveOptions{Caller: caller, Spec: spec, Name: a.Name,
				Target: engine.Target{ID: a.ID, Worktree: a.Target.Worktree}, Log: lineWriter(log)})
		}, key(a.Target), nil
	case api.VerbDown:
		var a api.DownArgs
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, "", err
		}
		spec, _ := loadSpecWith(a.Spec, recorded(a.Target)) // a spec that no longer loads only skips teardown hooks
		return func(ctx context.Context, log func(string)) (any, error) {
			err := d.eng.Down(ctx, engine.DownOptions{Caller: caller, ID: a.ID, Worktree: a.Target.Worktree, Spec: spec,
				Force: a.Force, RemoveWorktree: a.RemoveWorktree, Log: lineWriter(log)})
			if err != nil {
				return nil, err
			}
			return map[string]bool{"ok": true}, nil
		}, key(a.Target), nil
	case api.VerbLock:
		var a api.LockArgs
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, "", err
		}
		spec, err := loadSpecWith(a.Spec, recorded(a.Target))
		if err != nil {
			return nil, "", err
		}
		timeout, err := parseTimeout(a.Timeout)
		if err != nil {
			return nil, "", err
		}
		var sess *registry.LockSession
		if a.Session != nil {
			sess = &registry.LockSession{ID: a.Session.ID, PID: a.Session.PID, StartTime: a.Session.StartTime}
		}
		// Waiting for a slot must not hold up other jobs on the env (down leaves the queue, FR-10), so lock jobs
		// have their own key; the resume they lead to runs as a job on the env.
		return func(ctx context.Context, log func(string)) (any, error) {
			return d.eng.Lock(ctx, engine.LockOptions{Caller: caller, Spec: spec, Session: sess, Wait: !a.NoWait,
				Timeout: timeout, Target: engine.Target{ID: a.ID, Worktree: a.Target.Worktree}, Log: lineWriter(log)})
		}, "lock:" + key(a.Target), nil
	case api.VerbUnlock:
		var a api.UnlockArgs
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, "", err
		}
		return func(ctx context.Context, log func(string)) (any, error) {
			return d.eng.Unlock(ctx, engine.UnlockOptions{Caller: caller, KeepRunning: a.KeepRunning, Force: a.Force,
				Target: engine.Target{ID: a.ID, Worktree: a.Target.Worktree}, Log: lineWriter(log)})
		}, key(a.Target), nil
	case api.VerbDoctorFix:
		var a api.DoctorFixArgs
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, "", err
		}
		return func(ctx context.Context, log func(string)) (any, error) {
			opts := d.doctorOptions(caller, lineWriter(log))
			fixed, after, err := doctor.Fix(ctx, opts, doctor.FixOptions{Destructive: a.Destructive})
			if err != nil && ctx.Err() != nil {
				return nil, err
			}
			if err != nil {
				// Failed fixes stay in after; report them and keep the rest of the result.
				log("doctor: " + err.Error())
			}
			return map[string]any{"fixed": fixed, "after": after}, nil
		}, "doctor", nil
	}
	return nil, "", fmt.Errorf("unknown verb %q", req.Verb)
}

// touch renews the lease of the env lock the target uses: any verb on an env is activity (PRD 013 FR-6).
func (d *daemon) touch(ctx context.Context, t api.Target) {
	if env, err := d.lookup(ctx, t); err == nil {
		d.eng.TouchLock(ctx, env.ID)
	}
}

// parseTimeout reads a Go duration; empty is the default.
func parseTimeout(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("timeout %q: want a positive duration such as 10m", s)
	}
	return d, nil
}

func (d *daemon) lookup(ctx context.Context, t api.Target) (*registry.Env, error) {
	if t.ID != "" {
		if env, err := d.store.Get(ctx, t.ID); err == nil {
			return env, nil
		}
		all, err := d.store.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, env := range all {
			if env.Slug == t.ID {
				return env, nil
			}
		}
		return nil, engine.ErrNoEnv
	}
	id, err := d.store.ByWorktree(ctx, t.Worktree)
	if err != nil || id == "" {
		return nil, engine.ErrNoEnv
	}
	return d.store.Get(ctx, id)
}

// doctorOptions wires doctor to this daemon: its engine adopts and brings down, and it is the daemon that answers.
func (d *daemon) doctorOptions(caller engine.Caller, log io.Writer) doctor.Options {
	return doctor.Options{
		Dirs: d.opts.Dirs, Store: d.store, Containers: container.New(runtimeOr(d.opts.Runtime)),
		Compose: composedrv.New(runtimeOr(d.opts.Runtime)), CLIEnv: caller.Environ,
		Engine:      doctorEngine{eng: d.eng, caller: caller, log: log},
		DaemonAlive: func(context.Context) bool { return true },
		ProxyAddr:   "127.0.0.1:" + strconv.Itoa(d.opts.User.ProxyListen),
	}
}

func runtimeOr(rt drivers.Runtime) drivers.Runtime {
	if rt == nil {
		return drivers.DockerCLI{}
	}
	return rt
}

type doctorEngine struct {
	eng    *engine.Engine
	caller engine.Caller
	log    io.Writer
}

func (de doctorEngine) Adopt(ctx context.Context, envID string) error {
	return de.eng.Adopt(ctx, envID, de.caller, de.log)
}

func (de doctorEngine) Park(ctx context.Context, envID string) error {
	return de.eng.Park(ctx, envID, de.caller, de.log)
}

func (de doctorEngine) BringDown(ctx context.Context, envID string) error {
	return de.eng.Down(ctx, engine.DownOptions{Caller: de.caller, ID: envID, Force: true, Log: de.log})
}

// lineWriter turns writes into job log lines, synchronously.
func lineWriter(log func(string)) io.Writer { return &lines{log: log} }

type lines struct {
	mu  sync.Mutex
	log func(string)
	buf []byte
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := strings.IndexByte(string(l.buf), '\n')
		if i < 0 {
			return len(p), nil
		}
		l.log(string(l.buf[:i]))
		l.buf = l.buf[i+1:]
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.Response{Error: &api.Error{Code: code, Message: msg}})
}

func logf(w io.Writer, format string, args ...any) {
	fmt.Fprintf(w, time.Now().Format(time.RFC3339)+" "+format+"\n", args...)
}
