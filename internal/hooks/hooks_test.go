package hooks

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var baseEnv = []string{"PATH=/usr/bin:/bin"}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMatch(t *testing.T) {
	tests := []struct {
		pat, name string
		want      bool
	}{
		{"go.sum", "go.sum", true},
		{"db/migrations/**", "db/migrations/001.sql", true},
		{"db/migrations/**", "db/migrations/sub/002.sql", true},
		{"db/migrations/**", "db/seeds/x.sql", false},
		{"**/*.go", "main.go", true},
		{"**/*.go", "cmd/api/main.go", true},
		{"**/*.go", "cmd/api/main.go.bak", false},
		{"cmd/*/main.go", "cmd/api/main.go", true},
		{"cmd/*/main.go", "cmd/a/b/main.go", false},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"[ab].txt", "a.txt", true},
	}
	for _, tt := range tests {
		t.Run(tt.pat+" "+tt.name, func(t *testing.T) {
			if got := match(strings.Split(tt.pat, "/"), strings.Split(tt.name, "/")); got != tt.want {
				t.Fatalf("match = %v", got)
			}
		})
	}
}

func TestInputsHash(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.sum", "a v1\n")
	write(t, root, "db/migrations/001.sql", "create table a;\n")
	write(t, root, "db/migrations/sub/002.sql", "create table b;\n")
	write(t, root, "db/seeds/dev.yaml", "rows: 1\n")
	globs := []string{"go.sum", "db/migrations/**"}
	base, err := InputsHash(root, globs, "go run ./cmd/migrate up")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		mutate func(t *testing.T)
		globs  []string
		run    string
		same   bool
	}{
		{name: "unchanged", same: true},
		{name: "glob order irrelevant", globs: []string{"db/migrations/**", "go.sum"}, same: true},
		{name: "unmatched glob contributes nothing", globs: append([]string{"nothing/**", "missing.txt"}, globs...), same: true},
		{name: "mtime only", same: true, mutate: func(t *testing.T) {
			later := time.Now().Add(time.Hour)
			os.Chtimes(filepath.Join(root, "go.sum"), later, later)
		}},
		{name: "unrelated file changes", same: true, mutate: func(t *testing.T) { write(t, root, "db/seeds/dev.yaml", "rows: 2\n") }},
		{name: "run string changes", run: "go run ./cmd/migrate up --all", same: false},
		{name: "nested input changes", same: false, mutate: func(t *testing.T) { write(t, root, "db/migrations/sub/002.sql", "create table c;\n") }},
		{name: "input added", same: false, mutate: func(t *testing.T) { write(t, root, "db/migrations/003.sql", "x") }},
		{name: "literal directory covers its files", globs: []string{"go.sum", "db/migrations"}, same: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Each case starts from the original tree.
			write(t, root, "go.sum", "a v1\n")
			write(t, root, "db/migrations/sub/002.sql", "create table b;\n")
			os.Remove(filepath.Join(root, "db/migrations/003.sql"))
			if tt.mutate != nil {
				tt.mutate(t)
			}
			g, run := globs, "go run ./cmd/migrate up"
			if tt.globs != nil {
				g = tt.globs
			}
			if tt.run != "" {
				run = tt.run
			}
			got, err := InputsHash(root, g, run)
			if err != nil {
				t.Fatal(err)
			}
			if (got == base) != tt.same {
				t.Fatalf("hash same = %v, want %v", got == base, tt.same)
			}
		})
	}
}

func TestInputsHashRejectsEscapes(t *testing.T) {
	for _, g := range []string{"/etc/passwd", "../secret", "a/../../b", "."} {
		if _, err := InputsHash(t.TempDir(), []string{g}, "x"); err == nil {
			t.Errorf("glob %q accepted", g)
		}
	}
}

// counterHook appends a line to count.txt each time it runs.
func counterHook(name string, inputs ...string) Hook {
	return Hook{Name: name, Run: "echo ran >> count.txt", Inputs: inputs}
}

func runs(t *testing.T, root string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "count.txt"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "ran")
}

func newOpts(root string) Options {
	return Options{Env: baseEnv, Worktree: root, HashDir: filepath.Join(root, ".spwn", "hooks"), Phase: "create"}
}

func TestRunSkipsUnchangedInputs(t *testing.T) {
	root := t.TempDir()
	write(t, root, "package-lock.json", "v1")
	ctx := context.Background()
	r := NewRunner()
	h := counterHook("npm ci", "package-lock.json")

	steps := []struct {
		name        string
		before      func()
		hook        Hook
		wantRuns    int
		wantSkipped bool
	}{
		{name: "first up runs", hook: h, wantRuns: 1},
		{name: "second up skips", hook: h, wantRuns: 1, wantSkipped: true},
		{name: "input change runs", before: func() { write(t, root, "package-lock.json", "v2") }, hook: h, wantRuns: 2},
		{name: "then skips again", hook: h, wantRuns: 2, wantSkipped: true},
		{name: "run string change runs", hook: Hook{Name: "npm ci", Run: "echo ran >> count.txt # v2", Inputs: h.Inputs}, wantRuns: 3},
		{name: "hook without inputs always runs", hook: counterHook("always"), wantRuns: 4},
		{name: "and again", hook: counterHook("always"), wantRuns: 5},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			if st.before != nil {
				st.before()
			}
			res, err := r.Run(ctx, []Hook{st.hook}, newOpts(root))
			if err != nil {
				t.Fatal(err)
			}
			if len(res) != 1 || res[0].Skipped != st.wantSkipped {
				t.Fatalf("results %+v, want skipped=%v", res, st.wantSkipped)
			}
			if got := runs(t, root); got != st.wantRuns {
				t.Fatalf("hook ran %d times, want %d", got, st.wantRuns)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(root, ".spwn", "hooks", "create.npm_ci.hash")); err != nil {
		t.Fatalf("hash file not at <phase>.<name>.hash: %v", err)
	}
}

func TestFailedHookRecordsNoHash(t *testing.T) {
	root := t.TempDir()
	write(t, root, "in.txt", "x")
	r := NewRunner()
	h := Hook{Name: "flaky", Run: "echo ran >> count.txt; exit 1", Inputs: []string{"in.txt"}, OnFail: OnFailWarn}
	for i := 1; i <= 2; i++ {
		res, err := r.Run(context.Background(), []Hook{h}, newOpts(root))
		if err != nil {
			t.Fatal(err)
		}
		if !res[0].Warned || res[0].Skipped || res[0].ExitCode != 1 {
			t.Fatalf("result %+v", res[0])
		}
		if runs(t, root) != i {
			t.Fatalf("a failed hook was skipped on re-run")
		}
	}
}

func TestRunEnvironmentAndDir(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	opts := newOpts(root)
	opts.Phase = "provision"
	opts.Env = append(append([]string{}, baseEnv...), "A=base", "B=base")
	opts.Log = &log
	h := Hook{Name: "env", Run: `echo "phase=$SPWN_PHASE a=$A b=$B pwd=$(pwd -P)"`, Dir: "sub", Env: []string{"B=hook"}}
	if _, err := NewRunner().Run(context.Background(), []Hook{h}, opts); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(filepath.Join(root, "sub"))
	want := "phase=provision a=base b=hook pwd=" + real + "\n"
	if log.String() != want {
		t.Fatalf("output %q\nwant   %q", log.String(), want)
	}
}

func TestRunOnFail(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name      string
		onFail    OnFail
		wantErr   bool
		wantRuns  int
		wantWarn  bool
		wantCount int
	}{
		{name: "abort stops", onFail: OnFailAbort, wantErr: true, wantCount: 1},
		{name: "default is abort", onFail: "", wantErr: true, wantCount: 1},
		{name: "warn continues", onFail: OnFailWarn, wantWarn: true, wantCount: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			os.Remove(filepath.Join(root, "count.txt"))
			hooks := []Hook{
				{Name: "broken", Run: "echo first line; echo boom >&2; exit 4", OnFail: tt.onFail},
				counterHook("after"),
			}
			res, err := NewRunner().Run(context.Background(), hooks, newOpts(root))
			if tt.wantErr {
				var he *Error
				if !errors.As(err, &he) {
					t.Fatalf("err = %v, want *Error", err)
				}
				if he.Hook != "broken" || he.ExitCode != 4 || !strings.Contains(he.Error(), "exit status 4") {
					t.Fatalf("error %+v / %q", he, he.Error())
				}
				if strings.Join(he.Tail, "|") != "first line|boom" {
					t.Fatalf("tail %q", he.Tail)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if len(res) != tt.wantCount {
				t.Fatalf("%d results, want %d", len(res), tt.wantCount)
			}
			if res[0].Warned != tt.wantWarn {
				t.Fatalf("warned = %v", res[0].Warned)
			}
			wantRuns := 0
			if !tt.wantErr {
				wantRuns = 1
			}
			if got := runs(t, root); got != wantRuns {
				t.Fatalf("later hook ran %d times, want %d", got, wantRuns)
			}
		})
	}
}

func TestErrorTailKeepsLastLines(t *testing.T) {
	root := t.TempDir()
	h := Hook{Name: "noisy", Run: "i=1; while [ $i -le 50 ]; do echo line $i; i=$((i+1)); done; printf 'no newline'; exit 1"}
	_, err := NewRunner().Run(context.Background(), []Hook{h}, newOpts(root))
	var he *Error
	if !errors.As(err, &he) {
		t.Fatalf("err = %v", err)
	}
	if len(he.Tail) != tailLines || he.Tail[0] != "line 32" || he.Tail[len(he.Tail)-1] != "no newline" {
		t.Fatalf("tail has %d lines: first %q last %q", len(he.Tail), he.Tail[0], he.Tail[len(he.Tail)-1])
	}
}

func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestRunTimeoutKillsGroup(t *testing.T) {
	root := t.TempDir()
	h := Hook{Name: "slow", Run: "sleep 30 & echo $! > bg.pid; sleep 30", Timeout: 300 * time.Millisecond}
	start := time.Now()
	res, err := NewRunner().Run(context.Background(), []Hook{h}, newOpts(root))
	var he *Error
	if !errors.As(err, &he) || !strings.Contains(he.Error(), "timed out") {
		t.Fatalf("err = %v, want a timeout *Error", err)
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("timeout took %v", el)
	}
	if len(res) != 1 || res[0].ExitCode == 0 {
		t.Fatalf("results %+v", res)
	}
	if bg := readPid(t, filepath.Join(root, "bg.pid")); pidAlive(bg) {
		t.Fatalf("background process %d of a timed-out hook survived", bg)
	}
}

func TestRunTimeoutWithWarnContinues(t *testing.T) {
	root := t.TempDir()
	hooks := []Hook{
		{Name: "slow", Run: "sleep 30", Timeout: 200 * time.Millisecond, OnFail: OnFailWarn},
		counterHook("after"),
	}
	res, err := NewRunner().Run(context.Background(), hooks, newOpts(root))
	if err != nil {
		t.Fatal(err)
	}
	if !res[0].Warned || runs(t, root) != 1 {
		t.Fatalf("results %+v runs %d", res, runs(t, root))
	}
}

func TestRunCancelled(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	hooks := []Hook{{Name: "long", Run: "echo $$ > hook.pid; sleep 30", OnFail: OnFailWarn}, counterHook("never")}
	start := time.Now()
	_, err := NewRunner().Run(ctx, hooks, newOpts(root))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled even with on_fail=warn", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("cancel did not stop the hook promptly")
	}
	if runs(t, root) != 0 {
		t.Fatal("a hook ran after cancellation")
	}
	if pid := readPid(t, filepath.Join(root, "hook.pid")); pidAlive(pid) {
		t.Fatalf("cancelled hook %d still running", pid)
	}
}

func TestBackgroundProcessDoesNotLeakOrBlock(t *testing.T) {
	root := t.TempDir()
	h := Hook{Name: "spawns", Run: "sleep 30 & echo $! > bg.pid; echo done"}
	var log bytes.Buffer
	opts := newOpts(root)
	opts.Log = &syncWriter{w: &log}
	start := time.Now()
	if _, err := NewRunner().Run(context.Background(), []Hook{h}, opts); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("Run blocked %v on a background process", el)
	}
	if bg := readPid(t, filepath.Join(root, "bg.pid")); pidAlive(bg) {
		t.Fatalf("background process %d left behind by a hook", bg)
	}
	if !strings.Contains(log.String(), "done") {
		t.Fatalf("output lost: %q", log.String())
	}
}

func TestReport(t *testing.T) {
	root := t.TempDir()
	write(t, root, "in.txt", "x")
	opts := newOpts(root)
	var got []Result
	opts.Report = func(r Result) { got = append(got, r) }
	hooks := []Hook{counterHook("a", "in.txt"), counterHook("b")}
	NewRunner().Run(context.Background(), hooks, opts)
	got = nil
	NewRunner().Run(context.Background(), hooks, opts)
	if len(got) != 2 || got[0].Name != "a" || !got[0].Skipped || got[1].Skipped {
		t.Fatalf("reports %+v", got)
	}
}

func TestStartFailure(t *testing.T) {
	opts := newOpts(t.TempDir())
	opts.Shell = []string{"/nonexistent/shell", "-c"}
	_, err := NewRunner().Run(context.Background(), []Hook{{Name: "x", Run: "true"}}, opts)
	var he *Error
	if err == nil || errors.As(err, &he) {
		t.Fatalf("err = %v, want a start error", err)
	}
}

type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
