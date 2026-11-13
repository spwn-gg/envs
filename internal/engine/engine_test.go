package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/doctor"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/drivers/drivertest"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/ports"
	"github.com/spwn-gg/envs/internal/registry"
)

// The test binary doubles as the service under test: with SPWN_ENGINE_HELPER set it becomes a tiny server.
func TestMain(m *testing.M) {
	if mode := os.Getenv("SPWN_ENGINE_HELPER"); mode != "" {
		runHelper(mode)
		return
	}
	os.Exit(m.Run())
}

func runHelper(mode string) {
	if f := os.Getenv("HELPER_STARTLOG"); f != "" {
		fh, _ := os.OpenFile(f, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		fmt.Fprintf(fh, "%d %s\n", time.Now().UnixNano(), os.Getenv("HELPER_NAME"))
		fh.Close()
	}
	if d := os.Getenv("HELPER_DELAY"); d != "" {
		dur, _ := time.ParseDuration(d)
		time.Sleep(dur)
	}
	switch mode {
	case "serve":
		port := os.Getenv(firstNonEmpty(os.Getenv("HELPER_PORTVAR"), "PORT"))
		fmt.Println("listening on", port)
		http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "%s %s", os.Getenv("SPWN_ENV_SLUG"), os.Getenv("SECRET_TOKEN"))
		})
		_ = http.ListenAndServe("127.0.0.1:"+port, nil)
		os.Exit(3)
	case "exit":
		code, _ := strconv.Atoi(os.Getenv("HELPER_CODE"))
		fmt.Println("exiting", code)
		os.Exit(code)
	case "sleep":
		fmt.Println("sleeping")
		if f := os.Getenv("HELPER_STOPLOG"); f != "" {
			// Record the stop order: append the name on SIGTERM, then exit.
			sig := make(chan os.Signal, 1)
			signal.Notify(sig, syscall.SIGTERM)
			<-sig
			fh, _ := os.OpenFile(f, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			fmt.Fprintf(fh, "%d %s\n", time.Now().UnixNano(), os.Getenv("HELPER_NAME"))
			fh.Close()
			os.Exit(0)
		}
		time.Sleep(time.Hour)
	case "writer":
		// Writes an increasing counter to each file in HELPER_FILES, in order, every 2ms; each write is atomic.
		files := strings.Split(os.Getenv("HELPER_FILES"), ",")
		fmt.Println("writing")
		for n := 1; ; n++ {
			for _, f := range files {
				tmp := f + ".tmp"
				_ = os.WriteFile(tmp, []byte(strconv.Itoa(n)), 0o644)
				_ = os.Rename(tmp, f)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	os.Exit(0)
}

var helperBin = strconv.Quote(os.Args[0])

func newTestEngine(t *testing.T, stateDir string) *Engine {
	t.Helper()
	self := registry.Process{PID: os.Getpid()}
	if st, err := osproc.StartTimeOf(self.PID); err == nil {
		self.StartTime = st
	}
	return New(Deps{
		Store:     registry.Open(stateDir),
		PortRange: ports.Range{Low: 46000, High: 46999},
		Self:      self,
		DataRoot:  filepath.Join(stateDir, "data"),
		// Unit tests never reach a real container runtime (CLAUDE.md).
		Runtime: drivertest.New(),
	})
}

// testSpec returns a spec with every default the parser would apply.
func testSpec(root string) *config.Spec {
	return &config.Spec{
		File: filepath.Join(root, "spwn.toml"), Root: root, Version: 1, Name: "t",
		Shell:     []string{"sh", "-c"},
		Proxy:     config.Proxy{Enabled: true, Domain: "localhost", Host: "{{ route }}.{{ env.slug }}.{{ domain }}", Listen: 8642},
		Hooks:     map[config.HookPoint][]config.Hook{},
		Services:  map[string]*config.Service{},
		Secrets:   map[string]*config.Secret{},
		EnvFile:   config.EnvFile{Path: ".spwn/env", Format: "dotenv"},
		Volumes:   map[string]*config.Volume{},
		Snapshots: map[string]*config.Snapshot{},
		Limits:    config.Limits{MaxEnvs: 8},
		Agent:     config.Agent{MaxForks: 4},
	}
}

// addPort declares a port owned by service (which may not exist yet; addContainer fills in the container port).
func addPort(s *config.Spec, service, name string, proto config.Protocol) {
	p := config.Port{Name: name, Service: service, Env: strings.ToUpper(name) + "_PORT", Offset: len(s.Ports), Protocol: proto}
	if proto == config.ProtocolHTTP {
		p.Route = name
	}
	s.Ports = append(s.Ports, p)
}

func addService(s *config.Spec, name, mode string, env map[string]string) *config.Service {
	e := map[string]string{"SPWN_ENGINE_HELPER": mode, "HELPER_NAME": name}
	for k, v := range env {
		e[k] = v
	}
	svc := &config.Service{
		Name: name, Driver: config.DriverProcess, Restart: config.RestartOnFailure, PortMap: map[int]string{},
		Run: helperBin, WorkingDir: "{{ worktree.path }}", StopSignal: "SIGTERM", StopGracePeriod: 5 * time.Second, Environment: e,
	}
	s.Services[name] = svc
	return svc
}

func addHook(s *config.Spec, point config.HookPoint, name, run string) *config.Hook {
	h := config.Hook{Point: point, Name: name, Run: run, WorkingDir: "{{ worktree.path }}", Timeout: time.Minute, OnFail: config.OnFailAbort}
	s.Hooks[point] = append(s.Hooks[point], h)
	return &s.Hooks[point][len(s.Hooks[point])-1]
}

// addSecret declares a secret read from the caller's variable from.
func addSecret(s *config.Spec, name, from string) {
	s.Secrets[name] = &config.Secret{Name: name, Environment: from, Required: true}
}

func healthcheck(r config.Healthcheck) *config.Healthcheck {
	if r.Timeout == 0 {
		r.Timeout = 10 * time.Second
	}
	if r.Interval == 0 {
		r.Interval = 50 * time.Millisecond
	}
	return &r
}

func caller(root string, extra ...string) Caller {
	return Caller{Environ: append(os.Environ(), extra...), Cwd: root}
}

func httpGet(t *testing.T, port int) string {
	t.Helper()
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/")
	if err != nil {
		t.Fatalf("GET :%d: %v", port, err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(resp.Body)
	return b.String()
}

func portFree(port int) bool {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

// assertGone checks the invariants every teardown must leave: no record, no index, no live group, ports free.
func assertGone(t *testing.T, e *Engine, env registry.Env) {
	t.Helper()
	ctx := context.Background()
	if got, _ := e.deps.Store.Get(ctx, env.ID); got != nil {
		t.Errorf("record %s still present", env.ID)
	}
	if id, _ := e.deps.Store.ByWorktree(ctx, env.Worktree); id != "" {
		t.Errorf("worktree index still points at %s", id)
	}
	for name, rec := range env.Services {
		if rec.PGID > 0 && osproc.GroupAlive(rec.PGID) {
			t.Errorf("service %s group %d still alive", name, rec.PGID)
		}
	}
	for name, p := range env.Ports {
		if !portFree(p) {
			t.Errorf("port %s (%d) still bound", name, p)
		}
	}
	assertDoctorClean(t, e)
}

// assertDoctorClean uses doctor.Check as the teardown oracle (PRD 009): nothing leaked that no record accounts
// for: no container or network, data root, staging directory, fork point, index entry or frozen service.
func assertDoctorClean(t *testing.T, e *Engine) {
	t.Helper()
	state := filepath.Dir(e.deps.DataRoot)
	rep, err := doctor.Check(context.Background(), doctor.Options{
		Dirs:  paths.Dirs{State: state, DataRoot: e.deps.DataRoot, WorktreeRoot: filepath.Join(state, "worktrees")},
		Store: e.deps.Store, Containers: container.New(e.deps.Runtime),
	})
	if err != nil {
		t.Fatalf("doctor check: %v", err)
	}
	for _, f := range rep.Findings {
		if f.Severity != doctor.SeverityInfo {
			t.Errorf("doctor after teardown: %s %s: %s", f.Kind, f.Slug, f.Message)
		}
	}
}

func TestUpServeStatusDown(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := testSpec(root)
	addPort(spec, "web", "web", config.ProtocolHTTP)
	addPort(spec, "", "pg", config.ProtocolTCP)
	web := addService(spec, "web", "serve", map[string]string{"HELPER_PORTVAR": "WEB_PORT", "SECRET_TOKEN": "{{ secrets.TOKEN }}"})
	web.Secrets = []string{"TOKEN"}
	web.Healthcheck = healthcheck(config.Healthcheck{HTTP: "/", Log: "listening on"})
	addSecret(spec, "TOKEN", "MY_TOKEN")
	spec.EnvFile.Environment = map[string]string{"API_URL": "http://127.0.0.1:{{ ports.web }}"}
	addHook(spec, config.HookCreate, "create", `printenv > {{ state.dir }}/create.env`)
	addHook(spec, config.HookProvision, "provision", `echo provision >> {{ state.dir }}/order.txt`)
	addHook(spec, config.HookReady, "ready", `echo ready >> {{ state.dir }}/order.txt`)

	ctx := context.Background()
	var log bytes.Buffer
	sess, err := e.Up(ctx, UpOptions{Caller: caller(root, "MY_TOKEN=s3cr3t-value"), Spec: spec, Log: &log})
	if err != nil {
		t.Fatalf("Up: %v\n%s", err, log.String())
	}
	env := sess.Env()
	if env.State != registry.StateRunning {
		t.Fatalf("state = %s, want running", env.State)
	}
	if env.Ports["pg"] != env.Ports["web"]+1 || env.PortCount != 10 {
		t.Errorf("ports = %v block %d+%d, want consecutive offsets in a block of 10", env.Ports, env.PortBase, env.PortCount)
	}
	if got := httpGet(t, env.Ports["web"]); got != env.Slug+" s3cr3t-value" {
		t.Errorf("service saw %q, want slug and secret", got)
	}

	created, err := os.ReadFile(filepath.Join(root, ".spwn", "create.env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"SPWN_ENV_ID=" + env.ID, "SPWN_ENV_SLUG=" + env.Slug, "SPWN_PARENT_ID=", "SPWN_PHASE=create",
		"SPWN_WORKTREE=" + root, "SPWN_PORT_WEB=" + strconv.Itoa(env.Ports["web"]),
		"WEB_PORT=" + strconv.Itoa(env.Ports["web"]), "PG_PORT=" + strconv.Itoa(env.Ports["pg"]),
		"SPWN_CONTEXT=" + filepath.Join(root, ".spwn", "context.json"),
		"API_URL=http://127.0.0.1:" + strconv.Itoa(env.Ports["web"]),
	} {
		if !strings.Contains(string(created), want+"\n") {
			t.Errorf("create hook env missing %q", want)
		}
	}
	for _, line := range strings.Split(string(created), "\n") {
		if strings.HasPrefix(line, "TOKEN=") {
			t.Errorf("secret TOKEN injected into a hook that does not list it")
		}
	}
	order, _ := os.ReadFile(filepath.Join(root, ".spwn", "order.txt"))
	if string(order) != "provision\nready\n" {
		t.Errorf("hook order = %q", order)
	}
	// No secret value on disk outside the caller's own environment dump.
	for _, f := range []string{"context.json", "logs/web.log", "logs/hooks.log"} {
		b, _ := os.ReadFile(filepath.Join(root, ".spwn", f))
		if strings.Contains(string(b), "s3cr3t-value") {
			t.Errorf("%s contains the secret value", f)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".spwn", ".gitignore")); string(b) != "*\n" {
		t.Errorf(".spwn/.gitignore = %q", b)
	}

	st, err := e.Status(ctx, "", root, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Services) != 1 || !st.Services[0].Alive || !st.Services[0].Ready {
		t.Errorf("status services = %+v", st.Services)
	}
	if b, _ := json.Marshal(st); strings.Contains(string(b), "s3cr3t-value") {
		t.Errorf("status JSON contains the secret value")
	}
	if st.URLs["web"] != "http://web."+env.Slug+".localhost:8642" {
		t.Errorf("url = %q", st.URLs["web"])
	}

	if err := sess.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, e, env)
	if _, err := os.Stat(filepath.Join(root, ".spwn", "logs", "web.log")); err != nil {
		t.Errorf("down removed logs: %v", err)
	}
}

func TestFourConcurrentEnvsGetDisjointBlocks(t *testing.T) {
	stateDir := t.TempDir()
	e := newTestEngine(t, stateDir)
	ctx := context.Background()
	type result struct {
		sess *Session
		err  error
	}
	results := make([]result, 4)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			root := t.TempDir()
			spec := testSpec(root)
			addPort(spec, "web", "web", config.ProtocolHTTP)
			svc := addService(spec, "web", "serve", map[string]string{"HELPER_PORTVAR": "WEB_PORT"})
			svc.Healthcheck = healthcheck(config.Healthcheck{HTTP: "/"})
			results[i].sess, results[i].err = e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
		}()
	}
	wg.Wait()
	seen := map[int]bool{}
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("env %d: %v", i, r.err)
		}
		env := r.sess.Env()
		if seen[env.PortBase] {
			t.Errorf("block %d allocated twice", env.PortBase)
		}
		seen[env.PortBase] = true
		if got := httpGet(t, env.Ports["web"]); got != env.Slug+" " {
			t.Errorf("env %d answered %q", i, got)
		}
	}
	for _, r := range results {
		env := r.sess.Env()
		_ = r.sess.Stop(ctx)
		if err := e.Down(ctx, DownOptions{Caller: caller(env.Worktree), ID: env.ID}); err != nil {
			t.Error(err)
		}
		assertGone(t, e, env)
	}
}

func TestReUpReusesIDAndBlock(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := testSpec(root)
	addPort(spec, "web", "web", config.ProtocolHTTP)
	addService(spec, "web", "serve", map[string]string{"HELPER_PORTVAR": "WEB_PORT"}).Healthcheck = healthcheck(config.Healthcheck{HTTP: "/"})
	ctx := context.Background()

	s1, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	first := s1.Env()
	_ = s1.Stop(ctx) // Ctrl-C: stopped, id and block kept
	if got, _ := e.deps.Store.Get(ctx, first.ID); got == nil || got.State != registry.StateStopped || got.Owner != nil {
		t.Fatalf("after stop: %+v", got)
	}
	s2, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	second := s2.Env()
	if second.ID != first.ID || second.PortBase != first.PortBase {
		t.Errorf("re-up got %s@%d, want %s@%d", second.ID, second.PortBase, first.ID, first.PortBase)
	}
	_ = s2.Stop(ctx)
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	s3, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	if s3.Env().ID == first.ID {
		t.Errorf("up after down reused id %s", first.ID)
	}
	_ = s3.Stop(ctx)
	_ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
}

// namesIn reads a start or stop log: one "<nanos> <name>" line per event, in order.
func namesIn(t *testing.T, path string) []string {
	t.Helper()
	names, _ := eventsIn(t, path)
	return names
}

// eventsIn reads a start or stop log into names and their timestamps.
func eventsIn(t *testing.T, path string) ([]string, map[string]time.Time) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var names []string
	at := map[string]time.Time{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(line)
		name := f[len(f)-1]
		names = append(names, name)
		if ns, err := strconv.ParseInt(f[0], 10, 64); err == nil {
			at[name] = time.Unix(0, ns)
		}
	}
	return names, at
}

func positions(names []string) map[string]int {
	pos := map[string]int{}
	for i, n := range names {
		pos[n] = i
	}
	return pos
}

// TestProvisionOrder is PRD 014 FR-14: a service a provision hook depends on starts before the hook; services no
// hook depends on start after every provision hook, in depends_on order; down stops in reverse.
func TestProvisionOrder(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := testSpec(root)
	startlog := filepath.Join(root, "starts.log")
	stoplog := filepath.Join(root, "stops.log")
	common := map[string]string{"HELPER_STARTLOG": startlog, "HELPER_STOPLOG": stoplog}
	for _, name := range []string{"db", "api", "worker"} {
		svc := addService(spec, name, "sleep", common)
		svc.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
		svc.StopGracePeriod = 5 * time.Second
	}
	spec.Services["worker"].DependsOn = []string{"api"}
	// The hook writes "provision" to the start log once db is up; a 300ms delay on api shows worker really waits.
	spec.Services["api"].Environment["HELPER_DELAY"] = "300ms"
	addHook(spec, config.HookProvision, "migrate", `echo "$(date +%s%N 2>/dev/null || echo 0) provision" >> `+startlog).DependsOn = []string{"db"}

	ctx := context.Background()
	sess, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	env := sess.Env()
	names := namesIn(t, startlog)
	pos := positions(names)
	if !(pos["db"] < pos["provision"] && pos["provision"] < pos["api"] && pos["api"] < pos["worker"]) {
		t.Errorf("start order = %v, want db < provision < api < worker", names)
	}
	if env.State != registry.StateRunning {
		t.Errorf("state = %s", env.State)
	}
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	// The foreground owner (this test) is alive, so down signals it; it then stops its own services in reverse
	// start order.
	_ = sess.Stop(ctx)
	stops := positions(namesIn(t, stoplog))
	if !(stops["worker"] < stops["api"] && stops["api"] < stops["db"]) {
		t.Errorf("stop order = %v, want worker < api < db", namesIn(t, stoplog))
	}
	assertGone(t, e, env)
}

// Without provision hooks the graph is depends_on alone: independent services start together, dependents after.
func TestDependsOnOrderWithoutHooks(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := testSpec(root)
	startlog := filepath.Join(root, "starts.log")
	for _, name := range []string{"a", "b", "c"} {
		svc := addService(spec, name, "sleep", map[string]string{"HELPER_STARTLOG": startlog})
		svc.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	}
	spec.Services["a"].Environment["HELPER_DELAY"] = "300ms"
	spec.Services["b"].DependsOn = []string{"a"}
	ctx := context.Background()
	sess, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Stop(ctx); _ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root}) }()
	names, at := eventsIn(t, startlog)
	pos := positions(names)
	if !(pos["a"] < pos["b"] && pos["c"] < pos["b"]) {
		t.Errorf("start order = %v, want a and c before b", names)
	}
	// c is independent of a, so it started alongside a, not after a's 300ms readiness delay.
	if gap := at["b"].Sub(at["c"]); gap < 250*time.Millisecond {
		t.Errorf("c started only %v before b; it waited for a", gap)
	}
	if sess.Env().State != registry.StateRunning {
		t.Errorf("state = %s", sess.Env().State)
	}
}

func TestRestartThenDegraded(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := testSpec(root)
	addService(spec, "flaky", "exit", map[string]string{"HELPER_CODE": "1", "HELPER_DELAY": "200ms"})
	steady := addService(spec, "steady", "sleep", nil)
	steady.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sess, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- sess.Supervise(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && sess.Env().State != registry.StateDegraded {
		time.Sleep(50 * time.Millisecond)
	}
	env := sess.Env()
	if env.State != registry.StateDegraded {
		t.Fatalf("state = %s, want degraded", env.State)
	}
	if got := env.Services["flaky"].Restarts; got != maxRestarts {
		t.Errorf("restarts = %d, want %d", got, maxRestarts)
	}
	rec := env.Services["steady"]
	if alive, _ := osproc.Alive(ctx, osproc.Identity{PID: rec.PID, StartTime: rec.StartTime}); !alive {
		t.Errorf("sibling stopped when flaky degraded")
	}
	cancel()
	<-done
	if err := e.Down(context.Background(), DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, e, env)
}

func TestHookInputsSkipAndRerun(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := testSpec(root)
	if err := os.WriteFile(filepath.Join(root, "lock.json"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := addHook(spec, config.HookCreate, "deps", `echo ran >> {{ state.dir }}/deps.count`)
	h.Inputs = []string{"lock.json"}
	ctx := context.Background()
	count := func() int {
		b, _ := os.ReadFile(filepath.Join(root, ".spwn", "deps.count"))
		return strings.Count(string(b), "ran")
	}
	up := func() {
		t.Helper()
		s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Stop(ctx)
	}
	up()
	up()
	if count() != 1 {
		t.Fatalf("after two ups the hook ran %d times, want 1", count())
	}
	_ = os.WriteFile(filepath.Join(root, "lock.json"), []byte("v2"), 0o644)
	up()
	if count() != 2 {
		t.Fatalf("after an input change the hook ran %d times, want 2", count())
	}
	spec.Hooks[config.HookCreate][0].Run = `echo ran >> {{ state.dir }}/deps.count # changed`
	up()
	if count() != 3 {
		t.Fatalf("after a run change the hook ran %d times, want 3", count())
	}
	_ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
}

func TestHookOnFail(t *testing.T) {
	for _, tc := range []struct {
		onFail  config.OnFail
		wantErr bool
	}{{config.OnFailAbort, true}, {config.OnFailWarn, false}} {
		t.Run(string(tc.onFail), func(t *testing.T) {
			root := t.TempDir()
			e := newTestEngine(t, t.TempDir())
			spec := testSpec(root)
			h := addHook(spec, config.HookCreate, "boom", `echo kaboom; exit 7`)
			h.OnFail = tc.onFail
			ctx := context.Background()
			s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
			if tc.wantErr {
				var se *StepError
				if !errors.As(err, &se) || !strings.Contains(strings.Join(se.Tail, "\n"), "kaboom") {
					t.Fatalf("err = %v, want a StepError with the hook's output", err)
				}
				if got := s.Env().State; got != registry.StateFailed {
					t.Errorf("state = %s, want failed", got)
				}
			} else if err != nil {
				t.Fatalf("warn hook failed up: %v", err)
			}
			_ = s.Stop(ctx)
			_ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
		})
	}
}

func TestUnsupportedRefusedBeforeAllocation(t *testing.T) {
	stateDir := t.TempDir()
	e := newTestEngine(t, stateDir)
	for name, tc := range map[string]struct {
		req string
		mut func(*config.Spec)
	}{
		"compose": {"R4", func(s *config.Spec) {
			s.Services["pg"] = &config.Service{Name: "pg", Driver: config.DriverCompose}
		}},
		"sqlite": {"R18", func(s *config.Spec) {
			s.Volumes["cache"] = &config.Volume{Name: "cache", Kind: config.VolumeSQLite}
		}},
		"secrets": {"R20", func(s *config.Spec) {
			s.Secrets["A"] = &config.Secret{Name: "A", Ref: "op://x", Required: true}
		}},
		"file secrets": {"R20", func(s *config.Spec) {
			s.Secrets["B"] = &config.Secret{Name: "B", File: ".env.secrets", Required: true}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			spec := testSpec(root)
			tc.mut(spec)
			_, err := e.Up(context.Background(), UpOptions{Caller: caller(root), Spec: spec})
			if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), tc.req) {
				t.Fatalf("err = %v, want ErrUnsupported naming %s", err, tc.req)
			}
			if all, _ := e.deps.Store.List(context.Background()); len(all) != 0 {
				t.Errorf("%d envs registered, want none", len(all))
			}
		})
	}
}

// TestFailureAtEachStepThenDown fails up at every step in turn and checks down leaves nothing behind.
func TestFailureAtEachStepThenDown(t *testing.T) {
	steps := []string{"create", "data", "infra", "provision", "app", "ready"}
	for _, failAt := range steps {
		t.Run(failAt, func(t *testing.T) {
			root := t.TempDir()
			e := newTestEngine(t, t.TempDir())
			spec := testSpec(root)
			addPort(spec, "web", "web", config.ProtocolHTTP)
			hook := func(point config.HookPoint) string {
				if string(point) == failAt {
					return "exit 1"
				}
				return "true"
			}
			addHook(spec, config.HookCreate, "c", hook(config.HookCreate))
			addHook(spec, config.HookProvision, "p", hook(config.HookProvision))
			addHook(spec, config.HookReady, "r", hook(config.HookReady))
			spec.Hooks[config.HookProvision][0].DependsOn = []string{"db"}
			db := addService(spec, "db", "sleep", nil)
			db.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
			if failAt == "infra" {
				db.Healthcheck = healthcheck(config.Healthcheck{Log: "never printed", Timeout: 300 * time.Millisecond})
			}
			web := addService(spec, "web", "serve", map[string]string{"HELPER_PORTVAR": "WEB_PORT"})
			web.Healthcheck = healthcheck(config.Healthcheck{HTTP: "/"})
			// A volume, so teardown is checked to remove the data root too (PRD 003).
			src := "empty"
			if failAt == "data" {
				src = "snapshot:missing" // no such [snapshots] table: materialization fails
			}
			addVolume(spec, "store", "db", src)
			if failAt == "app" {
				web.Healthcheck = healthcheck(config.Healthcheck{HTTP: "/", Log: "never printed", Timeout: 300 * time.Millisecond})
			}
			ctx := context.Background()
			s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
			if err == nil {
				t.Fatal("up succeeded, want failure")
			}
			env := s.Env()
			if env.State != registry.StateFailed || env.Failure == "" {
				t.Errorf("state = %s failure %q", env.State, env.Failure)
			}
			// Spec: a failed env keeps running what started, for inspection. The owner (this test) then exits;
			// simulate that by clearing ownership as a crashed process would leave it.
			env.Owner = &registry.Process{PID: 1 << 22}
			_ = e.deps.Store.Put(ctx, &env)
			if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
				t.Fatal(err)
			}
			assertGone(t, e, env)
			if env.DataRoot == "" || exists(env.DataRoot) {
				t.Errorf("data root %q left after down", env.DataRoot)
			}
			if exists(filepath.Join(root, ".spwn", "data")) {
				t.Errorf("data symlinks left after down")
			}
		})
	}
}

func TestAlreadyUp(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := testSpec(root)
	ctx := context.Background()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	// Pretend another live process owns it: our parent (the go test runner) is alive.
	env := s.Env()
	pp := os.Getppid()
	st, _ := osproc.StartTimeOf(pp)
	env.Owner = &registry.Process{PID: pp, StartTime: st}
	_ = e.deps.Store.Put(ctx, &env)
	if _, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec}); !errors.Is(err, ErrAlreadyUp) {
		t.Fatalf("err = %v, want ErrAlreadyUp", err)
	}
	env.Owner = nil
	_ = e.deps.Store.Put(ctx, &env)
	_ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
}

// TestProfiles is PRD 014 FR-20: a profiled service starts only when its profile is selected; without it the service
// is absent from status and its volume is not materialized; the selection is recorded and a live env refuses another.
func TestProfiles(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	src := `version = 1
name = "prof"

[services.web]
run = ` + helperBin + `
environment = { SPWN_ENGINE_HELPER = "sleep" }
healthcheck = { log = "sleeping" }

[services.worker]
run = ` + helperBin + `
environment = { SPWN_ENGINE_HELPER = "sleep" }
healthcheck = { log = "sleeping" }
volumes = ["queue"]
profiles = ["full"]
`
	path := filepath.Join(root, "spwn.toml")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	load := func(profiles ...string) *config.Spec {
		t.Helper()
		spec, diags, err := config.Load(context.Background(), path, config.LoadOptions{Profiles: profiles})
		if err != nil || spec == nil {
			t.Fatalf("load %v: %v %v", profiles, err, diags)
		}
		return spec
	}
	ctx := context.Background()

	plain := load()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: plain})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	st, err := e.Status(ctx, "", root, plain)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Services) != 1 || st.Services[0].Name != "web" || len(st.Volumes) != 0 || len(st.Profiles) != 0 {
		t.Errorf("without the profile: services %+v volumes %+v profiles %v", st.Services, st.Volumes, st.Profiles)
	}
	if exists(filepath.Join(s.Env().DataRoot, "queue")) {
		t.Errorf("the unselected service's volume was materialized")
	}
	// A live env refuses another selection.
	full := load("full")
	if _, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: full, Profiles: []string{"full"}}); err == nil ||
		!strings.Contains(err.Error(), "profiles none") || !strings.Contains(err.Error(), "selects full") {
		t.Errorf("up with another selection on a running env: %v", err)
	}
	_ = s.Stop(ctx)

	// Down, then up with the profile: the worker starts, its volume exists, the selection is recorded.
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: plain}); err != nil {
		t.Fatal(err)
	}
	s, err = e.Up(ctx, UpOptions{Caller: caller(root), Spec: full, Profiles: []string{"full"}})
	if err != nil {
		t.Fatalf("up --profile full: %v", err)
	}
	defer cleanupEnv(t, e, s, full)
	st, _ = e.Status(ctx, "", root, full)
	if len(st.Services) != 2 || len(st.Volumes) != 1 || st.Volumes[0].Name != "queue" || !reflect.DeepEqual(st.Profiles, []string{"full"}) {
		t.Errorf("with the profile: services %+v volumes %+v profiles %v", st.Services, st.Volumes, st.Profiles)
	}
	if got := e.RecordedProfiles(ctx, Target{Worktree: root}); !reflect.DeepEqual(got, []string{"full"}) {
		t.Errorf("recorded profiles = %v", got)
	}
	// A re-up with the same selection is fine; the spec loaded with the recorded selection keeps the worker.
	_ = s.Stop(ctx)
	again := load(e.RecordedProfiles(ctx, Target{Worktree: root})...)
	s, err = e.Up(ctx, UpOptions{Caller: caller(root), Spec: again, Profiles: []string{"full"}})
	if err != nil || again.Services["worker"] == nil {
		t.Fatalf("re-up with the recorded selection: %v", err)
	}
}
