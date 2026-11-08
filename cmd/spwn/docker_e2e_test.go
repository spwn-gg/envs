//go:build integration_docker

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestDockerKill9ThenDown is PRD 006's crash criterion: kill -9 of spwn up, then spwn down, removes every container
// with the env's label.
func TestDockerKill9ThenDown(t *testing.T) {
	if err := exec.Command("docker", "version", "--format", "{{.Server.Version}}").Run(); err != nil {
		t.Skip("no container runtime")
	}
	x := newE2E(t)
	toml := `version = 1
name = "dockerkill"

[services.sleeper]
image = "busybox"
command = "sleep 3600"

[services.other]
image = "busybox"
command = "sleep 3600"
`
	if err := os.WriteFile(filepath.Join(x.repo, "spwn.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	up, sc, upErr := x.start(ctx, "up")
	if !sc.Scan() || !strings.HasSuffix(sc.Text(), " running") {
		_ = up.Wait()
		t.Fatalf("up: %q\n%s", sc.Text(), upErr.String())
	}
	go func() {
		for sc.Scan() {
		}
	}()
	out, _ := x.run("status", "--json")
	var st struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatal(err)
	}
	labelled := func() string {
		b, _ := exec.Command("docker", "ps", "--all", "--quiet", "--filter", "label=spwn.env="+st.ID).Output()
		return strings.TrimSpace(string(b))
	}
	if n := len(strings.Fields(labelled())); n != 2 {
		t.Fatalf("%d labelled containers, want 2", n)
	}
	_ = up.Process.Signal(syscall.SIGKILL)
	_ = up.Wait()
	if labelled() == "" {
		t.Fatal("containers died with the owner; the test needs them orphaned")
	}
	if out, code := x.run("down"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	if l := labelled(); l != "" {
		t.Errorf("containers left after down: %s", l)
	}
	if b, _ := exec.Command("docker", "network", "ls", "--quiet", "--filter", "label=spwn.env="+st.ID).Output(); strings.TrimSpace(string(b)) != "" {
		t.Errorf("network left after down")
	}
}
