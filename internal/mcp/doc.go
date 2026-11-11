// Package mcp is the stdio MCP server an agent drives its env with (R9).
//
// Responsibility: expose env_status, env_logs, env_exec, env_reset,
// env_snapshot and env_fork (env_destroy exists but is off by default; env_lock
// and env_unlock appear when [limits].active >= 1, PRD 013) over
// the official MCP Go SDK on stdin and stdout, resolve which env the session
// belongs to (SPWN_ENV_ID, then .spwn/env in cwd, then MCP roots, then the
// single env of the repo), and forward each tool call to the daemon through
// package client.
//
// Invariants:
//   - The server acts only on its own env and that env's descendants; a tool
//     call naming any other env is refused.
//   - Fork results return ports and URLs; they never return secrets, and
//     env_exec output is passed through, not stored.
//   - env_fork blocks by default and offers wait=false for the job id.
//
// It must never write the registry, bind a network port, or run with an env
// it could not resolve (the tool error says how to scope it).
package mcp
