package logtail

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeLog(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".log"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendLog(t *testing.T, dir, name, content string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, name+".log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString(content)
}

func numbered(prefix string, n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "%s %d\n", prefix, i)
	}
	return b.String()
}

func TestTail(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "api", "a1\na2\na3\n")
	writeLog(t, dir, "worker", "w1\nERROR w2\nw3")
	big := filepath.Join(dir, "big")
	os.Mkdir(big, 0o755)
	writeLog(t, big, "svc", numbered("line", 50000)) // spans many chunks

	tests := []struct {
		name    string
		opts    Options
		want    string
		wantErr string
	}{
		{name: "one service, no prefix", opts: Options{Dir: dir, Services: []string{"api"}, Lines: 2}, want: "a2\na3\n"},
		{name: "all services prefixed", opts: Options{Dir: dir, Lines: 1}, want: "api | a3\nworker | w3\n"},
		{name: "two named services prefixed", opts: Options{Dir: dir, Services: []string{"worker", "api"}, Lines: 1},
			want: "worker | w3\napi | a3\n"},
		{name: "unterminated last line counts", opts: Options{Dir: dir, Services: []string{"worker"}, Lines: 1}, want: "w3\n"},
		{name: "grep then tail", opts: Options{Dir: dir, Services: []string{"worker"}, Lines: 5, Grep: "ERROR"}, want: "ERROR w2\n"},
		{name: "more lines than file", opts: Options{Dir: dir, Services: []string{"api"}, Lines: 99}, want: "a1\na2\na3\n"},
		{name: "default is 200 lines", opts: Options{Dir: big, Services: []string{"svc"}},
			want: strings.Join(strings.Split(numbered("line", 50000), "\n")[49800:], "\n")},
		{name: "across chunk boundaries", opts: Options{Dir: big, Services: []string{"svc"}, Lines: 3, Grep: `^line 1\d{4}$`},
			want: "line 19997\nline 19998\nline 19999\n"},
		{name: "negative lines prints nothing", opts: Options{Dir: dir, Services: []string{"api"}, Lines: -1}, want: ""},
		{name: "missing service", opts: Options{Dir: dir, Services: []string{"db"}}, wantErr: `no log for service "db"`},
		{name: "path escape refused", opts: Options{Dir: dir, Services: []string{"../etc"}}, wantErr: "invalid service name"},
		{name: "bad grep", opts: Options{Dir: dir, Grep: "("}, wantErr: "grep pattern"},
		{name: "missing dir is empty", opts: Options{Dir: filepath.Join(dir, "none")}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			err := Tail(context.Background(), tt.opts, &out)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Fatalf("got %q\nwant %q", trunc(out.String()), trunc(tt.want))
			}
		})
	}
}

func trunc(s string) string {
	if len(s) > 200 {
		return s[:100] + "..." + s[len(s)-100:]
	}
	return s
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitFor(t *testing.T, buf *syncBuf, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(buf.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("output %q never contained %q", buf.String(), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFollow(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "api", "old\n")
	ctx, cancel := context.WithCancel(context.Background())
	var out syncBuf
	done := make(chan error, 1)
	go func() {
		done <- Tail(ctx, Options{Dir: dir, Lines: 1, Follow: true, Grep: "^(old|new|late|again)"}, &out)
	}()

	waitFor(t, &out, "old\n")
	appendLog(t, dir, "api", "new ")
	time.Sleep(300 * time.Millisecond)
	if strings.Contains(out.String(), "new") {
		t.Fatal("an unterminated line was printed while following")
	}
	appendLog(t, dir, "api", "line\nskip me\n")
	waitFor(t, &out, "new line\n")

	t.Run("new file appears", func(t *testing.T) {
		writeLog(t, dir, "worker", "late start\n")
		waitFor(t, &out, "worker | late start\n")
	})
	t.Run("truncation restarts from the top", func(t *testing.T) {
		writeLog(t, dir, "api", "again\n")
		waitFor(t, &out, "api | again\n")
	})

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Tail returned %v on cancel", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Tail did not return after cancel")
	}
	if strings.Contains(out.String(), "skip me") {
		t.Fatal("grep not applied while following")
	}
}

func TestFollowNamedServiceBeforeItsLogExists(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out syncBuf
	go Tail(ctx, Options{Dir: dir, Services: []string{"db"}, Follow: true}, &out)
	time.Sleep(100 * time.Millisecond)
	writeLog(t, dir, "db", "ready\n")
	waitFor(t, &out, "ready\n")
}
