// Package client is the client side of the daemon's socket API.
//
// Responsibility: connect to the daemon socket, start the daemon when it is
// not running and the verb mutates, send api.Request values with the caller's
// environment and cwd attached, and stream job events until done.
//
// Invariants:
//   - Read-only verbs do not start a daemon; the CLI reads the registry
//     directly for those.
//   - Starting the daemon re-execs this binary detached from the client's
//     terminal, and the client waits for the socket to appear.
//   - A version mismatch reported by the daemon is surfaced, and the client
//     asks for a re-exec rather than talking to an old protocol.
//
// It must never write the registry or the port table itself.
package client
