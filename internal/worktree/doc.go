// Package worktree forks a git worktree alongside the env it belongs to.
//
// Responsibility: the clone fork mode and removal of forked worktrees. Clone
// copies the whole worktree directory as a sibling on the same filesystem
// (through the caller's copy-on-write CopyTree), drops the copied .git and
// spwn state, registers the copy as a linked worktree via a temporary
// `worktree add --no-checkout` whose .git file is moved in, repairs the link,
// and installs a copy of the parent's index, so the child is on a new branch
// at the parent's HEAD with exactly the parent's uncommitted changes. Remove
// deletes a forked worktree and its branch only when nothing would be lost.
// The shared mode needs no git work (the engine reuses the parent's path);
// branch mode is P1 (R19).
//
// Invariants:
//   - Children are siblings of the parent worktree so clonefile and reflink
//     work for node_modules and build caches.
//   - git is driven through its CLI with the caller's environment.
//   - Removing a worktree never deletes a branch with unpushed commits.
//
// It must never operate on a path that is inside another repository's tree,
// run sudo, or modify the parent's index or working files.
package worktree
