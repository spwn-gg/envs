// Package ports allocates the port block each environment owns (R2).
//
// Responsibility: pick a block inside the configured range (hash(env id) mod
// blocks, then bind-probe each port and move on when one is taken), hand out
// named offsets inside the block, and produce the <NAME>_PORT variables
// services and hooks see.
//
// Invariants:
//   - A block belongs to exactly one env and is released only when that env's
//     record is deleted; the registry is the record of ownership, not this
//     package.
//   - Allocation is driven by the daemon; clients never allocate.
//   - Probing binds 127.0.0.1 only and closes the listener immediately.
//
// It must never keep listeners open, hold state across calls that the registry
// does not also hold, or hand out ports outside the configured range.
package ports
