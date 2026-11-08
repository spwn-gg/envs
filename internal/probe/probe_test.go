package probe

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var shEnv = []string{"PATH=/usr/bin:/bin"}

func closedPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func TestWaitPassesAndTimesOut(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/redirect":
			http.Redirect(w, r, "/nowhere-that-fails", http.StatusFound)
		case "/nowhere-that-fails":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer ok.Close()
	open, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()

	dir := t.TempDir()
	logPath := filepath.Join(dir, "svc.log")
	os.WriteFile(logPath, []byte("booting\nlistening on :8080\n"), 0o644)

	fast := 300 * time.Millisecond
	tests := []struct {
		name    string
		check   Check
		wantErr error
	}{
		{name: "http 200", check: Check{Kind: KindHTTP, Target: ok.URL + "/healthz"}},
		{name: "http 3xx passes and is not followed", check: Check{Kind: KindHTTP, Target: ok.URL + "/redirect"}},
		{name: "http 503 times out", check: Check{Kind: KindHTTP, Target: ok.URL + "/down", Timeout: fast}, wantErr: ErrTimeout},
		{name: "http refused times out", check: Check{Kind: KindHTTP, Target: "http://" + closedPort(t), Timeout: fast}, wantErr: ErrTimeout},
		{name: "tcp open", check: Check{Kind: KindTCP, Target: open.Addr().String()}},
		{name: "tcp closed times out", check: Check{Kind: KindTCP, Target: closedPort(t), Timeout: fast}, wantErr: ErrTimeout},
		{name: "cmd exit 0", check: Check{Kind: KindCmd, Target: "test -d .", Dir: dir, Env: shEnv}},
		{name: "cmd sees env", check: Check{Kind: KindCmd, Target: `test "$X" = y`, Env: append([]string{"X=y"}, shEnv...)}},
		{name: "cmd exit 1 times out", check: Check{Kind: KindCmd, Target: "exit 1", Env: shEnv, Timeout: fast}, wantErr: ErrTimeout},
		{name: "cmd that hangs is killed at timeout", check: Check{Kind: KindCmd, Target: "sleep 30", Env: shEnv, Timeout: fast}, wantErr: ErrTimeout},
		{name: "log match", check: Check{Kind: KindLog, Target: `listening on :\d+`, LogPath: logPath}},
		{name: "log match before offset ignored", check: Check{Kind: KindLog, Target: "booting", LogPath: logPath, LogOffset: 8, Timeout: fast}, wantErr: ErrTimeout},
		{name: "log missing file times out", check: Check{Kind: KindLog, Target: "x", LogPath: filepath.Join(dir, "none.log"), Timeout: fast}, wantErr: ErrTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.check.Interval = 50 * time.Millisecond
			start := time.Now()
			err := Wait(context.Background(), tt.check)
			if tt.wantErr == nil && err != nil {
				t.Fatalf("Wait = %v", err)
			}
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Wait = %v, want %v", err, tt.wantErr)
				}
				if !strings.Contains(err.Error(), string(tt.check.Kind)) || !strings.Contains(err.Error(), "last:") {
					t.Fatalf("timeout error does not name the check and its last failure: %v", err)
				}
				if el := time.Since(start); el > tt.check.Timeout+3*time.Second {
					t.Fatalf("timed out after %v, timeout was %v", el, tt.check.Timeout)
				}
			}
		})
	}
}

func TestWaitLogAppearsLater(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "svc.log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString("old line: worker started\n")
	off, _ := f.Seek(0, 2)
	go func() {
		time.Sleep(100 * time.Millisecond)
		f.WriteString("starting ")
		time.Sleep(100 * time.Millisecond)
		f.WriteString("worker started\n")
	}()
	err = Wait(context.Background(), Check{
		Kind: KindLog, Target: "^starting worker started$", LogPath: logPath, LogOffset: off,
		Interval: 20 * time.Millisecond, Timeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatalf("Wait = %v", err)
	}
}

func TestWaitTCPAppearsLater(t *testing.T) {
	addr := closedPort(t)
	go func() {
		time.Sleep(200 * time.Millisecond)
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return
		}
		time.Sleep(2 * time.Second)
		ln.Close()
	}()
	if err := Wait(context.Background(), Check{Kind: KindTCP, Target: addr, Interval: 50 * time.Millisecond, Timeout: 3 * time.Second}); err != nil {
		t.Fatalf("Wait = %v", err)
	}
}

func TestWaitContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	err := Wait(ctx, Check{Kind: KindTCP, Target: closedPort(t), Interval: 20 * time.Millisecond, Timeout: time.Minute})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %v, want context.Canceled", err)
	}
}

func TestWaitInvalid(t *testing.T) {
	for _, c := range []Check{{Kind: "smoke"}, {Kind: KindLog, Target: "("}} {
		if err := Wait(context.Background(), c); err == nil || errors.Is(err, ErrTimeout) {
			t.Fatalf("Wait(%+v) = %v, want a configuration error", c, err)
		}
	}
}
