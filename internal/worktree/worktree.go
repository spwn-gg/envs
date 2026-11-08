package worktree

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// CloneRequest describes a clone-mode worktree fork (PRD 005 FR-6).
type CloneRequest struct {
	// Parent is the worktree being forked: a linked worktree or the repository's main checkout.
	Parent string
	// Dst is the new worktree's path; it must not exist.
	Dst string
	// Branch is created at the parent's HEAD and checked out in Dst.
	Branch string
	// CopyTree copies a directory tree (the data/fs backend's Clone); dst must not exist.
	CopyTree func(ctx context.Context, src, dst string) error
	// KeepState lists paths under the parent's .spwn/ to keep in the copy (e.g. "hooks"); the rest of .spwn/ is
	// dropped.
	KeepState []string
	// Env is the environment git runs with.
	Env []string
}

// CloneResult reports the new worktree.
type CloneResult struct {
	Path   string
	Branch string
	// Base is the commit the branch starts at (the parent's HEAD).
	Base string
}

// Clone copies Parent's whole working tree (tracked, untracked and ignored files) to Dst with CopyTree and registers
// it as a linked worktree of the same repository on a new Branch at the parent's HEAD, with a copy of the parent's
// index, so `git status` in Dst matches the parent's. On failure nothing is left behind: no directory, no
// worktree registration, no branch.
func Clone(ctx context.Context, req CloneRequest) (CloneResult, error) {
	return CloneResult{}, spwnerr.NotImplemented("worktree.Clone")
}

// Sibling returns "<parent>-<slug>", or with a numeric suffix ("-2", "-3", ...) if that path exists.
func Sibling(parent, slug string) string {
	return parent + "-" + slug
}

// RemoveResult says whether Remove removed the worktree, and why not.
type RemoveResult struct {
	Removed bool
	// Reason is set when Removed is false: "uncommitted changes" or "N commits not on another branch".
	Reason string
}

// Remove removes the linked worktree at path and deletes branch, but only when the worktree has no uncommitted
// changes (ignored files do not count) and branch has no commits beyond base; otherwise it leaves both and says
// why. force removes regardless. A path that is not a registered worktree is not an error.
func Remove(ctx context.Context, path, branch, base string, force bool, env []string) (RemoveResult, error) {
	return RemoveResult{}, spwnerr.NotImplemented("worktree.Remove")
}
