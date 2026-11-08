package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/api"
)

// verbs is every verb the skeleton must recognise, as it appears in usage.
var verbs = []string{
	"up", "down", "fork", "reset", "snapshot", "status", "logs", "list", "check",
	"init", "doctor", "install", "mcp", "daemon", "worktree create", "worktree remove", "proxy",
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
	"fork": true, "snapshot": true, "reset": true}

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
		{"global", []string{"--json", "doctor"}, "doctor"},
		{"after verb", []string{"init", "--json"}, "init"},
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
