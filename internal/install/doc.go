// Package install wires spwn into agent hosts (R11, R12, R22).
//
// Responsibility: for Claude Code, register the WorktreeCreate and
// WorktreeRemove hooks and the SessionStart hook in the project's settings and
// add the spwn entry to .mcp.json; for Herdr and Cursor, the equivalent
// configuration. Edits are idempotent and minimal.
//
// Invariants:
//   - Existing user configuration is preserved: spwn adds or updates only its
//     own entries and leaves everything else byte-for-byte.
//   - Every edit has a dry-run that prints the diff and changes nothing.
//   - Running install twice is a no-op the second time.
//
// It must never edit files outside the project (and the host's documented
// per-project config), install global hooks, or remove entries it did not add.
package install
