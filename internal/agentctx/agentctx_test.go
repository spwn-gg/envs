package agentctx

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockRule(t *testing.T) {
	if r := LockRule(0); r != "" {
		t.Errorf("lock off: %q", r)
	}
	r := LockRule(1)
	for _, want := range []string{"env_lock", "env_unlock", "at most one env", "expect to wait", "env_status", "lost the lock"} {
		if !strings.Contains(r, want) {
			t.Errorf("rule lacks %q:\n%s", want, r)
		}
	}
	if !strings.HasPrefix(r, "## ") {
		t.Errorf("rule is not a section that can open the file:\n%s", r)
	}
	if r2 := LockRule(1); r2 != r {
		t.Error("the rule is not deterministic")
	}
	if !strings.Contains(LockRule(2), "at most 2 envs") {
		t.Errorf("active = 2: %s", LockRule(2))
	}
}

var update = flag.Bool("update", false, "rewrite golden files")

func sampleInput(active int) Input {
	return Input{EnvID: "01JF0000000000000000000000", Slug: "k7mq", Project: "orders", Parent: "abcd",
		Ports:      map[string]int{"web": 41000, "pg": 41001},
		URLs:       map[string]string{"web": "http://web.k7mq.localhost:8642"},
		VolumeURLs: map[string]string{"pgdata": "postgres://postgres@127.0.0.1:41001/orders"},
		Tools:      []string{"env_status", "env_logs", "env_reset", "env_snapshot", "env_fork", "env_lock", "env_unlock"},
		Notes:      "Run `make test-int` against this env.", LockActive: active, EnvFile: ".spwn/env", EnvFileFormat: "dotenv"}
}

func TestRenderGolden(t *testing.T) {
	for _, active := range []int{0, 1} {
		t.Run(fmt.Sprint("active=", active), func(t *testing.T) {
			got := Render(sampleInput(active))
			golden := filepath.Join("testdata", fmt.Sprintf("agent_active%d.md", active))
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("AGENT.md differs from %s (go test -update rewrites it):\n%s", golden, got)
			}
			opensWithRule := strings.HasPrefix(string(got), "## Before you use this env: take the lock")
			if opensWithRule != (active >= 1) {
				t.Errorf("active = %d: opens with the lock rule = %v", active, opensWithRule)
			}
		})
	}
}

func TestWriteIsIdempotentAndImports(t *testing.T) {
	wt := t.TempDir()
	claude := filepath.Join(wt, "CLAUDE.md")
	if err := os.WriteFile(claude, []byte("# My repo\n\nOwn text."), 0o644); err != nil {
		t.Fatal(err)
	}
	in := sampleInput(1)
	in.Dir, in.Worktree, in.IncludeIn = filepath.Join(wt, ".spwn"), wt, []string{"CLAUDE.md", "docs/AGENTS.md"}
	for i := 0; i < 2; i++ {
		if err := Write(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	agent, _ := os.ReadFile(filepath.Join(wt, ".spwn", "AGENT.md"))
	if !bytes.Equal(agent, Render(in)) {
		t.Error("AGENT.md is not the rendering")
	}
	got, _ := os.ReadFile(claude)
	want := "# My repo\n\nOwn text.\n\n" + beginMarker + "\n@.spwn/AGENT.md\n" + endMarker + "\n"
	if string(got) != want {
		t.Errorf("CLAUDE.md =\n%s\nwant\n%s", got, want)
	}
	nested, _ := os.ReadFile(filepath.Join(wt, "docs", "AGENTS.md"))
	if !strings.Contains(string(nested), "@../.spwn/AGENT.md") {
		t.Errorf("nested import = %q", nested)
	}
	// The lock turned off: the file no longer opens with the rule; the import block is not duplicated.
	in.LockActive = 0
	if err := Write(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	agent, _ = os.ReadFile(filepath.Join(wt, ".spwn", "AGENT.md"))
	if strings.Contains(string(agent), "env_lock` before") {
		t.Error("lock rule kept with active = 0")
	}
	if got, _ := os.ReadFile(claude); strings.Count(string(got), beginMarker) != 1 {
		t.Errorf("import block duplicated:\n%s", got)
	}
}
