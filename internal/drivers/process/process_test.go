package process

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/osproc"
)

func service(t *testing.T, name, script string) drivers.Service {
	t.Helper()
	dir := t.TempDir()
	return drivers.Service{
		Name:    name,
		EnvID:   "01TESTENV",
		Run:     []string{"/bin/sh", "-c", script},
		Dir:     dir,
		Env:     []string{"PATH=/usr/bin:/bin", "FOO=bar"},
		LogPath: filepath.Join(dir, ".spwn", "logs", name+".log"),
	}
}

func start(t *testing.T, d *Driver, svc drivers.Service) drivers.Status {
	t.Helper()
	st, err := d.Start(context.Background(), svc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = osproc.SignalGroup(st.PGID, syscall.SIGKILL) })
	return st
}

func readLog(t *testing.T, svc drivers.Service) string {
	t.Helper()
	b, err := os.ReadFile(svc.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	var b []byte
	waitFor(t, path, func() bool {
		var err error
		b, err = os.ReadFile(path)
		return err == nil && len(bytes.TrimSpace(b)) > 0
	})
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	d := New()
	svc := service(t, "api", `echo "started FOO=$FOO"; exec sleep 30`)
	st := start(t, d, svc)
	if st.State != drivers.ServiceRunning || st.PID <= 0 || st.PGID != st.PID || st.StartTime.IsZero() {
		t.Fatalf("Start status %+v", st)
	}
	if got, _ := d.Status(ctx, svc); got.State != drivers.ServiceRunning {
		t.Fatalf("Status %+v", got)
	}
	waitFor(t, "log line", func() bool { return strings.Contains(readLog(t, svc), "started FOO=bar") })
	if err := d.Stop(ctx, svc); err != nil {
		t.Fatal(err)
	}
	if osproc.GroupAlive(st.PGID) {
		t.Fatal("group alive after Stop")
	}
	if err := d.Stop(ctx, svc); err != nil {
		t.Fatalf("second Stop: %v", err)
	}

	t.Run("log is appended across starts", func(t *testing.T) {
		start(t, d, svc)
		waitFor(t, "second log line", func() bool { return strings.Count(readLog(t, svc), "started") == 2 })
		if err := d.Stop(ctx, svc); err != nil {
			t.Fatal(err)
		}
	})
}

func TestExitCodes(t *testing.T) {
	tests := []struct {
		name      string
		script    string
		wantCode  int
		wantState drivers.ServiceState
	}{
		{name: "clean exit", script: "exit 0", wantCode: 0, wantState: drivers.ServiceStopped},
		{name: "failure", script: "exit 3", wantCode: 3, wantState: drivers.ServiceFailed},
		{name: "killed", script: "kill -KILL $$", wantCode: 128 + 9, wantState: drivers.ServiceFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := New()
			svc := service(t, "svc", tt.script)
			start(t, d, svc)
			code, err := d.Wait(context.Background(), svc)
			if err != nil || code != tt.wantCode {
				t.Fatalf("Wait = %d, %v; want %d", code, err, tt.wantCode)
			}
			st, _ := d.Status(context.Background(), svc)
			if st.State != tt.wantState || !strings.Contains(st.Message, strconv.Itoa(tt.wantCode)) {
				t.Fatalf("Status %+v", st)
			}
		})
	}
}

func TestWaitHonoursContext(t *testing.T) {
	d := New()
	svc := service(t, "svc", "exec sleep 30")
	start(t, d, svc)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := d.Wait(ctx, svc); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait = %v", err)
	}
	if _, err := New().Wait(context.Background(), svc); err == nil {
		t.Fatal("Wait on a service the driver did not start succeeded")
	}
}

func TestStop(t *testing.T) {
	tests := []struct {
		name        string
		script      string
		signal      string
		timeout     time.Duration
		grandchild  bool
		minElapsed  time.Duration
		maxElapsed  time.Duration
		logContains string
	}{
		{name: "sigterm", script: "exec sleep 30", maxElapsed: 2 * time.Second},
		{name: "ignores sigterm escalates", script: "trap '' TERM; echo ready; sleep 30; sleep 30", timeout: 400 * time.Millisecond,
			minElapsed: 400 * time.Millisecond, maxElapsed: 4 * time.Second},
		{name: "grandchild stopped", script: "sleep 30 & echo $! > gc.pid; wait", grandchild: true, maxElapsed: 2 * time.Second},
		{name: "custom stop signal", script: `trap 'echo got INT; exit 0' INT; echo ready; while :; do sleep 0.05; done`,
			signal: "SIGINT", maxElapsed: 2 * time.Second, logContains: "got INT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := New()
			svc := service(t, "svc", tt.script)
			svc.StopSignal, svc.StopTimeout = tt.signal, tt.timeout
			st := start(t, d, svc)
			gc := 0
			if tt.grandchild {
				gc = readPid(t, filepath.Join(svc.Dir, "gc.pid"))
			} else if strings.Contains(tt.script, "ready") {
				waitFor(t, "ready", func() bool { return strings.Contains(readLog(t, svc), "ready") })
			}
			began := time.Now()
			if err := d.Stop(context.Background(), svc); err != nil {
				t.Fatal(err)
			}
			el := time.Since(began)
			if el < tt.minElapsed || el > tt.maxElapsed {
				t.Fatalf("Stop took %v, want %v..%v", el, tt.minElapsed, tt.maxElapsed)
			}
			if osproc.GroupAlive(st.PGID) {
				t.Fatal("group alive after Stop")
			}
			if gc != 0 && pidAlive(gc) {
				t.Fatalf("grandchild %d survived Stop", gc)
			}
			if tt.logContains != "" && !strings.Contains(readLog(t, svc), tt.logContains) {
				t.Fatalf("log %q lacks %q", readLog(t, svc), tt.logContains)
			}
		})
	}
}

// TestStopFromAnotherProcess covers `spwn down` from a second shell: a fresh
// Driver knows the service only through the identity in the registry.
func TestStopFromAnotherProcess(t *testing.T) {
	ctx := context.Background()

	t.Run("live service", func(t *testing.T) {
		owner := New()
		svc := service(t, "svc", "exec sleep 30")
		st := start(t, owner, svc)
		other := svc
		other.ID = osproc.Identity{PID: st.PID, PGID: st.PGID, StartTime: st.StartTime}
		if got, _ := New().Status(ctx, other); got.State != drivers.ServiceRunning {
			t.Fatalf("Status via identity %+v", got)
		}
		if err := New().Stop(ctx, other); err != nil {
			t.Fatal(err)
		}
		if code, _ := owner.Wait(ctx, svc); code != 128+int(syscall.SIGTERM) {
			t.Fatalf("owner saw exit %d", code)
		}
		if got, _ := New().Status(ctx, other); got.State != drivers.ServiceStopped {
			t.Fatalf("Status after stop %+v", got)
		}
	})

	t.Run("reused pid is left alone", func(t *testing.T) {
		owner := New()
		svc := service(t, "svc", "exec sleep 30")
		st := start(t, owner, svc)
		stale := svc
		stale.ID = osproc.Identity{PID: st.PID, PGID: st.PGID, StartTime: st.StartTime.Add(-time.Hour)}
		if got, _ := New().Status(ctx, stale); got.State != drivers.ServiceStopped {
			t.Fatalf("stale identity reported %+v", got)
		}
		if err := New().Stop(ctx, stale); err != nil {
			t.Fatal(err)
		}
		if !osproc.GroupAlive(st.PGID) {
			t.Fatal("Stop with a stale identity killed an unrelated process")
		}
		if err := New().Pause(ctx, stale); err == nil {
			t.Fatal("Pause with a stale identity succeeded")
		}
	})

	t.Run("orphans of a dead leader are stopped", func(t *testing.T) {
		owner := New()
		svc := service(t, "svc", "sleep 30 & echo $! > gc.pid; exit 0")
		st := start(t, owner, svc)
		gc := readPid(t, filepath.Join(svc.Dir, "gc.pid"))
		owner.Wait(ctx, svc)
		if !pidAlive(gc) {
			t.Fatal("test setup: grandchild already gone")
		}
		other := svc
		other.ID = osproc.Identity{PID: st.PID, PGID: st.PGID, StartTime: st.StartTime}
		if err := New().Stop(ctx, other); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "orphan to exit", func() bool { return !osproc.GroupAlive(st.PGID) })
	})

	t.Run("never started", func(t *testing.T) {
		svc := service(t, "svc", "true")
		if err := New().Stop(ctx, svc); err != nil {
			t.Fatalf("Stop of an unknown service: %v", err)
		}
		if got, _ := New().Status(ctx, svc); got.State != drivers.ServiceStopped {
			t.Fatalf("Status %+v", got)
		}
	})
}

func TestPauseResume(t *testing.T) {
	ctx := context.Background()
	d := New()
	svc := service(t, "ticker", "while :; do echo t; sleep 0.02; done")
	start(t, d, svc)
	size := func() int { return len(readLog(t, svc)) }
	waitFor(t, "first ticks", func() bool { return size() > 0 })
	if err := d.Pause(ctx, svc); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	frozen := size()
	time.Sleep(250 * time.Millisecond)
	if size() != frozen {
		t.Fatal("paused service kept writing")
	}
	if err := d.Resume(ctx, svc); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "ticks after resume", func() bool { return size() > frozen })

	t.Run("stop while paused", func(t *testing.T) {
		if err := d.Pause(ctx, svc); err != nil {
			t.Fatal(err)
		}
		if err := d.Stop(ctx, svc); err != nil {
			t.Fatal(err)
		}
		if err := d.Resume(ctx, svc); err == nil {
			t.Fatal("Resume of a stopped service succeeded")
		}
	})
}

func TestExec(t *testing.T) {
	ctx := context.Background()
	d := New()
	svc := service(t, "api", "true")
	tests := []struct {
		name       string
		argv       []string
		stdin      string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "output and code", argv: []string{"/bin/sh", "-c", "echo out $FOO; echo err >&2; exit 2"},
			wantCode: 2, wantStdout: "out bar\n", wantStderr: "err\n"},
		{name: "stdin", argv: []string{"cat"}, stdin: "abc", wantStdout: "abc"},
		{name: "runs in service dir", argv: []string{"/bin/sh", "-c", "test -d .spwn || mkdir .spwn; pwd -P"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			req := drivers.ExecRequest{Argv: tt.argv, Stdout: &out, Stderr: &errb}
			if tt.stdin != "" {
				req.Stdin = strings.NewReader(tt.stdin)
			}
			code, err := d.Exec(ctx, svc, req)
			if err != nil || code != tt.wantCode {
				t.Fatalf("Exec = %d, %v", code, err)
			}
			if tt.name == "runs in service dir" {
				real, _ := filepath.EvalSymlinks(svc.Dir)
				if strings.TrimSpace(out.String()) != real {
					t.Fatalf("pwd %q want %q", out.String(), real)
				}
				return
			}
			if out.String() != tt.wantStdout || errb.String() != tt.wantStderr {
				t.Fatalf("stdout %q stderr %q", out.String(), errb.String())
			}
		})
	}

	t.Run("cancelled", func(t *testing.T) {
		cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		began := time.Now()
		_, err := d.Exec(cctx, svc, drivers.ExecRequest{Argv: []string{"sleep", "30"}})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 4*time.Second {
			t.Fatalf("Exec = %v after %v", err, time.Since(began))
		}
	})
	t.Run("no command", func(t *testing.T) {
		if _, err := d.Exec(ctx, svc, drivers.ExecRequest{}); err == nil {
			t.Fatal("empty Exec succeeded")
		}
	})
}

func TestStartErrors(t *testing.T) {
	d := New()
	ctx := context.Background()
	svc := service(t, "x", "true")
	noRun := svc
	noRun.Run = nil
	noLog := svc
	noLog.LogPath = ""
	missing := svc
	missing.Run = []string{"/nonexistent/bin"}
	for name, s := range map[string]drivers.Service{"no command": noRun, "no log": noLog, "missing binary": missing} {
		t.Run(name, func(t *testing.T) {
			if _, err := d.Start(ctx, s); err == nil {
				t.Fatal("Start succeeded")
			}
		})
	}
}
