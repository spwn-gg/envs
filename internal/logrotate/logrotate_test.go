package logrotate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRotateKeepsAppendWriterWorking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "web.log")
	w, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	old := strings.Repeat("old line\n", 20)
	_, _ = w.WriteString(old)
	if rotated, err := Rotate(path, 1000); err != nil || rotated {
		t.Fatalf("under the limit: rotated=%v err=%v", rotated, err)
	}
	if rotated, err := Rotate(path, 100); err != nil || !rotated {
		t.Fatalf("over the limit: rotated=%v err=%v", rotated, err)
	}
	if b, _ := os.ReadFile(path + ".1"); string(b) != old {
		t.Errorf("rotated copy = %q", b)
	}
	_, _ = w.WriteString("new line\n")
	if b, _ := os.ReadFile(path); string(b) != "new line\n" {
		t.Errorf("after rotation the writer produced %q, want only the new line at the start", b)
	}
	// A second rotation replaces the first copy.
	_, _ = w.WriteString(strings.Repeat("x", 200) + "\n")
	if _, err := Rotate(path, 100); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path + ".1"); !strings.HasPrefix(string(b), "new line\n") {
		t.Errorf("second rotation kept %q", b)
	}
	if rotated, err := Rotate(filepath.Join(t.TempDir(), "missing.log"), 1); err != nil || rotated {
		t.Errorf("missing file: %v %v", rotated, err)
	}
}

func TestLoop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	_ = os.WriteFile(path, []byte(strings.Repeat("y", 50)), 0o644)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Loop(ctx, 10*time.Millisecond, 10, func() []string { return []string{path} }); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if fi, err := os.Stat(path); err == nil && fi.Size() == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Loop did not rotate")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
}
