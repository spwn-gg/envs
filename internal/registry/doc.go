// Package registry persists what spwn knows about every environment.
//
// Responsibility: the per-env records under $XDG_STATE_HOME/spwn/envs/<ulid>.json,
// the worktree index under worktrees/<sha256(path)>, and the singleton lock
// that makes the daemon unique.
//
// Invariants:
//   - The daemon is the only writer. CLI and MCP clients open the store
//     read-only; doctor --fix takes the singleton lock first, so it writes only
//     against a stopped daemon or through a running one.
//   - Every write is atomic: temp file in the same directory, fsync, rename.
//   - A record is the source of truth for what spwn has allocated (ports, data
//     roots, pgids, container ids); doctor reconciles the machine against it.
//   - Records hold process identity (pgid plus start time), never a bare pid.
//
// It must never store app runtime secrets or the caller's environment, and it
// must never start, stop or signal anything.
package registry
