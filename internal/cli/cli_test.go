package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/config"
)

// verbs is every verb the skeleton must recognise, as it appears in usage.
var verbs = []string{
	"up", "down", "fork", "reset", "snapshot", "status", "logs", "list", "check",
	"init", "doctor", "install", "mcp", "daemon", "worktree create", "worktree remove", "proxy",
	"job list", "job attach", "job cancel", "lock", "unlock", "version",
}

// TestMain points every XDG directory at a temporary one so no test here reads or writes the user's real spwn
// state or reaches their daemon.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "spwn-cli-test")
	if err != nil {
		panic(err)
	}
	for _, k := range []string{"XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "XDG_CACHE_HOME"} {
		_ = os.Setenv(k, filepath.Join(dir, strings.ToLower(k)))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(context.Background(), args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestHelpListsAllVerbs(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, _ := run(t, args...)
			if code != ExitOK {
				t.Fatalf("exit = %d, want %d", code, ExitOK)
			}
			for _, v := range verbs {
				if !strings.Contains(stdout, "  "+v+" ") && !strings.Contains(stdout, "  "+v+"\t") {
					t.Errorf("usage does not list %q:\n%s", v, stdout)
				}
			}
		})
	}
}

// implemented lists verbs that have behavior and are tested in their own files.
var implemented = map[string]bool{"check": true, "up": true, "down": true, "status": true, "list": true, "logs": true,
	"fork": true, "snapshot": true, "reset": true, "doctor": true, "daemon": true, "proxy": true,
	"job list": true, "job attach": true, "job cancel": true, "lock": true, "unlock": true, "mcp": true, "install": true,
	"init": true, "version": true}

func TestVerbsReturnNotImplemented(t *testing.T) {
	for _, v := range verbs {
		if implemented[v] {
			continue
		}
		t.Run(v, func(t *testing.T) {
			code, stdout, stderr := run(t, strings.Fields(v)...)
			if code != ExitNotImplemented {
				t.Fatalf("exit = %d, want %d (stderr %q)", code, ExitNotImplemented, stderr)
			}
			if !strings.Contains(stderr, "spwn: "+v+": not implemented") {
				t.Errorf("stderr = %q, want it to say %q is not implemented", stderr, v)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty without --json", stdout)
			}
		})
	}
}

func TestJSONFlag(t *testing.T) {
	cases := []struct {
		name string
		args []string
		verb string
	}{
		{"global", []string{"--json", "worktree", "remove"}, "worktree remove"},
		{"after verb", []string{"worktree", "remove", "--json"}, "worktree remove"},
		{"after subcommand", []string{"worktree", "create", "--json"}, "worktree create"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := run(t, tc.args...)
			if code != ExitNotImplemented {
				t.Fatalf("exit = %d, want %d", code, ExitNotImplemented)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want empty with --json", stderr)
			}
			var resp api.Response
			if err := json.Unmarshal([]byte(stdout), &resp); err != nil {
				t.Fatalf("stdout is not one JSON document: %v\n%s", err, stdout)
			}
			if resp.Error == nil || resp.Error.Code != api.CodeNotImplemented {
				t.Fatalf("error = %+v, want code %q", resp.Error, api.CodeNotImplemented)
			}
			if !strings.Contains(resp.Error.Message, tc.verb) {
				t.Errorf("message = %q, want it to name %q", resp.Error.Message, tc.verb)
			}
		})
	}
}

func TestUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"no arguments", nil},
		{"unknown command", []string{"frobnicate"}},
		{"unknown flag", []string{"up", "--bogus"}},
		{"worktree without subcommand", []string{"worktree"}},
		{"worktree unknown subcommand", []string{"worktree", "prune"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := run(t, tc.args...)
			if code != ExitUsage {
				t.Fatalf("exit = %d, want %d", code, ExitUsage)
			}
			if stderr == "" {
				t.Error("stderr is empty, want a usage message")
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
		})
	}
}

func TestStdinIsNotRead(t *testing.T) {
	// Verbs must not consume stdin while unimplemented: hooks pipe JSON in.
	r := &countingReader{Reader: strings.NewReader(`{"session_id":"x"}`)}
	Run(context.Background(), []string{"worktree", "create"}, r, io.Discard, io.Discard)
	if r.n != 0 {
		t.Fatalf("read %d bytes of stdin, want 0", r.n)
	}
}

type countingReader struct {
	io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.n += n
	return n, err
}

// TestDaemonVerbsWithoutDaemon checks the verbs that only talk to a running daemon fail cleanly instead of
// starting one.
func TestDaemonVerbsWithoutDaemon(t *testing.T) {
	for _, args := range [][]string{{"job", "list"}, {"job", "cancel", "x"}, {"proxy", "routes"}, {"daemon", "status"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, _, stderr := run(t, args...)
			if code != ExitError || !strings.Contains(stderr, "no spwn daemon is running") {
				t.Errorf("exit %d, stderr %q", code, stderr)
			}
		})
	}
	if code, _, stderr := run(t, "daemon", "stop"); code != ExitOK {
		t.Errorf("daemon stop with none running: %d %q", code, stderr)
	}
	if code, _, _ := run(t, "proxy"); code != ExitUsage {
		t.Errorf("bare proxy: exit %d, want usage", code)
	}
}

// TestDoctorCleanState runs the doctor check on an empty state directory.
func TestDoctorCleanState(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no docker: unit tests never reach the real container runtime
	code, stdout, stderr := run(t, "doctor", "--json")
	var rep struct {
		OK       bool `json:"ok"`
		Findings []struct {
			Kind     string `json:"kind"`
			Severity string `json:"severity"`
		} `json:"findings"`
	}
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("doctor --json: %v\n%s\n%s", err, stdout, stderr)
	}
	if code != ExitOK || !rep.OK {
		t.Errorf("exit %d, ok=%v on a clean state\n%s", code, rep.OK, stdout)
	}
	for _, f := range rep.Findings {
		if f.Severity == "error" && f.Kind != "host" {
			t.Errorf("clean state reported %+v", f)
		}
	}
}

func TestUnlockWithoutDaemonIsANoOp(t *testing.T) {
	code, stdout, stderr := run(t, "unlock", "--json", "--detach")
	if code != ExitOK {
		t.Fatalf("exit = %d (stderr %q)", code, stderr)
	}
	var res struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil || res.State != "none" {
		t.Fatalf("stdout = %q, %v", stdout, err)
	}
}

func TestLockStatusAndForegroundWarning(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "spwn.yaml"), []byte("version: 1\nname: lk\nlimits:\n  active: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	code, stdout, stderr := run(t, "lock", "status", "--json")
	if code != ExitOK {
		t.Fatalf("lock status: %d %q", code, stderr)
	}
	var v struct {
		Project string `json:"project"`
		Active  int    `json:"active"`
		Holders []any  `json:"holders"`
		Queue   []any  `json:"queue"`
	}
	if err := json.Unmarshal([]byte(stdout), &v); err != nil || v.Project != "lk" || v.Active != 1 || v.Holders == nil || v.Queue == nil {
		t.Fatalf("lock status = %q %v", stdout, err)
	}
	code, stdout, _ = run(t, "lock", "status")
	if code != ExitOK || !strings.Contains(stdout, "env lock of lk: active = 1") {
		t.Errorf("lock status text = %q", stdout)
	}
	if code, _, stderr := run(t, "lock", "--foreground"); code != ExitUsage || !strings.Contains(stderr, "daemon") {
		t.Errorf("lock --foreground: %d %q", code, stderr)
	}
	if code, _, stderr := run(t, "lock", "--timeout", "soon"); code != ExitUsage || !strings.Contains(stderr, "--timeout") {
		t.Errorf("lock --timeout soon: %d %q", code, stderr)
	}
	spec := &config.Spec{Limits: config.Limits{Active: 2}}
	if w := lockWarning(spec); !strings.Contains(w, "ignores the env lock") || !strings.Contains(w, "limits.active: 2") {
		t.Errorf("warning = %q", w)
	}
	if w := lockWarning(&config.Spec{}); w != "" {
		t.Errorf("warning with the lock off = %q", w)
	}
}

func TestInstallTwiceAndMCPOverStdio(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "spwn.yaml"), []byte("version: 1\nname: inst\nlimits:\n  active: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	code, stdout, stderr := run(t, "install", "--json")
	if code != ExitOK || !strings.Contains(stdout, "settings.json") || !strings.Contains(stdout, ".mcp.json") {
		t.Fatalf("install: %d %s %s", code, stdout, stderr)
	}
	first, _ := os.ReadFile(filepath.Join(dir, ".claude", "settings.json"))
	code, stdout, _ = run(t, "install")
	second, _ := os.ReadFile(filepath.Join(dir, ".claude", "settings.json"))
	if code != ExitOK || !strings.Contains(stdout, "already installed") || string(first) != string(second) {
		t.Errorf("second install: %d %q", code, stdout)
	}

	// spwn mcp in a worktree without an env: it answers, lists the lock tools (active = 1) and says how to scope it.
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n" +
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"env_status"}}` + "\n")
	var out, errOut bytes.Buffer
	if code := runMCPOn(context.Background(), nil, in, &out, &errOut); code != ExitOK {
		t.Fatalf("mcp: %d %s", code, errOut.String())
	}
	s := out.String()
	if !strings.Contains(s, `"env_lock"`) || !strings.Contains(s, `"env_unlock"`) || !strings.Contains(s, `"isError":true`) ||
		!strings.Contains(s, "SPWN_ENV_ID") {
		t.Errorf("mcp output:\n%s", s)
	}
}

// TestLegacyFileHint: a worktree with only a spwn.toml gets the PRD 017 conversion hint from every verb that looks
// for the file, not only from check (found by the e2e validation).
func TestLegacyFileHint(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "spwn.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	const hint = "it has a spwn.toml, but spwn reads spwn.yaml"
	code, stdout, stderr := run(t, "status")
	if code != ExitOK || !strings.Contains(stdout, "no env for this worktree") || !strings.Contains(stderr, hint) {
		t.Errorf("status = %d %q %q", code, stdout, stderr)
	}
	code, _, stderr = run(t, "up")
	if code != ExitUsage || !strings.Contains(stderr, hint) {
		t.Errorf("up = %d %q", code, stderr)
	}
}
