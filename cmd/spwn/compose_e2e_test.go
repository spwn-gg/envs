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

	"github.com/spwn-gg/envs/internal/osproc"
)

// TestDockerComposeWorldForks is PRD 011's last criterion and PRD 010's fork criterion: `spwn init && spwn up &&
// spwn fork` on testdata/compose-world gives a child whose Postgres rows match the parent's at the pause, the two
// envs run side by side as separate Compose projects on 127.0.0.1 only, and down leaves no labelled resource.
func TestDockerComposeWorldForks(t *testing.T) {
	if err := exec.Command("docker", "compose", "version", "--short").Run(); err != nil {
		t.Skip("no docker compose")
	}
	x := newE2E(t)
	src, err := os.ReadFile(filepath.Join("..", "..", "testdata", "compose-world", "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(x.repo, "spwn.yaml"))
	if err := os.WriteFile(filepath.Join(x.repo, "docker-compose.yml"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := x.run("init"); code != 0 {
		t.Fatalf("init: %d\n%s", code, out)
	}
	// A shared-worktree fork keeps the test to one checkout; the drafted spwn.yaml forks the worktree by default.
	spec, _ := os.ReadFile(filepath.Join(x.repo, "spwn.yaml"))
	if err := os.WriteFile(filepath.Join(x.repo, "spwn.yaml"), append(spec, []byte("\nfork:\n  worktree: shared\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := x.run("check"); code != 0 {
		t.Fatalf("check: %d\n%s", code, out)
	}
	before := hashAll(t, filepath.Join(x.repo, "docker-compose.yml"))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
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
	t.Cleanup(func() {
		x.run("down")
		_ = up.Wait()
	})
	parent := composeStatus(t, x, "")
	psql := func(container, sql string) string {
		t.Helper()
		out, err := exec.Command("docker", "exec", container, "psql", "-qtA", "-U", "postgres", "-d", "bench", "-c", sql).CombinedOutput()
		if err != nil {
			t.Fatalf("psql %q in %s: %v\n%s", sql, container, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	pg := parent.container("postgres")
	psql(pg, "create table t (id bigserial primary key, v int not null)")
	psql(pg, "insert into t (v) select g from generate_series(1, 500) g")
	want := psql(pg, "select count(*), sum(v) from t")

	fork := x.cmd(ctx, "fork", "--json")
	stdout, _ := fork.StdoutPipe()
	forkErr := &syncBuffer{}
	fork.Stderr = forkErr
	if err := fork.Start(); err != nil {
		t.Fatal(err)
	}
	var res struct {
		Slug    string `json:"slug"`
		PauseMS *int64 `json:"pause_ms"`
	}
	if err := json.NewDecoder(stdout).Decode(&res); err != nil {
		_ = fork.Wait()
		t.Fatalf("fork --json: %v\n%s", err, forkErr.String())
	}
	t.Cleanup(func() { _ = fork.Wait() })
	if res.PauseMS == nil {
		t.Errorf("fork reported no pause_ms")
	} else {
		t.Logf("pause_ms = %d", *res.PauseMS)
	}
	child := composeStatus(t, x, res.Slug)
	if got := psql(child.container("postgres"), "select count(*), sum(v) from t"); got != want {
		t.Errorf("child rows %q, parent rows %q", got, want)
	}
	// Two envs of one Compose file: separate projects and ports, nothing published beyond 127.0.0.1.
	if parent.container("postgres") == child.container("postgres") || parent.Ports["pg"] == child.Ports["pg"] {
		t.Errorf("parent and child share a container or a port: %+v / %+v", parent, child)
	}
	var lines []string
	for _, env := range []string{parent.ID, child.ID} {
		ps, _ := exec.Command("docker", "ps", "--filter", "label=spwn.env="+env, "--format", "{{.Names}} {{.Ports}}").Output()
		lines = append(lines, strings.Fields(strings.ReplaceAll(string(ps), " ", "\n"))...)
	}
	for _, line := range lines {
		if strings.Contains(line, "0.0.0.0:") || strings.Contains(line, ":::") || (strings.Contains(line, "->") && !strings.HasPrefix(line, "127.0.0.1:")) {
			t.Errorf("published beyond 127.0.0.1: %s", line)
		}
	}
	if n := len(lines) / 2; n != 6 {
		t.Errorf("%d containers for the two envs, want 6:\n%s", n, strings.Join(lines, "\n"))
	}
	if after := hashAll(t, filepath.Join(x.repo, "docker-compose.yml")); after != before {
		t.Errorf("the Compose file changed")
	}

	if out, code := x.run("down"); code != 0 {
		t.Fatalf("down: %d\n%s", code, out)
	}
	_ = fork.Wait()
	_ = up.Wait()
	for _, env := range []string{parent.ID, child.ID} {
		for _, kind := range [][]string{{"ps", "--all", "--quiet"}, {"network", "ls", "--quiet"}, {"volume", "ls", "--quiet"}} {
			out, _ := exec.Command("docker", append(kind, "--filter", "label=spwn.env="+env)...).Output()
			if strings.TrimSpace(string(out)) != "" {
				t.Errorf("%s left for env %s: %s", kind[0], env, out)
			}
		}
	}
	if out, code := x.run("doctor"); code != 0 {
		t.Errorf("doctor after down: %d\n%s", code, out)
	}
}

type composeStatusJSON struct {
	ID       string         `json:"id"`
	Slug     string         `json:"slug"`
	Ports    map[string]int `json:"ports"`
	Services []struct {
		Name      string `json:"name"`
		Container string `json:"container"`
		Alive     bool   `json:"alive"`
		Ready     bool   `json:"ready"`
	} `json:"services"`
}

func (s composeStatusJSON) container(name string) string {
	for _, sv := range s.Services {
		if sv.Name == name {
			return sv.Container
		}
	}
	return ""
}

func composeStatus(t *testing.T, x *e2e, slug string) composeStatusJSON {
	t.Helper()
	args := []string{"status", "--json"}
	if slug != "" {
		args = append(args, "--env", slug)
	}
	out, code := x.run(args...)
	if code != 0 {
		t.Fatalf("status: %d\n%s", code, out)
	}
	var st composeStatusJSON
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("status --json: %v\n%s", err, out)
	}
	for _, sv := range st.Services {
		if !sv.Alive || !sv.Ready || sv.Container == "" {
			t.Errorf("%s: service %s not ready: %+v", st.Slug, sv.Name, sv)
		}
	}
	return st
}

func hashAll(t *testing.T, paths ...string) string {
	t.Helper()
	var b strings.Builder
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}

// TestDockerKill9ComposeUpThenDoctorFix extends PRD 009's crash table for Compose envs (PRD 010): kill -9 of the
// daemon during a Compose up (its ready hook is running, so every service's container, the project network and
// the volume Compose created for the api exist), then `spwn doctor --fix --yes`. With the record intact doctor adopts the env and down removes everything;
// with the record lost doctor itself removes every labelled container, network and volume.
func TestDockerKill9ComposeUpThenDoctorFix(t *testing.T) {
	if err := exec.Command("docker", "compose", "version", "--short").Run(); err != nil {
		t.Skip("no docker compose")
	}
	for _, loseRecord := range []bool{false, true} {
		name := "record kept"
		if loseRecord {
			name = "record lost"
		}
		t.Run(name, func(t *testing.T) {
			x := newE2E(t)
			x.daemonMode("2m")
			src, err := os.ReadFile(filepath.Join("..", "..", "testdata", "compose-world", "docker-compose.yml"))
			if err != nil {
				t.Fatal(err)
			}
			_ = os.Remove(filepath.Join(x.repo, "spwn.yaml"))
			if err := os.WriteFile(filepath.Join(x.repo, "docker-compose.yml"), src, 0o644); err != nil {
				t.Fatal(err)
			}
			if out, code := x.run("init"); code != 0 {
				t.Fatalf("init: %d\n%s", code, out)
			}
			marker := filepath.Join(x.dir, "at-ready")
			x.appendSpec("\nhooks:\n  ready:\n    - run: %q\n", waitLoop(marker))

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			up, _, stderr := x.start(ctx, "up")
			waitFile(t, marker, up.Process.Pid, stderr)
			st := x.status()
			if st.ID == "" {
				t.Fatalf("no env while the hook runs:\n%s", stderr.String())
			}
			labelled := func(kind ...string) []string {
				out, _ := exec.Command("docker", append(kind, "--filter", "label=spwn.env="+st.ID)...).Output()
				return strings.Fields(string(out))
			}
			if n := len(labelled("ps", "--all", "--quiet")); n != 3 {
				t.Fatalf("%d containers for the env during the ready hook, want 3", n)
			}
			if len(labelled("volume", "ls", "--quiet")) == 0 {
				t.Fatal("no labelled volume for the env; the test needs one to remove")
			}
			dpid := x.daemonPID()
			if dpid == 0 {
				t.Fatal("no daemon to kill")
			}
			_ = syscall.Kill(dpid, syscall.SIGKILL)
			for osproc.PidAlive(dpid) {
				time.Sleep(20 * time.Millisecond)
			}
			_ = up.Wait()
			_ = os.Remove(marker)
			if len(labelled("ps", "--quiet")) == 0 {
				t.Fatal("containers died with the daemon; the test needs them orphaned")
			}
			if loseRecord {
				// The crash happened before the record survived: doctor sees labelled resources for no env.
				if err := os.Remove(filepath.Join(x.dir, "state", "spwn", "envs", st.ID+".json")); err != nil {
					t.Fatal(err)
				}
			}

			before, _ := x.run("doctor")
			t.Logf("doctor before the fix:\n%s", before)
			want := "orphan-env"
			if loseRecord {
				want = "volume"
			}
			if !strings.Contains(before, want) {
				t.Errorf("doctor did not report %s:\n%s", want, before)
			}
			out, code := x.run("doctor", "--fix", "--yes")
			t.Logf("doctor --fix --yes:\n%s", out)
			if code != 0 {
				t.Errorf("doctor --fix --yes: %d\n%s", code, out)
			}
			if out, code := x.run("doctor"); code != 0 {
				t.Errorf("doctor after the fix: %d\n%s", code, out)
			}
			if loseRecord {
				for _, kind := range [][]string{{"ps", "--all", "--quiet"}, {"network", "ls", "--quiet"}, {"volume", "ls", "--quiet"}} {
					if left := labelled(kind...); len(left) != 0 {
						t.Errorf("%s left after doctor --fix --yes: %v", kind[0], left)
					}
				}
			} else {
				// Adopted under a new daemon with its containers kept, then down removes the project.
				if after := x.status(); after.ID != st.ID || len(labelled("ps", "--quiet")) != 3 {
					t.Errorf("after the fix: env %q, %d running containers", after.ID, len(labelled("ps", "--quiet")))
				}
			}
			x.downAll()
			if out, _ := x.run("list", "--json"); strings.TrimSpace(out) != "[]" {
				t.Errorf("list after down = %s", out)
			}
			for _, kind := range [][]string{{"ps", "--all", "--quiet"}, {"network", "ls", "--quiet"}, {"volume", "ls", "--quiet"}} {
				if left := labelled(kind...); len(left) != 0 {
					t.Errorf("%s left after down: %v", kind[0], left)
				}
			}
			if out, code := x.run("doctor"); code != 0 {
				t.Errorf("doctor after down: %d\n%s", code, out)
			}
		})
	}
}
