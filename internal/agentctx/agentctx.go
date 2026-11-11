package agentctx

import (
	"context"
	"fmt"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Input is everything the files are rendered from.
type Input struct {
	// Dir is the worktree's .spwn directory (or .spwn/forks/<slug> for a
	// shared child).
	Dir   string
	EnvID string
	Slug  string
	Ports map[string]int
	URLs  map[string]string
	// IncludeIn lists the host context files that get an import line.
	IncludeIn []string
	// LockActive is [limits].active; with 1 or more AGENT.md opens with the env lock rule (PRD 013 FR-14).
	LockActive int
}

// LockRule is the paragraph AGENT.md opens with when the repo caps running envs (PRD 013 FR-14), or "" when the
// lock is off. It tells the agent to lock before using the env, unlock when done, and to expect a wait.
func LockRule(active int) string {
	if active < 1 {
		return ""
	}
	n := "one env"
	if active > 1 {
		n = fmt.Sprintf("%d envs", active)
	}
	return fmt.Sprintf(`## Before you use this env: take the lock

This repo runs at most %s at a time on this machine ([limits] active = %d). Other envs are parked: their
services are stopped, their data, ports and URLs kept.

- Call `+"`env_lock`"+` before you use the env (run tests, call its URLs, query its databases). It returns when
  the env is running, with its ports and URLs. If another session holds the lock, expect to wait: the call blocks
  until the slot is yours, or returns your place in the queue with `+"`wait = false`"+`.
- Call `+"`env_unlock`"+` when your task is done, so the next session gets the slot. Your env is parked, not
  destroyed: `+"`env_lock`"+` brings it back as you left it.
- `+"`env_status`"+` tells you whether you hold the lock. If a call fails saying you lost the lock (you were idle
  too long, or a human released it), call `+"`env_lock`"+` again.
- Forks you make while holding the lock share your slot.
`, n, active)
}

// Write renders .spwn/env and .spwn/AGENT.md and updates IncludeIn files.
func Write(ctx context.Context, in Input) error {
	return spwnerr.NotImplemented("agentctx.Write")
}
