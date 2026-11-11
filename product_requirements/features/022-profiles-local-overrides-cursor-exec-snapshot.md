# 022: Profiles, `spwn.local.toml`, Cursor integration, `env_exec` and `env_snapshot`

**Status:** Draft
**Priority:** P1
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R22
**Related:** [001](001-spwn-toml-parser.md), [007](007-golden-snapshots-and-reset.md), [009](009-env-scoped-mcp-server.md), [011](011-claude-code-integration.md)

## Summary

Four v1.0 completions: profiles to run a subset of services, an uncommitted `spwn.local.toml` for per-machine
overrides, a Cursor integration equivalent to the Claude Code one, and two more MCP tools: `env_exec` to run a
command in the env and `env_snapshot` to save a named state to reset to.

## Problem / motivation

Teams need to run "api only" or "with the worker"; individuals need local tweaks without committing them; Cursor
users need the same hook treatment; and agents asked for a shell and for checkpoints during the validation release.

## User stories

- As a **developer**, I want **`--profile api`** so that **I don't start services I'm not working on**.
- As a **developer**, I want **a local override file** so that **my port range differs from the committed one**.
- As a **Cursor user**, I want **the same worktree hooks** so that **spwn works with my editor**.
- As an **agent**, I want **`env_snapshot` before a migration** so that **I can reset to it if it fails**.
- As an **agent**, I want **`env_exec`** so that **I run `psql` against my own database without guessing ports**.

## Requirements

### Functional

- **FR-1:** `[profiles.<name>]` lists services; `spwn up --profile <name>` starts only those and their dependencies; `spwn check` validates profile members.
- **FR-2:** `spwn.local.toml` is merged over `spwn.toml` with documented precedence and is never committed (`init` adds it to ignore guidance).
- **FR-3:** `spwn install cursor` mirrors [011](011-claude-code-integration.md): worktree hooks and MCP entry.
- **FR-4:** `env_exec` runs a command in the env's context (env vars, worktree cwd; or inside a named service's container) and returns stdout, stderr and exit code.
- **FR-5:** `env_snapshot` saves a named snapshot of the current data state; `env_reset` accepts a snapshot name.

### Non-functional

- **NFR-1:** `env_exec` output is redacted like logs and capped in size.
- **NFR-2:** Named snapshots use the same storage and pruning as golden snapshots.

## Interface

```bash
spwn up --profile api
spwn install cursor
```

MCP: `env_exec { command, service? }`, `env_snapshot { name }`, `env_reset { snapshot? }`.

## Acceptance criteria

- [ ] `spwn up --profile api` starts the profile's services plus their `depends_on` closure and nothing else.
- [ ] A profile naming an undeclared service is a `spwn check` error.
- [ ] Values in `spwn.local.toml` override the same keys in `spwn.toml`; the merged result is what `spwn check --resolved` prints.
- [ ] After `spwn install cursor`, a new Cursor worktree runs `spwn up`, removal runs `spwn down`, and the `env_*` tools are available; install is idempotent.
- [ ] `env_exec` returns stdout, stderr and exit code for a command run with the env's variables; `service` runs it inside that service's container when applicable.
- [ ] `env_exec` output never contains secret values and is truncated with a notice beyond the cap.
- [ ] `env_snapshot` followed by writes followed by `env_reset { snapshot }` returns the data to the named snapshot; `env_reset` with no name still resets to the golden base.
- [ ] Named snapshots appear in `spwn snapshot list` and are prunable.

## Out of scope

- Remote exec on a team server (R23).
- Profiles that change data entries (profiles select services only).

## Edge cases and failure modes

- `env_exec` with a long-running command: timeout and kill process group.
- Snapshot name collision: refuse unless `overwrite` is set.
- `spwn.local.toml` references a profile that doesn't exist: check error with file and line in the local file.

## Open questions / decisions

- Cursor's worktree hook mechanism at implementation time; it may need a different install shape than Claude Code.
- Should `env_exec` be allowed by default, or gated by a `spwn.toml` flag for cautious teams?
