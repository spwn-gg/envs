package agentctx

import (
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
