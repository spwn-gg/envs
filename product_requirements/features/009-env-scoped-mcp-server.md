# 009: Env-scoped MCP server

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R9
**Related:** [006](006-atomic-world-fork.md), [007](007-golden-snapshots-and-reset.md), [010](010-agent-context-files.md), [011](011-claude-code-integration.md), [022](022-profiles-local-overrides-cursor-exec-snapshot.md)

## Summary

The MCP front door the agent calls. It exposes `env_status`, `env_logs`, `env_reset` and `env_fork`, acts only on its
own env and that env's children, and returns a complete new world (ports and URL) from a fork.

## Problem / motivation

Agents use forks when a fork is one call away. Goal 3 in `overview.md`: agents drive their own env over MCP. The
edge over DB-only tools is env-scoped semantics: a fork returns a new world, not a connection string.

## User stories

- As an **agent**, I want **`env_fork` to hand me ports and a URL** so that **I can start testing in the copy immediately**.
- As an **agent**, I want **`env_logs` for a failing service** so that **I debug without shell access to the host**.
- As a **developer**, I want **the agent unable to touch other worktrees' envs** so that **a confused agent can't reset my work**.

## Requirements

### Functional

- **FR-1:** Tools: `env_status`, `env_logs`, `env_reset`, `env_fork`.
- **FR-2:** The server resolves its env from the worktree it is started in and refuses any env id outside that env and its descendants.
- **FR-3:** `env_fork` returns `{ env_id, worktree, ports, url }` for a ready child.
- **FR-4:** `env_status` returns services with readiness state, ports, URL, parent id, data entries.
- **FR-5:** `env_logs` returns the last N lines for a service, optionally since a timestamp.
- **FR-6:** `env_reset` resets to the golden snapshot and returns the resulting status.

### Non-functional

- **NFR-1:** No secret values in any response (R20 later; today no secrets exist to leak, but responses must be built from redacted sources).
- **NFR-2:** Transport is stdio; if a network transport is added it binds 127.0.0.1 only.
- **NFR-3:** Tool descriptions tell the agent when to fork or reset, matching AGENT.md.

## Interface

```bash
spwn mcp            # stdio MCP server for the env of the current worktree
```

`.mcp.json` entry:

```json
{ "mcpServers": { "spwn": { "command": "spwn", "args": ["mcp"] } } }
```

## Acceptance criteria

- [ ] An MCP client lists exactly the four tools with schemas and descriptions.
- [ ] `env_status` reports each service's readiness, the port map, the URL and the parent env id, matching `spwn status`.
- [ ] `env_logs` returns the most recent lines for a named service and errors for an unknown service.
- [ ] `env_reset` returns the env to its golden snapshot and the returned status shows all services ready.
- [ ] `env_fork` creates a child and returns its env id, worktree path, port map and URL; the URL responds.
- [ ] Any tool call naming an env that is not this env or one of its descendants is refused with an error, verified with two sibling envs.
- [ ] Responses never contain values from the secret store or the host's environment beyond the `SPWN_*` set.
- [ ] The server starts from `.mcp.json` in the worktree and resolves the env without extra configuration.
- [ ] The server opens no listening network socket in stdio mode.

## Out of scope

- `env_exec` and `env_snapshot` (R22).
- Policy on which data an agent may touch (team tier).

## Edge cases and failure modes

- Env not yet up when the server starts: tools return a clear "env not running" error and `env_status` explains how to start it.
- Fork fails midway: error returned, no child registered.
- Logs very large: `env_logs` caps output and says so.

## Open questions / decisions

- MCP library: official Go SDK vs. a minimal in-tree implementation. The official SDK is a dependency worth taking if stable.
- Should `env_fork` block until the child is ready, or return early with a status to poll? This PRD assumes blocking with a timeout.
