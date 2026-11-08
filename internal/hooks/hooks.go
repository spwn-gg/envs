package hooks

import (
	"context"
	"io"
	"time"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// OnFail is what happens when a hook exits non-zero.
type OnFail string

// OnFail policies.
const (
	OnFailAbort    OnFail = "abort"
	OnFailContinue OnFail = "continue"
)

// Hook is one entry of a hook array with its templates rendered.
type Hook struct {
	Name string
	Run  string
	// Dir is the working directory, relative to the worktree when not absolute.
	Dir string
	// In names a container service to exec inside; empty runs on the host.
	In string
	// Inputs lists files whose content hash gates re-running the hook.
	Inputs  []string
	Timeout time.Duration
	OnFail  OnFail
}

// Options carries what every hook in a run shares.
type Options struct {
	// Env is the caller's environment plus the env's exported variables.
	Env []string
	// Worktree resolves relative Dir values.
	Worktree string
	// HashDir is .spwn/hooks, where <name>.hash files live.
	HashDir string
	// Log receives each hook's combined output.
	Log io.Writer
}

// Runner executes hook arrays.
type Runner struct{}

// NewRunner returns a Runner.
func NewRunner() *Runner {
	return &Runner{}
}

// Run executes hooks in order under opts, skipping hooks whose inputs are
// unchanged, and stops at the first failure whose OnFail is OnFailAbort.
func (r *Runner) Run(ctx context.Context, hooks []Hook, opts Options) error {
	return spwnerr.NotImplemented("hooks.Run")
}
