package install

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMergeClaudeSettingsIsIdempotent(t *testing.T) {
	out, changed, err := MergeClaudeSettings(nil)
	if err != nil || !changed {
		t.Fatalf("empty settings: %v %v", changed, err)
	}
	for _, want := range []string{`"spwn up --no-wait --json"`, `"spwn worktree create --no-wait"`,
		`"spwn unlock --json --detach"`, `"SessionEnd"`, `"startup|resume"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("settings lack %s:\n%s", want, out)
		}
	}
	again, changed, err := MergeClaudeSettings(out)
	if err != nil || changed || string(again) != string(out) {
		t.Fatalf("second merge changed the file: %v %v\n%s", changed, err, again)
	}
}

func TestMergeClaudeSettingsKeepsUserEntriesAndUpdatesOurs(t *testing.T) {
	user := `{
  "model": "opus",
  "hooks": {
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "./audit.sh"}]}],
    "SessionStart": [
      {"matcher": "startup", "hooks": [{"type": "command", "command": "echo hi", "timeout": 5}]},
      {"matcher": "startup|resume", "hooks": [{"type": "command", "command": "spwn up --json"}]}
    ]
  },
  "permissions": {"allow": ["Bash(go test:*)"]}
}`
	out, changed, err := MergeClaudeSettings([]byte(user))
	if err != nil || !changed {
		t.Fatalf("merge: %v %v", changed, err)
	}
	s := string(out)
	if strings.Index(s, `"model"`) > strings.Index(s, `"hooks"`) || strings.Index(s, `"hooks"`) > strings.Index(s, `"permissions"`) ||
		strings.Index(s, `"PreToolUse"`) > strings.Index(s, `"SessionStart"`) {
		t.Errorf("key order changed:\n%s", s)
	}
	for _, keep := range []string{"./audit.sh", `"echo hi"`, `"timeout": 5`, "Bash(go test:*)"} {
		if !strings.Contains(s, keep) {
			t.Errorf("user entry %s lost:\n%s", keep, s)
		}
	}
	var parsed struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatal(err)
	}
	ss := parsed.Hooks["SessionStart"]
	if len(ss) != 2 || ss[1].Hooks[0].Command != "spwn up --no-wait --json" || ss[0].Hooks[0].Command != "echo hi" {
		t.Errorf("SessionStart = %+v (the old spwn entry must be updated in place, not duplicated)", ss)
	}
	if se := parsed.Hooks["SessionEnd"]; len(se) != 1 || se[0].Hooks[0].Command != "spwn unlock --json --detach" {
		t.Errorf("SessionEnd = %+v", se)
	}
	if _, changed, _ := MergeClaudeSettings(out); changed {
		t.Error("second merge changed the file")
	}
	if _, _, err := MergeClaudeSettings([]byte(`[1]`)); err == nil {
		t.Error("a settings file that is not an object was accepted")
	}
}
