# 002: Port blocks and the registry

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R2
**Related:** [001](001-spwn-toml-parser.md), [014](014-minimal-preview.md), [021](021-reaper-and-limits.md)

## Summary

Give every environment its own block of host ports, export the named ports as environment variables, and keep a
registry of allocations that survives restarts and can be reconciled after a crash.

## Problem / motivation

Every dev server wants 3000, 5432 or 8080. Agents on parallel branches collide on ports and blame their own code.
There is no standard way to allocate ports across agent environments; spwn's registry is that standard for one
machine.

## User stories

- As a **developer**, I want **each env to get non-overlapping ports automatically** so that **four agents can run the full stack at once**.
- As a **service author**, I want **named ports as env vars** so that **my app reads `$SPWN_PORT_API` instead of a hard-coded number**.
- As an **operator**, I want **`spwn doctor` to find and free leaked ports** so that **a crashed run doesn't poison later runs**.

## Requirements

### Functional

- **FR-1:** Allocate one contiguous port block per env at create time from a configurable range.
- **FR-2:** Map each named port in `spwn.toml` to a port in the block and export it as an env var to services, hooks, `.spwn/env` and MCP responses.
- **FR-3:** Persist allocations in a registry on disk keyed by env id, with the worktree path and creation time.
- **FR-4:** Release the block on `spwn down`.
- **FR-5:** `spwn doctor` reconciles the registry: removes entries for envs whose worktree or data dir is gone, and frees ports they held.

### Non-functional

- **NFR-1:** Allocation is idempotent: repeated `spwn up` in the same env returns the same block.
- **NFR-2:** Concurrent allocations from different worktrees never overlap (registry is locked during allocation).
- **NFR-3:** The registry is the single source of truth shared by the CLI, MCP server and proxy.

## Interface

```bash
spwn up            # allocates a block on first run, reuses it after
spwn status        # prints the port map: name -> host port
spwn doctor        # reports and fixes stale registry entries
```

Env var naming convention (to confirm): `SPWN_PORT_<NAME>` for each named port, plus `SPWN_ENV_ID`.

## Acceptance criteria

- [ ] Two envs created on one machine receive port blocks with no overlapping ports.
- [ ] Every named port in `spwn.toml` is present as an env var in service processes, hooks and `.spwn/env`, with the value from the env's block.
- [ ] Running `spwn up` twice in the same env yields the same port block (idempotent).
- [ ] A port in the candidate block already bound by a non-spwn process is skipped; the env still gets a complete block.
- [ ] `spwn down` releases the block and a new env can receive it.
- [ ] Two `spwn up` runs started at the same moment in different worktrees receive different blocks (race test).
- [ ] After `kill -9` during `spwn up`, `spwn doctor` leaves the registry with no allocation for an env that does not exist and no port held twice.
- [ ] The registry survives a restart of the machine's spwn processes: allocations made before are visible after.
- [ ] The allocatable range is configurable and the default is documented.

## Out of scope

- Remote or cross-machine port allocation (team server, R23).
- The `*.localhost` proxy that fronts the primary port (R14).

## Edge cases and failure modes

- Range exhausted: `spwn up` fails with the count of live envs and a pointer to `spwn down` / the reaper.
- Registry file corrupted: `spwn doctor` rebuilds it from live state (data dirs, worktrees, running services) and says what it recovered.
- Registry written by a newer spwn version: refuse with a clear message rather than guess.

## Open questions / decisions

- Registry location and format (e.g. `~/.spwn/registry.json` vs. SQLite). Favor a single file with a lock; SQLite only if the proxy and reaper need concurrent writers.
- Exact env var names; must match what `spwn init` and AGENT.md print.
