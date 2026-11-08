package agentctx

import (
	"context"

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
}

// Write renders .spwn/env and .spwn/AGENT.md and updates IncludeIn files.
func Write(ctx context.Context, in Input) error {
	return spwnerr.NotImplemented("agentctx.Write")
}
