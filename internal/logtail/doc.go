// Package logtail reads service logs for the CLI and MCP.
//
// Responsibility: print the last N lines of one or more .spwn/logs/<svc>.log
// files, follow them as they grow, and filter by a pattern, interleaving
// services with a prefix.
//
// Invariants:
//   - Read-only: it opens log files for reading and never truncates,
//     rotates or writes them.
//   - It works without the daemon; the files are plain files services write
//     directly.
//
// It must never read files outside the env's log directory.
package logtail
