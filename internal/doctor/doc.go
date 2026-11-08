// Package doctor checks spwn's invariants on a machine and repairs them.
//
// Responsibility: compare the registry against reality and report structured
// findings: ports without an env, data dirs or worktrees without a record,
// records whose processes are gone, labelled containers no record owns, a
// stale singleton lock, *.localhost resolution, and missing filesystem
// capabilities (with the one-time zfs allow or btrfs setup to run). Fix
// applies the repairs the findings describe. The same checks are the test
// oracle for the failure-injection suite.
//
// Invariants:
//   - Check is read-only and never needs the daemon.
//   - Fix takes the singleton lock, so it runs against a stopped daemon or
//     routes through a running one; it never writes the registry alongside a
//     live daemon.
//   - Fix removes only what no record references and what spwn created
//     (its label, its directories, its lock).
//
// It must never run sudo, delete a worktree with uncommitted work, or touch
// containers without the spwn.env label.
package doctor
