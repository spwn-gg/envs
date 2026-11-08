package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/osproc"
)

// waitLoop is a hook or build step that creates marker, then waits until the test removes it and fails.
func waitLoop(marker string) string {
	return fmt.Sprintf("touch %s; while [ -f %s ]; do sleep 0.1; done; exit 1", marker, marker)
}

// TestKill9ThenDoctorFix is PRD 009's crash table: kill -9 of the daemon at each step, then
// `spwn doctor --fix --yes`, then down, leaves nothing that no record accounts for. PATH has no docker, so the
// test never sees or touches real containers.
func TestKill9ThenDoctorFix(t *testing.T) {
	cases := []struct {
		name      string
		spec      func(x *e2e, marker string)
		setup     [][]string // verbs run to completion first
		verb      []string   // the verb the daemon dies in; nil kills an idle daemon
		failpoint string     // engine failpoint; "" when the spec's hook or step writes the marker
		// adopted kills the first daemon after setup so a second one adopts the services. A frozen service that is
		// the dying daemon's child is thawed by the kernel (its process group is orphaned while stopped, so it gets
		// SIGHUP and SIGCONT); an adopted one stays frozen until doctor thaws it.
		adopted bool
	}{
		{name: "up after allocation", spec: func(x *e2e, m string) {
			x.dataSpec()
			x.appendSpec("\n[[hooks.create]]\nrun = %q\n", waitLoop(m))
		}, verb: []string{"up"}},
		{name: "golden build", spec: func(x *e2e, m string) {
			x.writeSpec(fmt.Sprintf(`version = 1
name = "crashbuild"

[services.db]
stage = "infra"
run = %q
env = { E2E_HELPER = "sleep" }
data = "store"

[data.store]
kind = "dir"
service = "db"
source = "snapshot:seeded"

[snapshots.seeded]
steps = [%q]
inputs = ["spwn.toml"]
`, os.Args[0], waitLoop(m)))
		}, verb: []string{"up"}},
		{name: "fork pause", spec: func(x *e2e, _ string) { x.dataSpec() }, setup: [][]string{{"up"}},
			verb: []string{"fork", "--worktree", "clone"}, failpoint: "fork-paused"},
		{name: "fork worktree copied", spec: func(x *e2e, _ string) { x.dataSpec() }, setup: [][]string{{"up"}},
			verb: []string{"fork", "--worktree", "clone"}, failpoint: "fork-worktree"},
		{name: "save", spec: func(x *e2e, _ string) { x.dataSpec() }, setup: [][]string{{"up"}},
			verb: []string{"snapshot", "mine"}, failpoint: "save-paused"},
		{name: "fork pause after adoption", spec: func(x *e2e, _ string) { x.dataSpec() }, setup: [][]string{{"up"}},
			adopted: true, verb: []string{"fork", "--worktree", "clone"}, failpoint: "fork-paused"},
		{name: "save after adoption", spec: func(x *e2e, _ string) { x.dataSpec() }, setup: [][]string{{"up"}},
			adopted: true, verb: []string{"snapshot", "mine"}, failpoint: "save-paused"},
		{name: "daemon with envs running", spec: func(x *e2e, _ string) { x.dataSpec() }, setup: [][]string{{"up"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := newE2E(t)
			x.daemonMode("2m")
			x.noDocker()
			marker := filepath.Join(x.dir, "at-failpoint")
			tc.spec(x, marker)
			for _, args := range tc.setup {
				if out, code := x.run(args...); code != 0 {
					t.Fatalf("%v: %d\n%s", args, code, out)
				}
			}
			if tc.adopted {
				first := x.daemonPID()
				_ = syscall.Kill(first, syscall.SIGKILL)
				for osproc.PidAlive(first) {
					time.Sleep(20 * time.Millisecond)
				}
				if out, code := x.run("up"); code != 0 {
					t.Fatalf("up after the first daemon died: %d\n%s", code, out)
				}
			}
			frozenPID := 0
			if tc.adopted {
				frozenPID = x.status().pid("counter")
			}
			ports := x.allPorts()
			dpid := x.daemonPID()
			if tc.verb != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				saved := x.env
				x.env = append(x.env, "SPWN_FAILPOINT="+tc.failpoint, "SPWN_FAILPOINT_FILE="+marker)
				cmd, _, stderr := x.start(ctx, tc.verb...)
				x.env = saved
				waitFile(t, marker, cmd.Process.Pid, stderr)
				dpid = x.daemonPID()
				ports = append(ports, x.allPorts()...)
			}
			if dpid == 0 {
				t.Fatal("no daemon to kill")
			}
			_ = syscall.Kill(dpid, syscall.SIGKILL)
			for osproc.PidAlive(dpid) {
				time.Sleep(20 * time.Millisecond)
			}
			_ = os.Remove(marker) // a waiting hook or step exits and fails

			before, _ := x.run("doctor")
			t.Logf("doctor before the fix:\n%s", before)
			if tc.adopted && !strings.Contains(before, "frozen") {
				t.Errorf("the adopted, frozen services were not reported:\n%s", before)
			}
			out, code := x.run("doctor", "--fix", "--yes")
			t.Logf("doctor --fix --yes:\n%s", out)
			if code != 0 {
				t.Errorf("doctor --fix --yes: %d\n%s", code, out)
			}
			if out, code := x.run("doctor"); code != 0 {
				t.Errorf("doctor after the fix: %d\n%s", code, out)
			}
			if tc.adopted {
				after := x.status()
				if pid := after.pid("counter"); pid != frozenPID || osproc.Stopped(pid) {
					t.Errorf("counter %d (stopped %v) after the fix, want the thawed %d", pid, osproc.Stopped(pid), frozenPID)
				}
			}

			// Everything left is accounted for, so down removes all of it.
			x.downAll()
			if out, _ := x.run("list", "--json"); strings.TrimSpace(out) != "[]" {
				t.Errorf("list after down = %s", out)
			}
			if ents, _ := os.ReadDir(filepath.Join(x.dir, "state", "spwn", "data", "envs")); len(ents) != 0 {
				t.Errorf("data roots left: %v", ents)
			}
			if out, code := x.run("doctor"); code != 0 {
				t.Errorf("doctor after down: %d\n%s", code, out)
			}
			for _, p := range ports {
				if !portFree(p) {
					t.Errorf("port %d still held", p)
				}
			}
		})
	}
}

func (x *e2e) writeSpec(toml string) {
	x.t.Helper()
	if err := os.WriteFile(filepath.Join(x.repo, "spwn.toml"), []byte(toml), 0o644); err != nil {
		x.t.Fatal(err)
	}
}

func (x *e2e) appendSpec(format string, args ...any) {
	x.t.Helper()
	b, err := os.ReadFile(filepath.Join(x.repo, "spwn.toml"))
	if err != nil {
		x.t.Fatal(err)
	}
	x.writeSpec(string(b) + fmt.Sprintf(format, args...))
}

// noDocker drops docker from PATH so doctor reports the runtime as unreachable instead of seeing real containers.
func (x *e2e) noDocker() {
	var env []string
	for _, kv := range x.env {
		if !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	x.env = append(env, "PATH=/usr/bin:/bin")
}

// allPorts is every port of every registered env.
func (x *e2e) allPorts() []int {
	var envs []struct {
		Ports map[string]int `json:"ports"`
	}
	out, _ := x.run("list", "--json")
	_ = json.Unmarshal([]byte(out), &envs)
	var ps []int
	for _, e := range envs {
		for _, p := range e.Ports {
			ps = append(ps, p)
		}
	}
	return ps
}

// downAll brings every registered env down, parents first so forks cascade.
func (x *e2e) downAll() {
	x.t.Helper()
	for range 3 {
		var envs []struct {
			ID string `json:"id"`
		}
		out, _ := x.run("list", "--json")
		_ = json.Unmarshal([]byte(out), &envs)
		if len(envs) == 0 {
			return
		}
		for _, e := range envs {
			if out, code := x.run("down", "--env", e.ID, "--remove-worktree"); code != 0 && !strings.Contains(out, "no env") {
				x.t.Errorf("down %s: %d\n%s", e.ID, code, out)
			}
		}
	}
}

func waitFile(t *testing.T, path string, pid int, stderr *syncBuffer) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) || !osproc.PidAlive(pid) {
			t.Fatalf("never reached the failpoint\n%s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
