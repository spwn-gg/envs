package main

import (
	"bufio"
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
	"syscall"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/ports/portstest"
	"github.com/spwn-gg/envs/internal/registry"
)

// daemonMode switches the harness from --foreground to the daemon (PRD 007) and makes sure every env and the
// daemon are gone when the test ends.
func (x *e2e) daemonMode(idle string) {
	x.t.Helper()
	var env []string
	for _, kv := range x.env {
		if !strings.HasPrefix(kv, "SPWN_FOREGROUND=") {
			env = append(env, kv)
		}
	}
	x.env = append(env, "SPWN_DAEMON_IDLE="+idle)
	x.t.Cleanup(func() {
		var envs []struct {
			ID string `json:"id"`
		}
		out, _ := x.run("list", "--json")
		_ = json.Unmarshal([]byte(out), &envs)
		for _, e := range envs {
			x.run("down", "--env", e.ID, "--remove-worktree", "--force")
		}
		if pid := x.daemonPID(); pid != 0 {
			x.run("daemon", "stop")
			deadline := time.Now().Add(5 * time.Second)
			for osproc.PidAlive(pid) && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
			if osproc.PidAlive(pid) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
}

type daemonStatusJSON struct {
	PID     int      `json:"pid"`
	Version string   `json:"version"`
	Envs    []string `json:"envs"`
	Proxy   string   `json:"proxy"`
}

// daemonPID is the running daemon's pid, 0 when none answers.
func (x *e2e) daemonPID() int {
	out, code := x.run("daemon", "status", "--json")
	if code != 0 {
		return 0
	}
	var st daemonStatusJSON
	_ = json.Unmarshal([]byte(out), &st)
	return st.PID
}

type envStatus struct {
	ID       string         `json:"id"`
	Slug     string         `json:"slug"`
	State    string         `json:"state"`
	OwnerPID int            `json:"owner_pid"`
	Ports    map[string]int `json:"ports"`
	Services []struct {
		Name     string `json:"name"`
		PID      int    `json:"pid"`
		Alive    bool   `json:"alive"`
		Restarts int    `json:"restarts"`
	} `json:"services"`
}

func (x *e2e) status(args ...string) envStatus {
	x.t.Helper()
	out, code := x.run(append([]string{"status", "--json"}, args...)...)
	var st envStatus
	if err := json.Unmarshal([]byte(out), &st); code != 0 || err != nil {
		x.t.Fatalf("status: %d %v\n%s", code, err, out)
	}
	return st
}

func (st envStatus) pid(name string) int {
	for _, s := range st.Services {
		if s.Name == name {
			return s.PID
		}
	}
	return 0
}

func (x *e2e) runIn(dir string, args ...string) (string, int) {
	x.t.Helper()
	c := exec.Command(x.bin, args...)
	c.Dir = dir
	c.Env = x.env
	out, err := c.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		x.t.Fatalf("spwn %v: %v", args, err)
	}
	return string(out), code
}

func get(t *testing.T, port int) string {
	t.Helper()
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port))
	if err != nil {
		t.Fatalf("GET :%d: %v", port, err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		b.WriteString(sc.Text())
	}
	return b.String()
}

// TestDaemonUp covers PRD 007: up starts a daemon, streams, exits 0 with the env running and owned by the daemon;
// a second worktree reuses the daemon; hooks see the caller's environment, not the daemon's; up is idempotent.
func TestDaemonUp(t *testing.T) {
	x := newE2E(t)
	x.daemonMode("2m")
	seen := filepath.Join(x.dir, "seen")
	spec := fmt.Sprintf(`version: 1
name: e2e

services:
  web:
    run: %q
    ports: [web]
    environment: { E2E_HELPER: serve }
    healthcheck: { http: / }

hooks:
  create:
    - run: 'echo "$FROM_CLIENT" >> %s'
`, os.Args[0], seen)
	if err := os.WriteFile(filepath.Join(x.repo, "spwn.yaml"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	base := x.env
	x.env = append(base, "FROM_CLIENT=one")
	out, code := x.run("up")
	if code != 0 || !strings.Contains(out, " running") || !strings.Contains(out, "start    web ready") {
		t.Fatalf("up: %d\n%s", code, out)
	}
	st := x.status()
	dpid := x.daemonPID()
	if dpid == 0 || st.OwnerPID != dpid || st.State != "running" {
		t.Fatalf("owner %d, daemon %d, state %s", st.OwnerPID, dpid, st.State)
	}
	if got := get(t, st.Ports["web"]); got != st.Slug {
		t.Errorf("web answered %q", got)
	}

	// Idempotent: a second up returns the running env and restarts nothing.
	if out, code := x.run("up"); code != 0 {
		t.Fatalf("second up: %d\n%s", code, out)
	}
	if again := x.status(); again.pid("web") != st.pid("web") || again.ID != st.ID {
		t.Errorf("second up restarted the env: %+v -> %+v", st, again)
	}

	// The same daemon runs a hook with the next caller's variables.
	if out, code := x.run("down"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	x.env = append(base, "FROM_CLIENT=two")
	if out, code := x.run("up"); code != 0 {
		t.Fatalf("up two: %d\n%s", code, out)
	}
	if b, _ := os.ReadFile(seen); string(b) != "one\ntwo\n" {
		t.Errorf("hook saw %q, want the caller's values one then two", b)
	}
	if p := x.daemonPID(); p != dpid {
		t.Errorf("daemon changed from %d to %d", dpid, p)
	}

	// Another worktree reuses the daemon.
	wt := filepath.Join(x.dir, "wt2")
	if out, err := exec.Command("git", "-C", x.repo, "worktree", "add", "-q", wt).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(wt, "spwn.yaml"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := x.runIn(wt, "up"); code != 0 {
		t.Fatalf("up in wt2: %d\n%s", code, out)
	}
	if p := x.daemonPID(); p != dpid {
		t.Errorf("second worktree started daemon %d, want %d reused", p, dpid)
	}
	out, _ = x.run("daemon", "status", "--json")
	var ds daemonStatusJSON
	_ = json.Unmarshal([]byte(out), &ds)
	if len(ds.Envs) != 2 {
		t.Errorf("daemon supervises %v, want two envs", ds.Envs)
	}
	if out, code := x.runIn(wt, "down"); code != 0 {
		t.Fatalf("down wt2: %d\n%s", code, out)
	}
}

// TestDaemonKill9Adopts covers PRD 007: kill -9 of the daemon leaves services running and visible to status; the
// next mutating verb starts a daemon that adopts them, restarting only the one that died meanwhile.
func TestDaemonKill9Adopts(t *testing.T) {
	x := newE2E(t)
	x.dataSpec()
	x.daemonMode("2m")
	if out, code := x.run("up"); code != 0 {
		t.Fatalf("up: %d\n%s", code, out)
	}
	before := x.status()
	dpid := x.daemonPID()
	_ = syscall.Kill(dpid, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	for osproc.PidAlive(dpid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	mid := x.status()
	for _, s := range mid.Services {
		if !s.Alive {
			t.Errorf("%s died with the daemon", s.Name)
		}
	}
	if x.daemonPID() != 0 {
		t.Fatal("status started a daemon")
	}
	counter := before.pid("counter")
	_ = syscall.Kill(-counter, syscall.SIGKILL)
	for osproc.GroupAlive(counter) {
		time.Sleep(20 * time.Millisecond)
	}

	if out, code := x.run("up"); code != 0 {
		t.Fatalf("up after kill -9: %d\n%s", code, out)
	}
	after := x.status()
	if np := x.daemonPID(); np == 0 || np == dpid || after.OwnerPID != np {
		t.Errorf("new daemon %d, owner %d (old daemon %d)", np, after.OwnerPID, dpid)
	}
	if after.pid("web") != before.pid("web") {
		t.Errorf("healthy web was restarted on adoption")
	}
	if after.pid("counter") == counter {
		t.Errorf("dead counter was not restarted")
	}
	if got := get(t, after.Ports["web"]); got != after.Slug {
		t.Errorf("web answered %q", got)
	}
}

// TestDaemonStopAndIdleExit covers PRD 007: daemon stop leaves services running, and a daemon with no live envs
// exits after its idle timeout.
func TestDaemonStopAndIdleExit(t *testing.T) {
	x := newE2E(t)
	x.daemonMode("1s")
	if out, code := x.run("up"); code != 0 {
		t.Fatalf("up: %d\n%s", code, out)
	}
	st := x.status()
	dpid := x.daemonPID()
	if out, code := x.run("daemon", "stop"); code != 0 {
		t.Fatalf("daemon stop: %d\n%s", code, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for osproc.PidAlive(dpid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if osproc.PidAlive(dpid) {
		t.Fatal("daemon did not stop")
	}
	if got := get(t, st.Ports["web"]); got != st.Slug {
		t.Errorf("web after daemon stop answered %q", got)
	}
	if out, code := x.run("down"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	np := x.daemonPID()
	if np == 0 {
		t.Fatal("down did not go through a daemon")
	}
	deadline = time.Now().Add(10 * time.Second)
	for osproc.PidAlive(np) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if osproc.PidAlive(np) {
		t.Errorf("idle daemon %d did not exit", np)
	}
}

// TestDaemonInterruptAndDetach covers PRD 007: Ctrl-C during a streaming up cancels the job and leaves the env
// stopped; --detach plus job attach shows the same stream and job cancel ends it.
func TestDaemonInterruptAndDetach(t *testing.T) {
	x := newE2E(t)
	x.daemonMode("2m")
	marker := filepath.Join(x.dir, "hook-started")
	spec := fmt.Sprintf(`version: 1
name: slow

hooks:
  create:
    - run: 'echo slow-hook; touch %s; sleep 60'
`, marker)
	if err := os.WriteFile(filepath.Join(x.repo, "spwn.yaml"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	waitMarker := func() {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			if _, err := os.Stat(marker); err == nil {
				_ = os.Remove(marker)
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("hook never started")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	up, _, upErr := x.start(ctx, "up")
	waitMarker()
	_ = up.Process.Signal(syscall.SIGINT)
	err := up.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 || !strings.Contains(upErr.String(), "interrupted") {
		t.Errorf("interrupted up: %v\n%s", err, upErr.String())
	}
	if st := x.status(); st.State != "stopped" {
		t.Errorf("state after Ctrl-C = %s, want stopped", st.State)
	}

	out, code := x.run("up", "--detach")
	id := strings.TrimSpace(out)
	if code != 0 || id == "" || strings.Contains(id, " ") {
		t.Fatalf("up --detach: %d %q", code, out)
	}
	attach, _, attachErr := x.start(ctx, "job", "attach", id)
	waitMarker()
	if out, _ := x.run("job", "list"); !strings.Contains(out, id) || !strings.Contains(out, "running") {
		t.Errorf("job list:\n%s", out)
	}
	if out, code := x.run("job", "cancel", id); code != 0 {
		t.Fatalf("job cancel: %d\n%s", code, out)
	}
	err = attach.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
		t.Errorf("attach after cancel: %v\n%s", err, attachErr.String())
	}
	if !strings.Contains(attachErr.String(), "slow-hook") || !strings.Contains(attachErr.String(), "interrupted") {
		t.Errorf("attach did not show the job's stream:\n%s", attachErr.String())
	}
}

// TestDaemonForkResetSnapshot runs fork, reset and snapshot through the daemon: reset happens in place (same id
// and ports, no takeover) and down cascades to the fork.
func TestDaemonForkResetSnapshot(t *testing.T) {
	x := newE2E(t)
	x.dataSpec()
	x.daemonMode("2m")
	if out, code := x.run("up"); code != 0 {
		t.Fatalf("up: %d\n%s", code, out)
	}
	parent := x.status()
	out, code := x.run("fork", "--json", "--name", "try")
	var fr struct {
		ID       string         `json:"id"`
		Slug     string         `json:"slug"`
		Worktree string         `json:"worktree"`
		Ports    map[string]int `json:"ports"`
		PauseMS  *int64         `json:"pause_ms"`
	}
	if err := json.Unmarshal([]byte(lastJSON(out)), &fr); code != 0 || err != nil || fr.PauseMS == nil {
		t.Fatalf("fork: %d %v\n%s", code, err, out)
	}
	if got := get(t, fr.Ports["web"]); got != fr.Slug {
		t.Errorf("child web answered %q", got)
	}
	child := x.status("--env", fr.Slug)
	if child.OwnerPID != x.daemonPID() {
		t.Errorf("child owner %d, want the daemon", child.OwnerPID)
	}

	out, code = x.run("snapshot", "mine")
	if code != 0 || !strings.Contains(out, "mine@") {
		t.Fatalf("snapshot: %d\n%s", code, out)
	}

	out, code = x.run("reset")
	if code != 0 || strings.Contains(out, "taking over") || strings.Contains(out, "taken over") {
		t.Fatalf("reset: %d\n%s", code, out)
	}
	after := x.status()
	if after.ID != parent.ID || after.Ports["web"] != parent.Ports["web"] || after.State != "running" {
		t.Errorf("reset changed the env: %+v -> %+v", parent, after)
	}

	if out, code := x.run("down", "--remove-worktree"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	if out, _ := x.run("list", "--json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("list after down = %s", out)
	}
	if _, err := os.Stat(fr.Worktree); err == nil {
		t.Errorf("child worktree survived down --remove-worktree")
	}
}

// lastJSON returns the last top-level JSON object in out (progress lines precede it on combined output).
func lastJSON(out string) string {
	if i := strings.LastIndex(out, "\n{"); i >= 0 {
		return out[i+1:]
	}
	if strings.HasPrefix(out, "{") {
		return out
	}
	return ""
}

// TestDaemonReexecOnNewBinary covers PRD 007: a client built differently makes the daemon re-exec into the new
// binary and adopt, restarting no service.
func TestDaemonReexecOnNewBinary(t *testing.T) {
	x := newE2E(t)
	x.daemonMode("2m")
	if out, code := x.run("up"); code != 0 {
		t.Fatalf("up: %d\n%s", code, out)
	}
	before := x.status()
	out, _ := x.run("daemon", "status", "--json")
	var old daemonStatusJSON
	_ = json.Unmarshal([]byte(out), &old)

	gobin, _ := exec.LookPath("go")
	bin2 := filepath.Join(x.dir, "spwn2")
	if out, err := exec.Command(gobin, "build", "-ldflags=-s -w", "-o", bin2, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	x.bin = bin2
	if out, code := x.run("up"); code != 0 {
		t.Fatalf("up with the new binary: %d\n%s", code, out)
	}
	out, _ = x.run("daemon", "status", "--json")
	var cur daemonStatusJSON
	_ = json.Unmarshal([]byte(out), &cur)
	if cur.Version == old.Version || cur.PID == 0 {
		t.Errorf("daemon version %q after re-exec, was %q", cur.Version, old.Version)
	}
	after := x.status()
	if after.pid("web") != before.pid("web") {
		t.Errorf("re-exec restarted web")
	}
	if after.OwnerPID != cur.PID {
		t.Errorf("owner %d, daemon %d", after.OwnerPID, cur.PID)
	}
}

// TestDoctorCLI covers PRD 009's CLI: exit codes 0, 1 and 2; --fix without a terminal or --yes skips destructive
// fixes and says so; --fix --yes applies them and leaves paths outside spwn's directories alone. PATH has no
// docker, so the test never sees or touches real containers.
func TestDoctorCLI(t *testing.T) {
	x := newE2E(t)
	x.daemonMode("2m")
	var env []string
	for _, kv := range x.env {
		if !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	x.env = append(env, "PATH=/usr/bin:/bin")

	if _, code := x.run("doctor"); code != 0 {
		out, _ := x.run("doctor")
		t.Fatalf("doctor on a clean state: %d\n%s", code, out)
	}
	if _, code := x.run("doctor", "--bogus"); code != 2 {
		t.Errorf("doctor --bogus: exit %d, want 2", code)
	}
	orphan := filepath.Join(x.dir, "state", "spwn", "data", "envs", registry.NewID(time.Now()))
	decoy := filepath.Join(x.dir, "decoy")
	for _, d := range []string{filepath.Join(orphan, "db"), decoy} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	out, code := x.run("doctor")
	if code != 1 || !strings.Contains(out, "data-root") {
		t.Fatalf("doctor with an orphaned data root: %d\n%s", code, out)
	}
	out, code = x.run("doctor", "--json")
	var rep struct {
		OK       bool `json:"ok"`
		Findings []struct {
			Kind        string `json:"kind"`
			Destructive bool   `json:"destructive"`
		} `json:"findings"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil || rep.OK || code != 1 {
		t.Fatalf("doctor --json: %d %v\n%s", code, err, out)
	}

	out, code = x.run("doctor", "--fix")
	if code != 1 || !strings.Contains(out, "destructive fixes skipped") {
		t.Errorf("doctor --fix without --yes: %d\n%s", code, out)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("--fix without --yes removed the data root")
	}
	out, code = x.run("doctor", "--fix", "--yes")
	if code != 0 {
		t.Fatalf("doctor --fix --yes: %d\n%s", code, out)
	}
	if _, err := os.Stat(orphan); err == nil {
		t.Errorf("orphaned data root survived --fix --yes")
	}
	if _, err := os.Stat(decoy); err != nil {
		t.Errorf("decoy outside spwn's directories was removed")
	}
	if out, code := x.run("doctor"); code != 0 {
		t.Errorf("doctor after the fix: %d\n%s", code, out)
	}
}

// TestDaemonProxyPortTaken is PRD 008 FR-8 end to end: with the proxy port held by another process, up succeeds
// and spwn status says the proxy is unavailable.
func TestDaemonProxyPortTaken(t *testing.T) {
	x := newE2E(t)
	x.daemonMode("2m")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	cfg := fmt.Sprintf("port_range: %s\nproxy_listen: %d\n", portstest.String(portstest.Reserve(t)), port)
	if err := os.WriteFile(filepath.Join(x.dir, "config", "spwn", "config.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := x.run("up"); code != 0 {
		t.Fatalf("up with the proxy port taken: %d\n%s", code, out)
	}
	want := fmt.Sprintf("proxy unavailable: 127.0.0.1:%d in use", port)
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, _ := x.run("status")
		if strings.Contains(out, want) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status does not say %q:\n%s", want, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if out, _ := x.run("daemon", "status"); !strings.Contains(out, want) {
		t.Errorf("daemon status does not say %q:\n%s", want, out)
	}
}
