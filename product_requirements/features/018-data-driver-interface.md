# 018: Data driver interface: Layerbase, PGX, Redis, SQLite

**Status:** Draft
**Priority:** P1
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R18
**Related:** [005](005-data-entries-directories-and-postgres.md), [006](006-atomic-world-fork.md), [026](026-remote-data-drivers.md)

## Summary

Define the Go interface every data entry kind implements, add Redis and SQLite entries, and offer Layerbase and PGX
as optional drivers for Postgres, so spwn reuses database-branching tools instead of building one.

## Problem / motivation

DB forking is a commodity; the strategy says use these tools as drivers and benchmark against them. A stable
interface keeps the world fork generic over entry kinds.

## User stories

- As a **developer**, I want **Redis and SQLite as data entries** so that **my whole stack forks, not just Postgres**.
- As a **PGX user**, I want **spwn to use PGX for the database** so that **I keep the tool I already trust**.

## Requirements

### Functional

- **FR-1:** `DataDriver` interface: `Provision`, `Snapshot`, `Fork`, `Reset`, `Teardown`, `Status`, each taking `context.Context`.
- **FR-2:** Built-in kinds: `directory`, `postgres`, `redis` (RDB/AOF directory), `sqlite` (file).
- **FR-3:** Optional drivers `layerbase` and `pgx` for Postgres entries, selected by `driver = "..."`; absence of the tool gives a clear error.
- **FR-4:** A conformance test suite every driver passes.

### Non-functional

- **NFR-1:** Drivers are selected at runtime; the binary stays single and static.
- **NFR-2:** Unit tests use fakes; real drivers run under an integration tag.

## Interface

```toml
[data.db]
kind = "postgres"
driver = "pgx"        # default: builtin

[data.cache]
kind = "redis"

[data.local]
kind = "sqlite"
path = "var/app.db"
```

## Acceptance criteria

- [ ] The `DataDriver` interface is documented and the `directory` and `postgres` kinds from [005](005-data-entries-directories-and-postgres.md) implement it unchanged in behavior.
- [ ] `redis` entries provision a Redis per env from an image, persist to the data root, and fork and reset so that keys set after fork are absent in the parent.
- [ ] `sqlite` entries fork and reset a database file, and a fork taken under writes opens without corruption.
- [ ] `driver = "layerbase"` and `driver = "pgx"` fork a Postgres entry through that tool, and the forked database contains the parent's data.
- [ ] Selecting a driver whose tool is not installed fails with the tool name and install pointer; nothing partial remains.
- [ ] The conformance suite runs against every built-in kind and both optional drivers (integration tag) and passes.
- [ ] A world fork over an env with all four kinds yields a consistent child (integrity check per entry).

## Out of scope

- Remote branches (Neon, Xata): R26.
- MySQL, MongoDB and other engines; add via the interface when asked.

## Edge cases and failure modes

- Redis with AOF rewrite in progress during a fork: snapshot is crash-consistent; the child replays the AOF.
- Driver licensing: confirm Layerbase and PGX licenses allow bundling or invoking (open decision in `overview.md`).

## Open questions / decisions

- Should optional drivers be discovered on PATH or declared with an explicit binary path?
- Does the interface expose a "pause/resume" hook for APFS-style forks, or does the engine pause the service process instead?
