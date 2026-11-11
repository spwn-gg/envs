# 006: Atomic world fork

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R6
**Related:** [005](005-data-entries-directories-and-postgres.md), [007](007-golden-snapshots-and-reset.md), [009](009-env-scoped-mcp-server.md), [015](015-benchmark-harness.md), [019](019-worktree-fork-modes.md)

## Summary

Fork a running environment, every data entry plus the worktree, as one operation that yields a complete new world
with its own ports and URL. On ZFS and btrfs the fork happens without stopping services; on APFS all services pause
together briefly. This is the wedge.

## Problem / motivation

Database branches fork one database. Nothing forks the whole environment as one unit while it runs. Workflow 3
(experiment safely on a copy) needs the copy ready in seconds with the same data, and nothing done to it affecting
the original.

## User stories

- As an **agent**, I want to **call one fork and get a new world** so that **I can try a risky change against the state I've built up**.
- As a **developer**, I want **forks that don't interrupt the services I'm using** so that **I can fork while a test run is in flight**.
- As a **platform engineer**, I want **the APFS pause measured and published** so that **I can decide whether laptops are good enough or team servers need ZFS**.

## Requirements

### Functional

- **FR-1:** `spwn fork` and `env_fork` create a child env from the current env in one command.
- **FR-2:** The fork covers every data entry and the worktree from the same instant.
- **FR-3:** The child gets its own env id, port block, URL and `.spwn/` files; its services are started and ready before the command returns.
- **FR-4:** ZFS / btrfs: snapshot the env's data root while services run; no pause.
- **FR-5:** APFS: pause all services together, clone, resume; report the pause duration.
- **FR-6:** ext4 and others without snapshots: copy with a warning.
- **FR-7:** A fork of a fork works; parent/child relationships are recorded in the registry.

### Non-functional

- **NFR-1:** 4 forks of the reference world (2 GB Postgres, Redis, uploads) mid-run in under 2 s total on ZFS or btrfs.
- **NFR-2:** A failed fork leaves nothing behind: no registry entry, no data dir, no ports, no containers.

## Interface

```bash
spwn fork                     # child of the current env; prints id, worktree, ports, URL
spwn fork --name try-migration
```

Over MCP, `env_fork` returns `{ env_id, worktree, ports: {name: port}, url }`.

## Acceptance criteria

- [ ] `spwn fork` on the reference repo produces a child env whose data entries and worktree match the parent at fork time, with distinct ports and URL, and all services ready.
- [ ] Writes made in the child after the fork do not appear in the parent, and writes in the parent do not appear in the child.
- [ ] On ZFS and btrfs, the fork completes with services running: a client issuing continuous requests to the parent during the fork sees no failed request.
- [ ] On APFS, all services of the env are paused and resumed together, and the measured pause duration is printed and logged.
- [ ] On ext4 without reflink, the fork succeeds by copying and prints a warning.
- [ ] Forking a world under write load yields a child whose Postgres starts cleanly and whose directory entries pass an integrity check (consistency test in the benchmark harness).
- [ ] A fork of a fork succeeds and the registry records the parent chain.
- [ ] Interrupting a fork (kill mid-way) leaves no new registry entry, data dir, port allocation or container; `spwn doctor` reports nothing to fix.
- [ ] Benchmark: 4 forks of the reference world mid-run under 2 s total on ZFS or btrfs, reproduced by the harness in [015](015-benchmark-harness.md).

## Out of scope

- Worktree fork modes other than the default (R19).
- Remote or cross-machine forks (R23).
- Live file sync into containers.

## Edge cases and failure modes

- Parent is not ready (service failing): fork is refused or proceeds with a warning; decide below.
- Data root spans filesystems: refuse to promise atomicity; fall back to per-entry snapshot with a warning.
- Disk nearly full: check free space before copying on ext4.
- `max_forks` reached (R21): clear error naming the limit.

## Open questions / decisions

- How Postgres participates: snapshot of its data directory inside the data root (crash-consistent, relies on WAL recovery) vs. PG18 clone of the database. See [005](005-data-entries-directories-and-postgres.md).
- Fork while the parent is unhealthy: allow or refuse?
- Default worktree mode for the fork before R19 lands (likely `branch`).
