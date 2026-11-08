package worktree

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Mode is a worktree fork mode.
type Mode string

// Fork modes. Clone and Shared ship in P0; Branch is P1.
const (
	ModeClone  Mode = "clone"
	ModeShared Mode = "shared"
	ModeBranch Mode = "branch"
)

// Request describes one fork.
type Request struct {
	// Parent is the absolute path of the worktree to fork.
	Parent string
	Mode   Mode
	// Slug is the child's 4-character slug used for the sibling directory and
	// the spwn/<slug> branch.
	Slug string
	// Env is the caller's environment, used for git invocations.
	Env []string
}

// Result is where the fork ended up.
type Result struct {
	// Path is the child's worktree; equal to Parent under ModeShared.
	Path string
	// Branch is the branch checked out in the child, empty under ModeShared.
	Branch string
}

// Forker performs worktree forks and removals.
type Forker struct{}

// NewForker returns a Forker.
func NewForker() *Forker {
	return &Forker{}
}

// Fork creates the child worktree described by req.
func (f *Forker) Fork(ctx context.Context, req Request) (Result, error) {
	return Result{}, spwnerr.NotImplemented("worktree.Fork")
}

// Remove deletes a worktree created by Fork or by spwn worktree create.
func (f *Forker) Remove(ctx context.Context, path string, env []string) error {
	return spwnerr.NotImplemented("worktree.Remove")
}
