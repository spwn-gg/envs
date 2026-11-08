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
	"syscall"
	"testing"
	"time"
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
	os.Exit(m.Run())
}

type e2e struct {
	t    *testing.T
	bin  string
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
	build := exec.Command(gobin, "build", "-o", bin, ".")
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
	if err := os.WriteFile(filepath.Join(cfg, "config.toml"), []byte("port_range = \"47000-47999\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	toml := fmt.Sprintf(`version = 1
name = "e2e"

[ports.web]

[services.web]
run = %q
env = { E2E_HELPER = "serve" }
ready = { http = "/" }
`, os.Args[0])
	if err := os.WriteFile(filepath.Join(repo, "spwn.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_STATE_HOME="+filepath.Join(dir, "state"),
		"XDG_RUNTIME_DIR="+filepath.Join(dir, "run"),
	)
	return &e2e{t: t, bin: bin, repo: repo, env: env}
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
	if syscall.Kill(-pgid, 0) != nil {
		t.Fatalf("service group died with the owner; the test needs it orphaned")
	}

	if out, code := x.run("down"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && syscall.Kill(-pgid, 0) == nil {
		time.Sleep(50 * time.Millisecond)
	}
	if syscall.Kill(-pgid, 0) == nil {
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
