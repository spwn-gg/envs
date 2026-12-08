# 005: World fork

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-12-08 (bench-world rerun at full scale on the Compose-shaped schema; results below)
**Requirements:** R6 (and the fork half of R9's semantics: a fork returns the new env's ports and URL)
**Related:** [spec](../spec/spwn-yaml-v1.md) "Fork strategies", "Forking the worktree"; [design §4](../../design/001-architecture.md);
depends on [003](003-data-entries.md) and [004](004-golden-snapshots-and-reset.md)

## Summary

`spwn fork` copies a running env's whole world, meaning every data entry, the worktree, and fresh ports and URLs,
into a new child env in one operation while the parent keeps running. The parent is interrupted once, briefly, and
the length of that interruption is measured and reported. This is the product's wedge (R6) and what the public
benchmark (R15) measures.

## Problem / motivation

Overview workflow 3: "the copy is ready in seconds with the same data, and nothing done to it affects the
original." DB-only tools fork one database; spwn's claim is the whole world, consistently, mid-run. If the
services' data is copied one entry at a time, or while services write, the copy is inconsistent across services
(an upload whose row is missing) or corrupt.

## User stories

- As an **agent**, I want to fork my world before a destructive migration, try it on the copy, and keep my original
  untouched.
- As an **agent**, I want a fork that shares my code but not my data (`shared`), for "let me try this on a copy of
  the database".
- As a **developer**, I want each fork to have its own ports and URL, so that I can open the child and the parent
  side by side.
- As the **benchmark**, I want the parent's pause time reported for every fork.

## Requirements

### Functional

- **FR-1: Verb.** `spwn fork [--name <label>] [--worktree clone|shared] [--json]` forks the env of the current
  worktree. `--worktree` defaults to `fork.worktree` (default `clone`). `branch` mode is P1 (R19) and refused.
  The parent must be `running` or `degraded`.
- **FR-2: Child identity.** The child gets a new id, slug and port block, records `parent`, and is added to the
  parent's `children`. `--name` is stored as a label and shown in `status` and `list`.
- **FR-3: Hooks.** `pre_fork` hooks run in the parent's context before anything is copied. `post_fork` hooks run
  in the child's context after the copy, before any child service starts.
- **FR-4: One quiesce for all entries.** spwn builds one plan over every data entry so the parent is interrupted
  once:
  - **Checkpoint first.** A `dir` entry whose directory holds a Postgres cluster (`PG_VERSION` present) gets
    `CHECKPOINT` through `psql` with the entry's `url`, to shorten the child's crash recovery. If `psql` is
    missing or fails, spwn warns and continues, because the pause alone is crash-consistent.
  - **Atomic backend** (the env root is a ZFS dataset or btrfs subvolume and every entry is inside it): one
    snapshot of the root, then one clone for the child. No service is paused (`quiesce = "checkpoint"`).
  - **Per-file backend** (APFS, reflink, copy): `quiesce = "pause"`. Every service that owns a forked entry
    receives `SIGSTOP` to its process group, at the same time. Then `sync(2)` runs, every entry is cloned, and
    all of them receive `SIGCONT`. The time from the first stop to the last continue is the fork's `pause_ms`.
  - Entries with `fork = "empty"` get a fresh empty directory, `fork = "shared"` point the child at the parent's
    path, and `fork = "copy"` copies (inside the pause).
  - `quiesce = "none"` skips pausing that entry's service; `quiesce = "stop"` is refused until the daemon exists
    (milestone 3), because stopping a service owned by another process would trigger its restart policy.
- **FR-5: Child data is a clean start.** Before the child's services start, `postmaster.pid` is removed from any
  cloned Postgres cluster. Provision hashes travel with the cloned data (003 decision); if any entry was forked
  `empty`, the child's provision hashes are cleared so migrations re-run.
- **FR-6: Worktree, `clone` mode.** Before the pause (services do not write to the worktree), the parent's
  worktree is copied with the best available mechanism to a sibling directory `<parent>-<child-slug>`. The copy
  includes untracked and ignored files (`node_modules`, build caches) but excludes `.spwn/` except
  `.spwn/hooks/` (create-hook hashes, so dependency installs are skipped). The copy is registered as a git
  worktree on a new branch `fork.branch` (default `spwn/<child-slug>`) at the parent's HEAD, with the parent's
  index, so `git status` in the child shows exactly the parent's uncommitted changes.
- **FR-7: Worktree, `shared` mode.** The child uses the parent's worktree; its state directory is
  `.spwn/forks/<child-slug>/` and its env file, context and logs live there. The worktree index maps the path to
  the parent plus its shared children.
- **FR-8: Fork point.** After the copy and before the child starts, the child's data is snapshotted as its base
  (`fork@<child-id>`), so `spwn reset` in the child returns to the fork point (004 FR-12). It is deleted with the
  child.
- **FR-9: Child start.** The child comes up like `up` (002) with `post_fork` before infra services. Create hooks
  are re-run only if `fork.rerun_create` is true (default false for `clone`).
- **FR-10: Owner.** As with `up` in this milestone, `spwn fork` stays attached as the child's owner and supervises
  it until `SIGINT`/`SIGTERM`. It prints the child's summary first: id, slug, worktree, ports, URLs, `pause_ms`
  (`--json`: `engine.ForkResult`).
- **FR-11: Failure.** If anything fails before the parent is resumed, the parent is resumed first, always (a
  deferred `SIGCONT`), and the child's partial data, worktree and record are removed. A failure after the child
  has its own data leaves the child `failed` for inspection, like `up`.
- **FR-12: Down cascades.** `down` of an env first brings down its descendants, deepest first (spec: "Stop and
  destroy the env and its children"). A `shared` data entry is destroyed only with its last user.
- **FR-13: Child worktree on `down`.** `down` of a `clone`-mode child removes its worktree and branch only when
  the worktree has no uncommitted changes and the branch has no commits beyond its starting point; otherwise it
  keeps them and prints where they are. `down --remove-worktree` removes them anyway.

### Non-functional

- **NFR-1 (spec):** four forks of the reference world (2 GB Postgres, Redis, uploads directory), mid-run, take
  under 2 s in total on ZFS or btrfs. On APFS, `pause_ms` is measured and published.
- **NFR-2:** the parent is never left stopped: every path out of the pause, including a panic or a cancelled
  context, sends `SIGCONT`. A crash of spwn itself during the pause leaves the services stopped; `spwn doctor`
  (milestone 3) thaws them, and until then `spwn fork` and `up` refuse to run while a recorded group of the env
  is stopped, saying how to continue it.
- **NFR-3:** a fork never blocks on the parent's owner process; it acts on recorded process groups directly.

## Interface

```bash
spwn fork [--name <label>] [--worktree clone|shared] [--json]
```

```text
$ spwn fork --name migration-test
spwn: fork     k7mq -> p2xd (clone)  worktree ../orders-p2xd  branch spwn/p2xd
spwn: pause    pgdata, uploads  412 ms
spwn: start    postgres ready in 0.9s
spwn: start    api ready in 1.2s
p2xd 01JC52... running  (fork of k7mq, pause 412 ms)
  api  http://127.0.0.1:41240  http://api.p2xd.localhost:8642
  pg   tcp://127.0.0.1:41241
```

## Acceptance criteria

Verified on macOS (APFS) on 2026-11-08 by the named tests (`go test -race ./...`, run repeatedly, on the detected
backend and on `copy`) and a manual run of the built binary. The two unticked items need Postgres and Redis
installed (and Linux for the ZFS and btrfs numbers), so this PRD stays In progress.

- [x] A fork of a running fixture env produces a child with its own id, slug, port block and URLs, whose services
      answer on the child's ports while the parent's keep answering on the parent's. (`engine.TestForkWorld`,
      `cmd/spwn TestForkThroughCLI`)
- [x] Data written to the child after the fork never appears in the parent, and vice versa. (`engine.TestForkWorld`)
- [x] Two data entries owned by two services are paused together: a fixture writes a sequence number to both
      entries on every tick, and in the child the two numbers match. (`engine.TestForkWorld`: a test hook asserts
      both owners are stopped before any copy starts, and the fork point's numbers are a consistent cut; see
      decisions for "match")
- [x] `pause_ms` is reported in the human and JSON output and is under 1 s for a 200 MB fixture on APFS.
      (Manual run: 64 ms for a 190.7 MB entry plus 1,000 files; `cmd/spwn TestForkThroughCLI` for the JSON field)
- [x] Every failure injected between the stop and the continue (clone error, cancelled context, panic in a
      backend) leaves the parent's services running, and no child record, data or worktree.
      (`engine.TestForkFailureResumesParentAndLeavesNothing`)
- [x] `clone` mode: the child worktree contains the parent's untracked and ignored files, `git status` matches
      the parent's, it is on `spwn/<slug>` at the parent's HEAD, and create hooks are skipped.
      (`engine.TestForkWorld`, `worktree.TestClone`)
- [x] `shared` mode: the child uses the parent's worktree with state under `.spwn/forks/<slug>/`, and `status` in
      the worktree shows the parent and its shared children. (`engine.TestForkShared`)
- [x] `pre_fork` runs in the parent and `post_fork` in the child before its services, each with the right
      `SPWN_ENV_ID` and `SPWN_PARENT_ID`. (`engine.TestForkWorld`)
- [x] `spwn reset` in a child returns it to the fork point, not to the golden snapshot. (`engine.TestForkWorld`)
- [x] `down` of a parent brings down its children first; a clean `clone` child's worktree and branch are removed,
      and a dirty one is kept with a message. (`engine.TestForkWorld`, `engine.TestForkCleanChildWorktreeRemoved`,
      `cmd/spwn TestForkThroughCLI`)
- [x] `quiesce = "stop"` and `--worktree branch` are refused with the milestone or requirement that adds them.
      (`engine.TestForkRefusesUnsupportedModes`)
- [x] Postgres consistency (`-tags integration_pg`, needs Postgres 16+ with `initdb`): forking during a
      continuous write load gives a child that recovers, passes `amcheck`, and holds a prefix of the parent's rows.
      (`engine.TestPostgresForkConsistency` with Postgres 18 in the test runner container, pause 64 ms; and
      images-only with `engine.TestDockerForkConsistency` on this Mac, pauses 144 to 170 ms.)
- [x] The reference world fixture `testdata/bench-world` (Postgres, Redis and an uploads directory) forks four
      times on APFS, and the run records total time and each `pause_ms`. (`bench.sh`, images only since PRD 006
      replaced the host-process services; results below.)

## Out of scope

- (`max_forks` and `max_envs` were moved into P0 and are enforced since 2026-11-10; see Open questions / decisions.)
- `env_fork` over MCP (milestone 5); this PRD supplies the engine verb it calls.
- `branch` worktree mode and the full `pre_fork`/`post_fork` story for it (R19, P1).
- Forking container-owned data (done in PRD 006). (`pg-database` `template` forks were dropped on 2026-11-10.)
- Publishing the benchmark (R15, milestone 6).

## Edge cases and failure modes

- The parent has no data entries: the fork copies the worktree and allocates ports only; `pause_ms` is 0.
- A service that owns data is not running (degraded): it is not paused; its data is copied as it is on disk.
- The sibling directory for the child worktree already exists: a numeric suffix is added.
- The parent worktree is the main checkout (not a linked worktree): the child is still registered as a linked
  worktree of the same repository.
- A SIGSTOPped process holding a lock another process needs (e.g. Postgres and a client mid-transaction): the
  client blocks for `pause_ms` and continues.
- The parent's owner process exits during the fork: the fork continues; the parent is left as it was.

## Open questions / decisions

- **2026-11-12:** the schema moved to the Compose shape with [PRD 014](014-compose-shaped-schema.md); "infra services"
  (FR-9) now means the services a `provision` hook depends on, and `[data.<name>]` is `[volumes.<name>]`.

- **Decision (approved 2026-11-08):** `pause` (SIGSTOP of the whole process group, `sync`, clone, SIGCONT) is the default
  quiesce on per-file backends, as the design and the spec's decisions section already state.
- **Decision (approved 2026-11-08):** `stop` quiesce waits for the daemon (FR-4), because in this milestone another process
  supervises the parent and would restart a stopped service.
- **Decision (approved 2026-11-08):** the worktree is copied before the pause, not inside it. Services rarely write to the
  worktree, and copying `node_modules` inside the pause would multiply `pause_ms`.
- **Decision (approved 2026-11-08):** `CHECKPOINT` goes through `psql`, not a Postgres client library, to keep spwn free of
  database drivers. It is an optimization only.
- **Open:** FR-13 keeps a dirty child worktree on `down`. Is keeping it the right default, given workflow 6
  ("nothing leaks")? The alternative is to always remove it and print the branch name, since committed work
  survives on the branch.
- **Open:** Redis has no automatic checkpoint here (its data is copied crash-consistent, losing writes since its
  last save, as after `kill -9`). Should `[data.<name>]` gain an optional `checkpoint` command, for example
  `redis-cli -p {{ ports.redis }} SAVE`?
- **Decision (2026-11-08, implementation):** "the two numbers match" is checked as a consistent cut: the fixture
  writes entry a, then entry b, on every tick, so a crash-consistent copy holds b equal to a or one behind it.
  Equality alone would require both writes to be one atomic operation, which no filesystem offers across files.
- **Decision (2026-11-08):** records are updated read-modify-write under the registry lock. Before this, the
  parent's attached `spwn up` wrote its whole in-memory record on every service event and would have erased the
  child that a `spwn fork` process had just linked into `children`.
- **Decision (2026-11-08):** `spwn fork` stays attached as the child's owner, like `up` (FR-10); a `down` of the
  parent signals it. `--env <id|slug>` selects an env on `fork`, `status`, `logs`, `down`, `snapshot` and `reset`,
  which is how a `shared` child is addressed.
- **Decision (2026-11-08, after the "nothing on the host" principle, design §0):** the host `psql` checkpoint stays
  only for process-owned Postgres (which ships its own `psql`); container-owned entries are checkpointed inside the
  container (PRD 006 FR-12). The bench-world criterion above will be met images-only, with PRD 006, instead of with
  host Postgres and Redis installs.
- **Decision (2026-11-08, benchmark):** the bench world's load generator idles in forks (it checks
  `SPWN_PARENT_ID`). With every fork running its own pgbench, each later fork paused longer (217, 277, 625, 967 ms)
  because the machine carried one more load per fork; the NFR measures forking one world mid-run.

Benchmark, 2026-11-08, Apple M3 Pro, APFS, Docker Desktop 4.66 (engine 29.9.2), images only: Postgres 17 seeded with
pgbench scale 140 (3.1 GB on disk), Redis, 1,000 uploads (98 MB), pgbench load on the parent.

| Measure | Result |
| --- | --- |
| Golden build (seeding) | about 90 s, once per input change |
| `up` from the golden snapshot | 1.1 s to running |
| Parent pause per fork, 4 forks | 225, 229, 235, 236 ms |
| 4 forks, including each child's start | 23.0 s in total (about 2 s of it is each child's Postgres crash recovery) |

Rerun 2026-12-08 on the Compose-shaped schema (PRD 014), same world and machine, macOS 14.5, Docker Desktop engine
29.9.2, built from the branch at the time (`testdata/bench-world/bench.sh 4`):

| Measure | Result |
| --- | --- |
| Golden build plus the first `up` | about 95 s of the 125.7 s wall clock, once per input change |
| Parent pause per fork, 4 forks | 276, 272, 275, 270 ms |
| 4 forks, including each child's start | 27.1 s in total |
| Left behind after `down --remove-worktree` | nothing: `docker ps -a` empty, `spwn doctor` reports no problems |
- **Decision (2026-11-10, user, after the resource review):** `agent.max_forks` and `limits.max_envs` are
  enforced under the registry lock, so concurrent forks cannot both take the last slot. `max_forks` counts live
  descendants (not stopped, failed or being destroyed) of the parent *and of each ancestor*, so a fork of a fork
  cannot get around a limit set on the root; `0` disables forks. `max_envs` counts live envs of the project, forks
  included and golden build envs excluded. A refused verb exits 1 with error code `limit`, names the live envs and
  says how to free one. Tests: `TestMaxEnvs`, `TestMaxForks`, `TestMaxForksCountsDescendants`.
