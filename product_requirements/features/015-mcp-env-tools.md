# 015: Env-scoped MCP tools: `env_fork`, `env_reset`, `env_snapshot`, `env_logs`

**Status:** Done
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-27
**Requirements:** R9 (`env_status`, `env_logs`, `env_reset`, `env_fork` over MCP; a fork returns the new env's ports
and URL); the `env_snapshot` row of the spec's tool table
**Related:** [013](013-env-lock.md) (the MCP transport, `env_status`, `env_lock`, `env_unlock`, AGENT.md),
[005](005-world-fork.md) (the fork verb and `max_forks`), [004](004-golden-snapshots-and-reset.md) (reset and save),
[007](007-daemon.md) (jobs), design [§7 Agent surface](../../design/001-architecture.md), milestone 6

## Summary

`spwn mcp` serves `env_fork`, `env_reset`, `env_snapshot` and `env_logs` next to the tools PRD 013 shipped, so an
agent can fork, reset, snapshot and read the logs of its own env without shelling out. The server's `tools/list`,
the Tools line of the generated `AGENT.md` and the docs name the same set, by construction.

## Problem / motivation

PRD 013 built the MCP transport and three tools and left the rest "with R9". Since then two user-facing surfaces
have claimed the whole set: `.spwn/AGENT.md` tells the agent it can call `env_fork`, `env_reset`, `env_snapshot`,
`env_logs` and `env_exec`, and `site/docs/mcp.html` marks them "Exposed: always". A `tools/call` for any of them
answers "unknown tool". An agent that trusts the file it was pointed at fails on its first fork.

The daemon already runs `fork`, `reset` and `snapshot` as jobs for the CLI, `max_forks` is enforced in the engine
(PRD 005), and `engine.Logs` serves `spwn logs`. What is missing is the wiring in `internal/mcp` and the discipline
that keeps the three surfaces in step. Goal 3 of [overview.md](../overview.md) ("experiment safely on a copy")
depends on the agent being able to fork from inside its session.

## User stories

- As an **agent**, I want to call `env_fork` before a destructive migration so that I try it on a copy and get the
  copy's ports and URL back in the same call.
- As an **agent**, I want to call `env_reset` after I broke the database so that my env returns to its base snapshot
  without my asking the human.
- As an **agent**, I want `env_snapshot` to save a known-good state so that a later `env_reset` with `to` returns
  to it.
- As an **agent**, I want `env_logs` for a service so that I read why it failed without leaving the MCP session.
- As a **developer**, I want `AGENT.md` and the docs to list exactly the tools the server answers so that the
  agent never calls a tool that does not exist.

## Requirements

### Functional

- **FR-1 `env_fork`.** Input `name` (optional label) and `worktree` (`clone` or `shared`; empty uses
  `[fork].worktree`). Runs the daemon's `fork` job on the server's env and blocks until it finishes (design §1.1).
  Returns the engine's fork result: child `id`, `slug`, `worktree`, `branch`, `ports`, `urls`, `pause_ms`, and the
  `lock` object when the lock is on. `[agent].max_forks` applies as for `spwn fork` (PRD 005); the error is the
  tool's error. With `wait = false` the call returns at once with the job id (`spwn job attach <id>` follows it).
- **FR-2 `env_reset`.** Input `to` (optional snapshot id). Runs the daemon's `reset` job on the server's env and
  returns the env's status afterwards (the same JSON as `env_status`). A parked env's reset acts on data only
  (PRD 013 FR-10) and still returns its status.
- **FR-3 `env_snapshot`.** Input `name` (optional). Runs the daemon's `snapshot` job on the server's env and
  returns the snapshot's metadata (`id`, `name`, `created`, `entries`, `size`, `env`).
- **FR-4 `env_logs`.** Input `service` (optional; all services when empty), `lines` (default `[agent].logs_tail`,
  200 when unset) and `grep` (a regular expression). Reads the env's logs as `spwn logs` does, without a daemon,
  and returns the text. Never follows.
- **FR-5 Scope and lease.** Every tool acts on the server's env only (design §7); a fork's child is created under
  it. Unscoped, each tool returns the PRD 013 error that says how to scope the server. Each mutating call renews
  the env lock's lease as `env_status` does; a call on an env whose lock was lost fails with the FR-6 error of
  PRD 013 naming the new holder.
- **FR-6 One list.** The server's `tools/list` is the only source of the tool set: the Tools line of `AGENT.md`
  (`internal/agentctx`) is rendered from the set the server serves for that spec, not from `[agent].tools`. A tool
  in `[agent].tools` that this build does not serve is neither listed nor named in `AGENT.md`.
- **FR-7 `env_exec` is not served** (see Out of scope). It stays in `[agent].tools`'s default so an existing
  `spwn.toml` keeps validating, is not listed by `tools/list`, and is not named in `AGENT.md`. The docs mark it as
  not built yet.

### Non-functional

- **NFR-1** Tool failures are MCP results with `isError` carrying the daemon's error code and message (PRD 013), so
  the agent reads `max_forks` or `lock_lost` and acts on it; the transport never returns a JSON-RPC error for a
  failed job.
- **NFR-2** Secret values never cross the MCP boundary: fork, reset and snapshot results carry none; `env_logs`
  returns what the service wrote, as `spwn logs` does.
- **NFR-3** `env_fork` and `env_reset` cancel their job when the transport closes mid-call, as `env_lock` does.
- **NFR-4** Unit tests run against the existing fake daemon in `internal/mcp` with no Docker, daemon or Postgres;
  `env_logs` is tested against log files in `t.TempDir()`.

## Interface

```text
tools/list  →  env_status, env_logs, env_reset, env_snapshot, env_fork
               [+ env_lock, env_unlock when [limits] active ≥ 1; + env_destroy with --enable-destroy]
```

| Tool | Input | Output |
| --- | --- | --- |
| `env_fork` | `name` (string), `worktree` (`"clone"` or `"shared"`), `wait` (bool, default `true`) | fork result: `id`, `slug`, `parent`, `worktree`, `branch`, `ports`, `urls`, `pause_ms`, `lock`; or `{job_id}` with `wait = false` |
| `env_reset` | `to` (snapshot id) | the env's status |
| `env_snapshot` | `name` (string) | snapshot metadata: `id`, `name`, `created`, `entries`, `size`, `env` |
| `env_logs` | `service` (string), `lines` (int), `grep` (regexp) | `{text, lines}` |

`AGENT.md` Tools line for a spec with the lock off:

```text
The `spwn` MCP server acts on this env and its forks only: `env_fork`, `env_logs`, `env_reset`, `env_snapshot`, `env_status`.
```

## Acceptance criteria

- [x] `tools/list` from `spwn mcp` on an env with the lock off returns exactly `env_status`, `env_logs`,
      `env_reset`, `env_snapshot`, `env_fork`; with `active ≥ 1` it adds `env_lock` and `env_unlock`. (unit, fake
      daemon)
- [x] `env_fork` sends a `fork` job for the server's env with the given label and mode and returns the child's
      ports and URLs; a failed job (for example `max_forks`) is an `isError` result with the daemon's message. (unit)
- [x] `env_fork` with `wait = false` returns a job id without waiting. (unit)
- [x] `env_reset` sends a `reset` job with `to` and returns the status the job produced. (unit)
- [x] `env_snapshot` sends a `snapshot` job with `name` and returns the snapshot id. (unit)
- [x] `env_logs` returns the last `lines` lines of the named service's log file, filtered by `grep`; `lines` defaults
      to `[agent].logs_tail`. (unit against a fake reader for the defaults; the daemon test below reads a real log
      file and rejects a bad `grep`)
- [x] Every tool on an unscoped server returns the error that names `SPWN_ENV_ID`. (unit)
- [x] The `AGENT.md` Tools line equals the server's `tools/list` for the same spec: the engine renders it from the
      served set, and a tool only in `[agent].tools` (such as `env_exec`) is absent from both. (unit, golden files
      in `internal/agentctx/testdata`)
- [x] `site/docs/mcp.html`'s Exposed column and sample `AGENT.md`, and `site/docs/status.html`, match the served
      set and mark `env_exec` as not built. (manual check)
- [x] Against a real daemon on a temp socket (the existing `internal/mcp` daemon test world): `env_snapshot` then
      `env_reset` with `to` on a process-service env succeeds and `env_status` reports `running`. (unit, no Docker)
- [x] `gofmt -l .`, `go vet ./...` and `go test ./...` pass.

## Out of scope

- **`env_exec`.** There is no engine verb that runs a command "inside a service": container services have
  `Runtime.Exec`, but what it means for a host-process service (its cwd and environment? a shell?) is undecided,
  and `[agent].exec_services` is parsed but unenforced. It gets its own PRD once that is decided; until then it is
  neither served nor advertised (FR-7).
- `env_destroy` beyond what PRD 013 left (listed only with `--enable-destroy`; still unimplemented).
- Resolving the env from the MCP client's `roots/list` (design §7); `SPWN_ENV_ID` and the worktree stay the two
  ways.
- Acting on a descendant env by id (`env` argument). v1 tools act on the server's own env; a fork's child gets its
  own `spwn mcp` in its worktree.
- The official MCP Go SDK (PRD 013 decision stands).
- `.spwn/env` (R10) and the Herdr or Cursor install paths (R11, R12).

## Edge cases and failure modes

- **Fork of a parked env** is created parked (PRD 013 FR-10); the result's `lock` object says so and the ports and
  URL are still returned.
- **Lock lost** between calls: the daemon's `fork` fails with `lock_lost` naming the new holder; the tool returns
  it as `isError`. `reset` and `snapshot` act on data and succeed (PRD 013).
- **Transport closes during a fork**: the job is cancelled like a Ctrl-C on `spwn fork` (PRD 007 FR-8); the engine's
  teardown invariants hold.
- **`spwn.toml` no longer loads** (edited mid-session): the daemon's `loadSpecWith` falls back to the recorded spec
  as for the CLI; the tool error otherwise names the file and line.
- **`env_logs` on a stopped env** reads what is still on disk, as `spwn logs` does; a service with no log yet
  returns empty text, not an error. A bad `grep` regexp is a tool error.
- **No daemon running**: the first mutating call starts one, as the CLI does; `env_logs` reads files and the
  container runtime and never starts one (`env_status` may, to renew the lease, as PRD 013 left it).
- **Concurrent calls**: tool calls run concurrently (PRD 013); mutations are serialized per env by the daemon's job
  keys, so `env_status` answers while `env_fork` runs and two `env_fork`s queue rather than race `max_forks`
  (PRD 005 decision).

## Open questions / decisions

- **Decision (2026-11-27, user):** fix A, "serve the tools", chosen over removing them from `AGENT.md` and the
  docs; PRD approved as drafted, with `env_exec` out of scope and `wait = false` kept on `env_fork` (design §1.1).
- **Decision (2026-11-27, drafted):** `env_exec` is deferred to its own PRD rather than half-built: R9 does not list
  it, and its semantics for host-process services are undefined. The default `[agent].tools` keeps the name so no
  existing config breaks.
- **Decision (2026-11-27, drafted):** the engine asks `internal/mcp` which tools are served (one function over the
  spec) instead of keeping its own copy of the filter in `agentTools`, so AGENT.md cannot drift from `tools/list`
  again.
- **Decision (2026-11-27):** the MCP server tests in `internal/mcp` moved to the external package `mcp_test`: the
  engine now imports `internal/mcp` for `Served`, and the daemon-backed test imports the engine, which Go rejects
  as a cycle inside the package's own tests. Only exported names were needed.
- **Decision (2026-11-27):** fork, reset and snapshot results pass through the daemon's JSON unchanged (the CLI
  decodes the same payloads), so `internal/mcp` keeps not importing the engine.
- **Decision (2026-11-27):** `env_fork` keeps `wait = false` (design §1.1; the CLI has `--detach`). It returns the
  job id; `spwn job attach <id>` follows the job.
