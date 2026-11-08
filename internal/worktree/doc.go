// Package worktree forks a git worktree alongside the env it belongs to.
//
// Responsibility: the clone, shared and branch fork modes. clone makes a
// copy-on-write copy of the worktree directory as a sibling on the same
// filesystem, rewrites the .git gitdir pointer, runs git worktree repair and
// creates branch spwn/<slug>; shared reuses the parent's path with state
// under .spwn/forks/<slug>/; branch (P1) uses git worktree add and applies the
// uncommitted diff.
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
