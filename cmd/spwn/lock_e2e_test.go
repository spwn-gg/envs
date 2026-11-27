package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/osproc"
)

type lockJSON struct {
	State    string     `json:"state"`
	Holder   string     `json:"holder"`
	Position int        `json:"position"`
	Expires  *time.Time `json:"expires_at"`
	Lost     string     `json:"lost"`
}

type lockedStatus struct {
	ID       string         `json:"id"`
	Slug     string         `json:"slug"`
	State    string         `json:"state"`
	Ports    map[string]int `json:"ports"`
	Lock     lockJSON       `json:"lock"`
	Services []struct {
		Name  string `json:"name"`
		PGID  int    `json:"pgid"`
		PID   int    `json:"pid"`
		Alive bool   `json:"alive"`
	} `json:"services"`
}

// jsonIn runs spwn in dir and decodes its stdout (stderr carries progress), returning the exit code.
func (x *e2e) jsonIn(dir string, v any, args ...string) int {
	x.t.Helper()
	var out, errOut bytes.Buffer
	c := exec.Command(x.bin, args...)
	c.Dir, c.Env, c.Stdout, c.Stderr = dir, x.env, &out, &errOut
	err := c.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		x.t.Fatalf("spwn %v: %v", args, err)
	}
	if v != nil {
		if jerr := json.Unmarshal(out.Bytes(), v); jerr != nil {
			x.t.Fatalf("spwn %v: exit %d, stdout not JSON (%v):\n%s\nstderr:\n%s", args, code, jerr, out.String(), errOut.String())
		}
	}
	return code
}

// lockWorktree adds a git worktree of the repo with the same spwn.yaml.
func (x *e2e) lockWorktree(name, spec string) string {
	x.t.Helper()
	wt := filepath.Join(x.dir, name)
	if out, err := exec.Command("git", "-C", x.repo, "worktree", "add", "-q", wt).CombinedOutput(); err != nil {
		x.t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(wt, "spwn.yaml"), []byte(spec), 0o644); err != nil {
		x.t.Fatal(err)
	}
	return wt
}

// TestLockEndToEnd covers PRD 013 through the binary: a second worktree's up parks, lock waits for the holder's
// unlock and resumes, a parked env runs nothing, kill -9 of the daemon keeps the lock status and leaves doctor
// clean, and unlock --force hands over while the former holder's next verb fails naming the new holder.
func TestLockEndToEnd(t *testing.T) {
	x := newE2E(t)
	x.daemonMode("2m")
	spec := fmt.Sprintf(`version: 1
name: e2elock

services:
  web:
    run: %q
    ports: [web]
    environment: { E2E_HELPER: serve }
    healthcheck: { http: / }

limits:
  active: 1
`, os.Args[0])
	if err := os.WriteFile(filepath.Join(x.repo, "spwn.yaml"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	wt2 := x.lockWorktree("wt2", spec)
	wt3 := x.lockWorktree("wt3", spec)

	var a, b, c lockedStatus
	if code := x.jsonIn(x.repo, &a, "up", "--json"); code != 0 || a.State != "running" || a.Lock.State != "active" {
		t.Fatalf("up: %d %+v", code, a)
	}
	if code := x.jsonIn(wt2, &b, "up", "--no-wait", "--json"); code != 0 || b.State != "stopped" ||
		b.Lock.State != "waiting" || b.Lock.Position != 1 || b.Lock.Holder != a.Slug || b.Ports["web"] == 0 {
		t.Fatalf("up --no-wait in a second worktree: %d %+v", code, b)
	}

	// spwn lock waits (a streamed job) until the holder gives the slot back.
	var lockOut bytes.Buffer
	lock := exec.Command(x.bin, "lock", "--json", "--timeout", "60s")
	lock.Dir, lock.Env, lock.Stdout = wt2, x.env, &lockOut
	if err := lock.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- lock.Wait() }()
	select {
	case err := <-waited:
		t.Fatalf("lock returned while the slot was held: %v %s", err, lockOut.String())
	case <-time.After(time.Second):
	}
	var unl struct {
		State string  `json:"state"`
		Next  *string `json:"next"`
	}
	if code := x.jsonIn(x.repo, &unl, "unlock", "--keep-running=false", "--json"); code != 0 || unl.State != "parked" ||
		unl.Next == nil || *unl.Next != b.Slug {
		t.Fatalf("unlock: %d %+v", code, unl)
	}
	if err := <-waited; err != nil {
		t.Fatalf("lock: %v\n%s", err, lockOut.String())
	}
	var lr struct {
		State string         `json:"state"`
		Ports map[string]int `json:"ports"`
	}
	if err := json.Unmarshal(lockOut.Bytes(), &lr); err != nil || lr.State != "active" || lr.Ports["web"] != b.Ports["web"] {
		t.Fatalf("lock result: %v %s", err, lockOut.String())
	}
	if got := get(t, b.Ports["web"]); got != b.Slug {
		t.Errorf("resumed env answered %q", got)
	}
	x.jsonIn(x.repo, &a, "status", "--json")
	if a.State != "stopped" || a.Lock.State != "parked" {
		t.Fatalf("former holder: %+v", a)
	}
	for _, s := range a.Services {
		if s.Alive {
			t.Errorf("parked env's %s still runs", s.Name)
		}
	}

	// One active (wt2), one parked (repo), one waiting (wt3); then kill -9 of the daemon.
	if code := x.jsonIn(wt3, &c, "up", "--no-wait", "--json"); code != 0 || c.Lock.State != "waiting" {
		t.Fatalf("up --no-wait in wt3: %d %+v", code, c)
	}
	var before, mid, after json.RawMessage
	x.jsonIn(x.repo, &before, "lock", "status", "--json")
	dpid := x.daemonPID()
	_ = syscall.Kill(dpid, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	for osproc.PidAlive(dpid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	x.jsonIn(x.repo, &mid, "lock", "status", "--json")
	if !bytes.Equal(before, mid) {
		t.Errorf("lock status changed with the daemon gone:\n%s\n%s", before, mid)
	}
	// The next verb starts a daemon; repeating wt3's request is idempotent.
	var again lockJSON
	if code := x.jsonIn(wt3, &again, "lock", "--no-wait", "--json"); code != 0 || again.State != "waiting" || again.Position != 1 {
		t.Fatalf("lock --no-wait after kill -9: %d %+v", code, again)
	}
	if np := x.daemonPID(); np == 0 || np == dpid {
		t.Fatalf("no new daemon (old %d, new %d)", dpid, np)
	}
	time.Sleep(1500 * time.Millisecond) // a lock tick
	x.jsonIn(x.repo, &after, "lock", "status", "--json")
	if !bytes.Equal(before, after) {
		t.Errorf("lock status after kill -9:\nbefore %s\nafter  %s", before, after)
	}
	// doctor scans every spwn-labelled container on the machine, so drop docker from PATH as the other doctor tests
	// do; otherwise a real env or a concurrent Docker suite makes it report containers this registry never recorded.
	x.noDocker()
	if out, code := x.run("doctor"); code != 0 {
		t.Errorf("doctor after kill -9: %d\n%s", code, out)
	}

	// --force hands wt2's slot to wt3; wt2's next verb fails naming wt3.
	if code := x.jsonIn(x.repo, &unl, "unlock", "--force", "--env", b.Slug, "--json"); code != 0 || unl.Next == nil || *unl.Next != c.Slug {
		t.Fatalf("unlock --force: %d %+v", code, unl)
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		x.jsonIn(wt3, &c, "status", "--json")
		if c.State == "running" || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if c.State != "running" || c.Lock.State != "active" {
		t.Fatalf("wt3 after the forced hand-over: %+v", c)
	}
	var ferr struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if code := x.jsonIn(wt2, &ferr, "fork", "--json"); code == 0 || ferr.Error.Code != "lock_lost" ||
		!strings.Contains(ferr.Error.Message, c.Slug) || !strings.Contains(ferr.Error.Message, "env_lock") {
		t.Fatalf("fork after losing the lock: %d %+v", code, ferr)
	}
}

// TestLockMCPStdioCloseReleases is PRD 013 FR-6 through the binary: an env held only by a `spwn mcp` process is
// parked when that process's stdin closes.
func TestLockMCPStdioCloseReleases(t *testing.T) {
	x := newE2E(t)
	x.daemonMode("2m")
	spec := fmt.Sprintf(`version: 1
name: e2emcp

services:
  web:
    run: %q
    ports: [web]
    environment: { E2E_HELPER: serve }
    healthcheck: { http: / }

limits:
  active: 1
`, os.Args[0])
	if err := os.WriteFile(filepath.Join(x.repo, "spwn.yaml"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	wt2 := x.lockWorktree("wt2", spec)
	var a, b lockedStatus
	x.jsonIn(x.repo, &a, "up", "--json")
	x.jsonIn(wt2, &b, "up", "--no-wait", "--json")

	mcp := exec.Command(x.bin, "mcp")
	mcp.Dir, mcp.Env = wt2, x.env
	stdin, _ := mcp.StdinPipe()
	stdout, _ := mcp.StdoutPipe()
	if err := mcp.Start(); err != nil {
		t.Fatal(err)
	}
	replies := bufio.NewScanner(stdout)
	call := func(id int, method string, params any) string {
		msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := stdin.Write(append(msg, '\n')); err != nil {
			t.Fatal(err)
		}
		if !replies.Scan() {
			t.Fatalf("spwn mcp closed stdout: %v", replies.Err())
		}
		return replies.Text()
	}
	call(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if r := call(2, "tools/call", map[string]any{"name": "env_lock", "arguments": map[string]any{"wait": false}}); !strings.Contains(r, `\"waiting\"`) {
		t.Fatalf("env_lock wait=false: %s", r)
	}
	if code := x.jsonIn(x.repo, nil, "unlock", "--keep-running=false", "--json"); code != 0 {
		t.Fatalf("unlock: %d", code)
	}
	deadline := time.Now().Add(10 * time.Second)
	for x.jsonIn(wt2, &b, "status", "--json"); b.State != "running"; x.jsonIn(wt2, &b, "status", "--json") {
		if time.Now().After(deadline) {
			t.Fatalf("wt2 not granted: %+v", b)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if r := call(3, "tools/call", map[string]any{"name": "env_status"}); !strings.Contains(r, `\"lock\":{\"state\":\"active\"`) {
		t.Errorf("env_status: %s", r)
	}
	stdin.Close()
	if err := mcp.Wait(); err != nil {
		t.Errorf("spwn mcp: %v", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for x.jsonIn(wt2, &b, "status", "--json"); b.Lock.State != "parked"; x.jsonIn(wt2, &b, "status", "--json") {
		if time.Now().After(deadline) {
			t.Fatalf("wt2 after its MCP server exited: %+v", b)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(b.Lock.Lost, "session ended") {
		t.Errorf("lost = %q", b.Lock.Lost)
	}
}
