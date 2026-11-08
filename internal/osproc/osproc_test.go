package osproc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestMain doubles as a fake service: with SPWN_TEST_HELPER set, the test
// binary runs the comma-separated modes in it instead of the tests.
func TestMain(m *testing.M) {
	if modes := os.Getenv("SPWN_TEST_HELPER"); modes != "" {
		helper(strings.Split(modes, ","))
		return
	}
	os.Exit(m.Run())
}

func helper(modes []string) {
	for _, mode := range modes {
		name, arg, _ := strings.Cut(mode, ":")
		switch name {
		case "log":
			fmt.Println(arg)
		case "printenv":
			fmt.Printf("%s=%q\n", arg, os.Getenv(arg))
		case "ignoreterm":
			signal.Ignore(syscall.SIGTERM)
		case "listen":
			ln, err := net.Listen("tcp", "127.0.0.1:"+arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(9)
			}
			defer ln.Close()
		case "tick":
			go func() {
				for i := 0; ; i++ {
					fmt.Println("tick", i)
					time.Sleep(10 * time.Millisecond)
				}
			}()
		case "grandchild":
			c := exec.Command(os.Args[0])
			c.Env = append(os.Environ(), "SPWN_TEST_HELPER=ignoreterm,sleep")
			if err := c.Start(); err != nil {
				os.Exit(8)
			}
			_ = os.WriteFile(arg, []byte(strconv.Itoa(c.Process.Pid)), 0o644)
		case "exit":
			n, _ := strconv.Atoi(arg)
			os.Exit(n)
		case "sleep":
		}
	}
	time.Sleep(time.Hour)
}

func helperCmd(t *testing.T, modes string, out *os.File) Command {
	t.Helper()
	return Command{
		Path:   os.Args[0],
		Env:    []string{"SPWN_TEST_HELPER=" + modes},
		Dir:    t.TempDir(),
		Stdout: out,
		Stderr: out,
	}
}

func logFile(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "out.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func readFile(t *testing.T, f *os.File) string {
	t.Helper()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func cleanupGroup(t *testing.T, pgid int) {
	t.Cleanup(func() { _ = SignalGroup(pgid, syscall.SIGKILL) })
}

func TestStartAndWait(t *testing.T) {
	tests := []struct {
		name     string
		modes    string
		wantCode int
		wantOut  string
	}{
		{name: "success", modes: "log:hello,exit:0", wantCode: 0, wantOut: "hello\n"},
		{name: "failure", modes: "log:oops,exit:3", wantCode: 3, wantOut: "oops\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := logFile(t)
			p, err := Start(helperCmd(t, tt.modes, out))
			if err != nil {
				t.Fatal(err)
			}
			if p.ID.PID <= 0 || p.ID.PGID != p.ID.PID || p.ID.StartTime.IsZero() {
				t.Fatalf("bad identity %+v", p.ID)
			}
			code, err := p.Wait()
			if err != nil || code != tt.wantCode {
				t.Fatalf("Wait = %d, %v; want %d", code, err, tt.wantCode)
			}
			if got := readFile(t, out); got != tt.wantOut {
				t.Fatalf("output %q want %q", got, tt.wantOut)
			}
			select {
			case <-p.Done():
			default:
				t.Fatal("Done not closed after Wait")
			}
		})
	}
}

func TestWaitConcurrent(t *testing.T) {
	p, err := Start(helperCmd(t, "exit:7", nil))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, err := p.Wait(); code != 7 || err != nil {
				t.Errorf("Wait = %d, %v", code, err)
			}
		}()
	}
	wg.Wait()
}

func TestSignaledExitCode(t *testing.T) {
	p, err := Start(helperCmd(t, "sleep", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := SignalGroup(p.ID.PGID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if code, _ := p.Wait(); code != 128+int(syscall.SIGKILL) {
		t.Fatalf("exit code %d, want %d", code, 128+int(syscall.SIGKILL))
	}
}

func TestEnvironmentNeverInherited(t *testing.T) {
	t.Setenv("SPWN_LEAK_CHECK", "leaked")
	out := logFile(t)
	cmd := helperCmd(t, "printenv:SPWN_LEAK_CHECK,printenv:GIVEN,exit:0", out)
	cmd.Env = append(cmd.Env, "GIVEN=yes")
	p, err := Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	p.Wait()
	got := readFile(t, out)
	if !strings.Contains(got, `SPWN_LEAK_CHECK=""`) || !strings.Contains(got, `GIVEN="yes"`) {
		t.Fatalf("environment not exactly the given one: %q", got)
	}
}

func TestLookPathUsesCommandEnv(t *testing.T) {
	tests := []struct {
		name    string
		env     []string
		wantErr bool
	}{
		{name: "path in env", env: []string{"PATH=/usr/bin:/bin"}},
		{name: "no path in env", env: nil, wantErr: true},
		{name: "path without sh", env: []string{"PATH=" + t.TempDir()}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := Start(Command{Path: "sh", Args: []string{"-c", "exit 0"}, Env: tt.env})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil {
				p.Wait()
			}
		})
	}
}

func TestAlive(t *testing.T) {
	p, err := Start(helperCmd(t, "sleep", nil))
	if err != nil {
		t.Fatal(err)
	}
	cleanupGroup(t, p.ID.PGID)
	ctx := context.Background()

	tests := []struct {
		name string
		id   Identity
		want bool
	}{
		{name: "running", id: p.ID, want: true},
		{name: "pid only", id: Identity{PID: p.ID.PID}, want: true},
		{name: "reused pid", id: Identity{PID: p.ID.PID, StartTime: p.ID.StartTime.Add(-time.Hour)}, want: false},
		{name: "no pid", id: Identity{}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Alive(ctx, tt.id)
			if err != nil || got != tt.want {
				t.Fatalf("Alive = %v, %v; want %v", got, err, tt.want)
			}
		})
	}

	t.Run("after exit", func(t *testing.T) {
		if err := StopGroup(ctx, p.ID.PGID, syscall.SIGTERM, time.Second); err != nil {
			t.Fatal(err)
		}
		p.Wait()
		if got, err := Alive(ctx, p.ID); got || err != nil {
			t.Fatalf("Alive after exit = %v, %v", got, err)
		}
		if GroupAlive(p.ID.PGID) {
			t.Fatal("GroupAlive after exit")
		}
	})
}

func TestStartTimeOf(t *testing.T) {
	before := time.Now().Add(-startTolerance)
	p, err := Start(helperCmd(t, "sleep", nil))
	if err != nil {
		t.Fatal(err)
	}
	cleanupGroup(t, p.ID.PGID)
	st, err := StartTimeOf(p.ID.PID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Before(before) || st.After(time.Now().Add(startTolerance)) {
		t.Fatalf("start time %v not near now", st)
	}
	if _, err := StartTimeOf(1 << 30); err == nil {
		t.Fatal("StartTimeOf of a missing pid succeeded")
	}
}

func TestStopGroup(t *testing.T) {
	tests := []struct {
		name       string
		modes      string
		timeout    time.Duration
		cancel     bool
		grandchild bool
		minElapsed time.Duration
		maxElapsed time.Duration
	}{
		{name: "graceful", modes: "sleep", timeout: 5 * time.Second, maxElapsed: 2 * time.Second},
		{name: "ignores sigterm escalates to sigkill", modes: "ignoreterm,sleep", timeout: 300 * time.Millisecond,
			minElapsed: 300 * time.Millisecond, maxElapsed: 3 * time.Second},
		{name: "grandchild killed with group", modes: "grandchild:PIDFILE,sleep", timeout: 300 * time.Millisecond,
			grandchild: true, maxElapsed: 3 * time.Second},
		{name: "cancelled context kills at once", modes: "ignoreterm,sleep", timeout: time.Minute, cancel: true,
			maxElapsed: 3 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pidfile := filepath.Join(t.TempDir(), "grandchild.pid")
			p, err := Start(helperCmd(t, strings.ReplaceAll(tt.modes, "PIDFILE", pidfile), nil))
			if err != nil {
				t.Fatal(err)
			}
			cleanupGroup(t, p.ID.PGID)
			// Give the helper time to install its signal handling and children.
			time.Sleep(150 * time.Millisecond)
			gpid := 0
			if tt.grandchild {
				b, err := os.ReadFile(pidfile)
				if err != nil {
					t.Fatal(err)
				}
				gpid, _ = strconv.Atoi(string(b))
			}
			ctx := context.Background()
			if tt.cancel {
				c, cancel := context.WithCancel(ctx)
				cancel()
				ctx = c
			}
			start := time.Now()
			if err := StopGroup(ctx, p.ID.PGID, syscall.SIGTERM, tt.timeout); err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(start)
			if elapsed < tt.minElapsed || elapsed > tt.maxElapsed {
				t.Fatalf("StopGroup took %v, want between %v and %v", elapsed, tt.minElapsed, tt.maxElapsed)
			}
			if GroupAlive(p.ID.PGID) {
				t.Fatal("group still alive")
			}
			if gpid != 0 && pidExists(gpid) {
				if alive, _ := Alive(context.Background(), Identity{PID: gpid}); alive {
					t.Fatalf("grandchild %d survived", gpid)
				}
			}
		})
	}
}

func TestStopGroupAlreadyGone(t *testing.T) {
	p, err := Start(helperCmd(t, "exit:0", nil))
	if err != nil {
		t.Fatal(err)
	}
	p.Wait()
	if err := StopGroup(context.Background(), p.ID.PGID, syscall.SIGTERM, time.Second); err != nil {
		t.Fatalf("StopGroup on a gone group: %v", err)
	}
}

func TestFreezeThaw(t *testing.T) {
	out := logFile(t)
	p, err := Start(helperCmd(t, "tick", out))
	if err != nil {
		t.Fatal(err)
	}
	cleanupGroup(t, p.ID.PGID)
	ctx := context.Background()
	size := func() int64 {
		fi, err := os.Stat(out.Name())
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	time.Sleep(100 * time.Millisecond)
	if err := Freeze(ctx, p.ID.PGID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	frozen := size()
	time.Sleep(200 * time.Millisecond)
	if got := size(); got != frozen {
		t.Fatalf("frozen process kept writing: %d -> %d bytes", frozen, got)
	}
	if err := Thaw(ctx, p.ID.PGID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := size(); got <= frozen {
		t.Fatalf("thawed process did not resume writing: %d bytes", got)
	}

	t.Run("stop while frozen", func(t *testing.T) {
		if err := Freeze(ctx, p.ID.PGID); err != nil {
			t.Fatal(err)
		}
		if err := StopGroup(ctx, p.ID.PGID, syscall.SIGTERM, 2*time.Second); err != nil {
			t.Fatal(err)
		}
		if GroupAlive(p.ID.PGID) {
			t.Fatal("frozen group survived StopGroup")
		}
	})
}

func TestSignalGroup(t *testing.T) {
	tests := []struct {
		name    string
		pgid    int
		wantErr bool
	}{
		{name: "init refused", pgid: 1, wantErr: true},
		{name: "zero refused", pgid: 0, wantErr: true},
		{name: "missing group is fine", pgid: 1 << 29},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := SignalGroup(tt.pgid, syscall.Signal(0)); (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestParseSignal(t *testing.T) {
	tests := []struct {
		in      string
		want    syscall.Signal
		wantErr bool
	}{
		{in: "", want: syscall.SIGTERM},
		{in: "SIGTERM", want: syscall.SIGTERM},
		{in: "term", want: syscall.SIGTERM},
		{in: "SIGINT", want: syscall.SIGINT},
		{in: "QUIT", want: syscall.SIGQUIT},
		{in: "15", want: syscall.SIGTERM},
		{in: "9", want: syscall.SIGKILL},
		{in: "SIGBOGUS", wantErr: true},
		{in: "99", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseSignal(tt.in)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("ParseSignal(%q) = %v, %v", tt.in, got, err)
			}
		})
	}
}

func TestStartErrors(t *testing.T) {
	_, err := Start(Command{Path: ""})
	if err == nil {
		t.Fatal("empty path started")
	}
	_, err = Start(Command{Path: "/nonexistent/binary"})
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing binary: %v", err)
	}
}

// TestZombieGroupIsDead: a group whose only member exited but was not reaped (a container whose PID 1 does not reap
// orphans) is dead. Signal checks alone would call it alive and stops would wait for it forever.
func TestZombieGroupIsDead(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	defer cmd.Wait()
	// Not waited for yet, so it lingers as a zombie once it exits.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (PidAlive(pid) || GroupAlive(pid)) {
		time.Sleep(20 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) != nil {
		t.Skip("the exited child was reaped already; no zombie to test")
	}
	if PidAlive(pid) {
		t.Errorf("PidAlive(zombie) = true")
	}
	if GroupAlive(pid) {
		t.Errorf("GroupAlive(group of only a zombie) = true")
	}
}
