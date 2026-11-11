package install

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInstallTwiceIsANoOp runs install twice on a project with user settings and diffs the files.
func TestInstallTwiceIsANoOp(t *testing.T) {
	dir := t.TempDir()
	settings := filepath.Join(dir, ".claude", "settings.json")
	mcpFile := filepath.Join(dir, ".mcp.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	userSettings := `{"model": "opus", "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "say done"}]}]}}`
	userMCP := `{"mcpServers": {"github": {"command": "gh-mcp"}}}`
	_ = os.WriteFile(settings, []byte(userSettings), 0o600)
	_ = os.WriteFile(mcpFile, []byte(userMCP), 0o644)
	ctx := context.Background()

	// Dry run: changes reported, nothing written.
	planned, err := Install(ctx, Options{Host: HostClaudeCode, ProjectDir: dir, DryRun: true})
	if err != nil || len(planned) != 2 {
		t.Fatalf("dry run: %+v %v", planned, err)
	}
	if b, _ := os.ReadFile(settings); string(b) != userSettings {
		t.Fatal("dry run wrote the settings")
	}

	first, err := Install(ctx, Options{Host: HostClaudeCode, ProjectDir: dir})
	if err != nil || len(first) != 2 {
		t.Fatalf("first install: %+v %v", first, err)
	}
	s1, _ := os.ReadFile(settings)
	m1, _ := os.ReadFile(mcpFile)
	for _, want := range []string{`"spwn up --no-wait --json"`, `"spwn unlock --json --detach"`, `"say done"`, `"opus"`} {
		if !strings.Contains(string(s1), want) {
			t.Errorf("settings lack %s:\n%s", want, s1)
		}
	}
	if strings.Contains(string(s1), "worktree create") {
		t.Errorf("WorktreeCreate registered before `spwn worktree create` exists:\n%s", s1)
	}
	if !strings.Contains(string(m1), `"gh-mcp"`) || !strings.Contains(string(m1), `"spwn"`) || !strings.Contains(string(m1), `"mcp"`) {
		t.Errorf(".mcp.json = %s", m1)
	}
	if fi, _ := os.Stat(settings); fi.Mode().Perm() != 0o600 {
		t.Errorf("settings mode changed to %v", fi.Mode().Perm())
	}

	second, err := Install(ctx, Options{Host: HostClaudeCode, ProjectDir: dir})
	if err != nil || len(second) != 0 {
		t.Fatalf("second install changed %+v %v", second, err)
	}
	s2, _ := os.ReadFile(settings)
	m2, _ := os.ReadFile(mcpFile)
	if string(s1) != string(s2) || string(m1) != string(m2) {
		t.Errorf("second install changed the files:\n%s\n%s", s2, m2)
	}

	if _, err := Install(ctx, Options{Host: HostHerdr, ProjectDir: dir}); err == nil {
		t.Error("herdr install did not say it is not implemented")
	}
}

func TestInstallFreshProject(t *testing.T) {
	dir := t.TempDir()
	if _, err := Install(context.Background(), Options{ProjectDir: dir}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{ClaudeSettingsFile, MCPConfigFile} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s not written: %v", f, err)
		}
	}
	if len(WorktreeHooks()) != 2 || !strings.Contains(WorktreeHooks()[0].Command, "--no-wait") {
		t.Errorf("worktree hooks = %+v", WorktreeHooks())
	}
}
