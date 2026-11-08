// Package cli is the command-line front door hosts call.
//
// Responsibility: parse the verb and its flags with the standard library flag
// package, print usage, run read-only verbs (status, logs, check, list,
// doctor --check) straight from the registry, send mutating verbs (up, down,
// fork, reset, snapshot) to the daemon through package client and stream
// their job logs, and start the daemon, MCP server or proxy when asked.
//
// Invariants:
//   - Every verb accepts --json and then prints exactly one JSON document (or
//     one JSON line per job event) on stdout, with human text on stderr.
//   - Exit codes are stable: 0 success, 1 failure, 2 usage error or
//     unimplemented verb.
//   - The CLI is a thin client: it never writes the registry or allocates
//     ports itself, and it carries the caller's environment and cwd on every
//     request.
//
// It must never start services in-process except under up --foreground.
package cli
