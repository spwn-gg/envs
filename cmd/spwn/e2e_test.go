package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/ports/portstest"
)

// The test binary doubles as a service: with E2E_HELPER=serve it serves HTTP on $WEB_PORT.
func TestMain(m *testing.M) {
	if os.Getenv("E2E_HELPER") == "serve" {
		// A grandchild that outlives its parent unless the whole group is killed.
		if os.Getenv("E2E_CHILD") == "" {
			c := exec.Command(os.Args[0])
			c.Env = append(os.Environ(), "E2E_CHILD=1", "E2E_HELPER=sleep")
			_ = c.Start()
		}
		fmt.Println("listening")
		_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("WEB_PORT"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, os.Getenv("SPWN_ENV_SLUG"))
		}))
		os.Exit(1)
	}
	if os.Getenv("E2E_HELPER") == "sleep" {
		time.Sleep(time.Hour)
		os.Exit(0)
	}
	if os.Getenv("E2E_HELPER") == "write" {
		// Counts up in $E2E_FILE every 5ms, starting from what is there.
		f := os.Getenv("E2E_FILE")
		n := 0
		if b, err := os.ReadFile(f); err == nil {
			n, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		fmt.Println("writing")
		for {
			n++
			_ = os.WriteFile(f+".tmp", []byte(strconv.Itoa(n)), 0o644)
			_ = os.Rename(f+".tmp", f)
			time.Sleep(5 * time.Millisecond)
		}
	}
	os.Exit(m.Run())
}

type e2e struct {
	t    *testing.T
	bin  string
	dir  string
	repo string
	env  []string
}

func newE2E(t *testing.T) *e2e {
	t.Helper()
	if testing.Short() {
		t.Skip("e2e builds the binary")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "spwn")
	// spwn_failpoints lets crash tests stop the binary at a named step (internal/engine/failpoint_on.go).
	build := exec.Command(gobin, "build", "-tags", "spwn_failpoints", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	repo := filepath.Join(dir, "repo")
	cfg := filepath.Join(dir, "config", "spwn")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "config.yaml"), []byte("port_range: "+portstest.String(portstest.Reserve(t))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitEnv := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
		c := exec.Command("git", append([]string{"-C", repo}, args...)...)
		c.Env = gitEnv
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	spec := fmt.Sprintf(`version: 1
name: e2e

services:
  web:
    run: %q
    ports: [web]
    environment: { E2E_HELPER: serve }
    healthcheck: { http: / }
`, os.Args[0])
	if err := os.WriteFile(filepath.Join(repo, "spwn.yaml"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_STATE_HOME="+filepath.Join(dir, "state"),
		"XDG_RUNTIME_DIR="+filepath.Join(dir, "run"),
		// Milestone 1-3 behaviour (PRD 007: their tests pass unchanged with --foreground); daemon tests drop it.
		"SPWN_FOREGROUND=1",
	)
	return &e2e{t: t, bin: bin, dir: dir, repo: repo, env: append(env, gitEnv[len(os.Environ()):]...)}
}

// dataSpec replaces spwn.yaml with one whose service counts up in a data entry.
func (x *e2e) dataSpec() {
	x.t.Helper()
	spec := fmt.Sprintf(`version: 1
name: e2edata

services:
  web:
    run: %q
    ports: [web]
    environment: { E2E_HELPER: serve }
    healthcheck: { http: / }
  counter:
    run: %q
    environment: { E2E_HELPER: write, E2E_FILE: "{{ volumes.store.path }}/n" }
    volumes: [store]
    healthcheck: { log: writing }
`, os.Args[0], os.Args[0])
	if err := os.WriteFile(filepath.Join(x.repo, "spwn.yaml"), []byte(spec), 0o644); err != nil {
		x.t.Fatal(err)
	}
}

// syncBuffer is a bytes.Buffer safe to read while a running command writes to it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// start runs a long-lived spwn verb; the caller reads its stdout through the returned scanner.
func (x *e2e) start(ctx context.Context, args ...string) (*exec.Cmd, *bufio.Scanner, *syncBuffer) {
	x.t.Helper()
	c := x.cmd(ctx, args...)
	stdout, err := c.StdoutPipe()
	if err != nil {
		x.t.Fatal(err)
	}
	stderr := &syncBuffer{}
	c.Stderr = stderr
	if err := c.Start(); err != nil {
		x.t.Fatal(err)
	}
	return c, bufio.NewScanner(stdout), stderr
}

func (x *e2e) cmd(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, x.bin, args...)
	c.Dir = x.repo
	c.Env = x.env
	return c
}

func (x *e2e) run(args ...string) (string, int) {
	x.t.Helper()
	var out bytes.Buffer
	c := x.cmd(context.Background(), args...)
	c.Stdout = &out
	c.Stderr = &out
	err := c.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		x.t.Fatalf("spwn %v: %v", args, err)
	}
	return out.String(), code
}

type statusJSON struct {
	Slug     string         `json:"slug"`
	State    string         `json:"state"`
	Ports    map[string]int `json:"ports"`
	Services []struct {
		Name  string `json:"name"`
		PID   int    `json:"pid"`
		Alive bool   `json:"alive"`
	} `json:"services"`
}

func portFree(p int) bool {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

// TestKill9ThenDown is PRD 002's NFR-3: kill -9 the foreground up, then down leaves nothing behind.
func TestKill9ThenDown(t *testing.T) {
	x := newE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	up := x.cmd(ctx, "up")
	stdout, err := up.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	up.Stderr = &stderr
	if err := up.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(stdout)
	if !sc.Scan() {
		_ = up.Wait()
		t.Fatalf("spwn up printed nothing; stderr:\n%s", stderr.String())
	}
	first := sc.Text() // "<slug> <id> running"
	if !strings.HasSuffix(first, " running") {
		t.Fatalf("first line %q, want the ready summary", first)
	}
	go func() {
		for sc.Scan() {
		}
	}()

	out, code := x.run("status", "--json")
	if code != 0 {
		t.Fatalf("status: %d\n%s", code, out)
	}
	var st statusJSON
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("status json: %v\n%s", err, out)
	}
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(st.Ports["web"]))
	if err != nil {
		t.Fatalf("service not answering: %v", err)
	}
	resp.Body.Close()
	if len(st.Services) != 1 || st.Services[0].PID == 0 {
		t.Fatalf("status services = %+v", st.Services)
	}
	pgid := st.Services[0].PID // the service leads its own group

	// Second up while the first owns the env must refuse.
	if out, code := x.run("up"); code != 1 || !strings.Contains(out, "already up") {
		t.Errorf("second up: code %d\n%s", code, out)
	}

	_ = up.Process.Signal(syscall.SIGKILL)
	_ = up.Wait()
	if !osproc.GroupAlive(pgid) {
		t.Fatalf("service group died with the owner; the test needs it orphaned")
	}

	if out, code := x.run("down"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && osproc.GroupAlive(pgid) {
		time.Sleep(50 * time.Millisecond)
	}
	if osproc.GroupAlive(pgid) {
		t.Errorf("service group %d still alive after down", pgid)
	}
	if !portFree(st.Ports["web"]) {
		t.Errorf("port %d still bound after down", st.Ports["web"])
	}
	if out, _ := x.run("list", "--json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("list after down = %s", out)
	}
}

// TestCtrlCStopsThenDownFromOtherShell covers FR-17 and FR-20: SIGINT stops the env; down then destroys it.
func TestCtrlCStopsThenDown(t *testing.T) {
	x := newE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	up := x.cmd(ctx, "up")
	stdout, _ := up.StdoutPipe()
	if err := up.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(stdout)
	if !sc.Scan() {
		t.Fatal("no ready summary")
	}
	go func() {
		for sc.Scan() {
		}
	}()
	_ = up.Process.Signal(syscall.SIGINT)
	if err := up.Wait(); err != nil {
		t.Fatalf("up after SIGINT: %v", err)
	}
	out, _ := x.run("status", "--json")
	var st statusJSON
	_ = json.Unmarshal([]byte(out), &st)
	if st.State != "stopped" {
		t.Errorf("state after SIGINT = %q, want stopped\n%s", st.State, out)
	}
	if out, code := x.run("down"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	if out, _ := x.run("status"); !strings.Contains(out, "no env") {
		t.Errorf("status after down = %s", out)
	}
}

// TestResetTakesOverRunningUp is PRD 004 FR-11: reset from a second process takes the env over from spwn up.
func TestResetTakesOverRunningUp(t *testing.T) {
	x := newE2E(t)
	x.dataSpec()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	up, sc, upErr := x.start(ctx, "up")
	if !sc.Scan() || !strings.HasSuffix(sc.Text(), " running") {
		_ = up.Wait()
		t.Fatalf("up: %q\n%s", sc.Text(), upErr.String())
	}
	go func() {
		for sc.Scan() {
		}
	}()
	var st struct {
		ID      string `json:"id"`
		Volumes []struct {
			Path string `json:"path"`
		} `json:"volumes"`
		OwnerPID int `json:"owner_pid"`
	}
	out, _ := x.run("status", "--json")
	if err := json.Unmarshal([]byte(out), &st); err != nil || len(st.Volumes) != 1 {
		t.Fatalf("status: %v\n%s", err, out)
	}
	counter := filepath.Join(st.Volumes[0].Path, "n")
	time.Sleep(200 * time.Millisecond)
	before, _ := os.ReadFile(counter)

	reset, rsc, resetErr := x.start(ctx, "reset")
	if !rsc.Scan() || !strings.HasSuffix(rsc.Text(), " running") {
		_ = reset.Wait()
		t.Fatalf("reset: %q\n%s", rsc.Text(), resetErr.String())
	}
	go func() {
		for rsc.Scan() {
		}
	}()
	if err := up.Wait(); err != nil {
		t.Errorf("old owner exit: %v", err)
	}
	if !strings.Contains(upErr.String(), "taken over by reset") {
		t.Errorf("old owner did not say it was taken over:\n%s", upErr.String())
	}
	out, _ = x.run("status", "--json")
	_ = json.Unmarshal([]byte(out), &st)
	if st.OwnerPID != reset.Process.Pid {
		t.Errorf("owner = %d, want the reset process %d", st.OwnerPID, reset.Process.Pid)
	}
	after, _ := os.ReadFile(counter)
	a, _ := strconv.Atoi(strings.TrimSpace(string(after)))
	b, _ := strconv.Atoi(strings.TrimSpace(string(before)))
	if a >= b {
		t.Errorf("counter %d after reset, want it restarted below %d (data reset to empty)", a, b)
	}
	_ = reset.Process.Signal(syscall.SIGINT)
	_ = reset.Wait()
	if out, code := x.run("down"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
}

// TestForkThroughCLI covers the fork verb's JSON contract, --env targeting and down cascading to the child.
func TestForkThroughCLI(t *testing.T) {
	x := newE2E(t)
	x.dataSpec()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	up, sc, upErr := x.start(ctx, "up")
	if !sc.Scan() {
		t.Fatalf("up printed nothing\n%s", upErr.String())
	}
	go func() {
		for sc.Scan() {
		}
	}()

	fork := x.cmd(ctx, "fork", "--json", "--name", "try")
	stdout, _ := fork.StdoutPipe()
	var forkErr bytes.Buffer
	fork.Stderr = &forkErr
	if err := fork.Start(); err != nil {
		t.Fatal(err)
	}
	var res struct {
		ID       string            `json:"id"`
		Slug     string            `json:"slug"`
		Label    string            `json:"label"`
		Worktree string            `json:"worktree"`
		Ports    map[string]int    `json:"ports"`
		URLs     map[string]string `json:"urls"`
		PauseMS  *int64            `json:"pause_ms"`
	}
	if err := json.NewDecoder(stdout).Decode(&res); err != nil {
		_ = fork.Wait()
		t.Fatalf("fork --json: %v\n%s", err, forkErr.String())
	}
	if res.Slug == "" || res.Label != "try" || res.PauseMS == nil || res.Ports["web"] == 0 || res.URLs["web"] == "" {
		t.Errorf("fork result = %+v", res)
	}
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(res.Ports["web"]))
	if err != nil {
		t.Fatalf("child web: %v", err)
	}
	resp.Body.Close()

	out, code := x.run("status", "--env", res.Slug, "--json")
	if code != 0 || !strings.Contains(out, `"label": "try"`) {
		t.Errorf("status --env %s: %d\n%s", res.Slug, code, out)
	}
	out, _ = x.run("status")
	if !strings.Contains(out, "forks "+res.Slug) {
		t.Errorf("parent status does not list the fork:\n%s", out)
	}

	// down of the parent stops the child's owner (the fork process) and the parent's.
	if out, code := x.run("down", "--remove-worktree"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	_ = fork.Wait()
	_ = up.Wait()
	if out, _ := x.run("list", "--json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("list after down = %s", out)
	}
	if _, err := os.Stat(res.Worktree); err == nil {
		t.Errorf("child worktree %s survived down --remove-worktree", res.Worktree)
	}
}

// TestKilledSnapshotBuild is PRD 004's interrupted-build criterion: SIGKILL of spwn up mid-build leaves no usable
// snapshot, and the next up removes the dead build env and rebuilds.
func TestKilledSnapshotBuild(t *testing.T) {
	x := newE2E(t)
	marker := filepath.Join(t.TempDir(), "step-started")
	spec := fmt.Sprintf(`version: 1
name: killbuild

services:
  db:
    run: %q
    environment: { E2E_HELPER: sleep }
    volumes: [store]

volumes:
  store:
    source: snapshot:seeded

snapshots:
  seeded:
    steps:
      - 'touch %s; [ -n "$FAST" ] || sleep 60'
      - 'echo seeded > {{ volumes.store.path }}/seed'
    inputs: [spwn.yaml]
`, os.Args[0], marker)
	if err := os.WriteFile(filepath.Join(x.repo, "spwn.yaml"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	up := x.cmd(ctx, "up")
	if err := up.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = up.Process.Kill()
			t.Fatal("the build step never started")
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = up.Process.Signal(syscall.SIGKILL)
	_ = up.Wait()

	if out, _ := x.run("snapshot", "--list", "--json"); strings.TrimSpace(out) != "[]" {
		t.Fatalf("a killed build left a snapshot: %s", out)
	}
	var envs []struct {
		Slug     string `json:"slug"`
		Label    string `json:"label"`
		Services []struct {
			PID int `json:"pid"`
		} `json:"services"`
	}
	out, _ := x.run("list", "--json")
	_ = json.Unmarshal([]byte(out), &envs)
	var orphanPIDs []int
	for _, e := range envs {
		if e.Label == "build seeded" {
			for _, s := range e.Services {
				orphanPIDs = append(orphanPIDs, s.PID)
			}
		}
	}
	if len(orphanPIDs) == 0 {
		t.Fatalf("expected the killed build's env to be registered with its services: %s", out)
	}

	// The next up removes the dead build and rebuilds.
	x.env = append(x.env, "FAST=1")
	up2, sc, upErr := x.start(ctx, "up")
	if !sc.Scan() || !strings.HasSuffix(sc.Text(), " running") {
		_ = up2.Wait()
		t.Fatalf("second up: %q\n%s", sc.Text(), upErr.String())
	}
	go func() {
		for sc.Scan() {
		}
	}()
	if !strings.Contains(upErr.String(), "removing an interrupted build") {
		t.Errorf("second up did not reap the dead build:\n%s", upErr.String())
	}
	for _, pid := range orphanPIDs {
		if osproc.PidAlive(pid) {
			t.Errorf("orphaned build service pid %d still alive", pid)
		}
	}
	if out, _ := x.run("snapshot", "--list"); !strings.Contains(out, "seeded@") {
		t.Errorf("no snapshot after the rebuild:\n%s", out)
	}
	if out, code := x.run("down"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	_ = up2.Wait()
	if out, _ := x.run("list", "--json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("list after down = %s", out)
	}
}
