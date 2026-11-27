# 003: Data entries and copy-on-write backends

**Status:** In progress
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08 (implemented on macOS; Linux backends unverified)
**Requirements:** R5 (directory entries; the `pg-database` kind was dropped on 2026-11-10)
**Related:** [spec](../spec/spwn-yaml-v1.md) "Data, snapshots and forking"; [design §2, §4, §6](../../design/001-architecture.md);
builds on [002](002-foreground-env-lifecycle.md); needed by [004](004-golden-snapshots-and-reset.md) and
[005](005-world-fork.md)

## Summary

Give every env its own copy of each `[data.<name>]` directory, kept under one per-env root on one filesystem, and
the filesystem machinery to snapshot and clone those roots cheaply: ZFS, btrfs, APFS `clonefile`, Linux reflink,
and a plain copy as the slow fallback. This is the layer that golden snapshots (004) and the world fork (005)
stand on.

## Problem / motivation

Overview workflows 2 and 3: four agents each need their own database, and a fork must be "ready in seconds with
the same data". Today `up` refuses any spec with `[data]` entries (002 FR-22). Before anything can be forked,
spwn has to own where each env's state lives and know how cheaply the filesystem underneath can copy it.

## User stories

- As a **developer**, I want each env's Postgres data directory to be separate, so that one agent's migration
  never touches another's rows.
- As a **platform engineer** on ZFS or btrfs, I want spwn to use native snapshots, so that forks cost constant time.
- As a **macOS user**, I want spwn to use APFS clones, so that copies take seconds, not minutes.
- As anyone on a filesystem without copy-on-write, I want spwn to still work and to tell me it is copying.

## Requirements

### Functional

- **FR-1: Per-env data root.** Each env gets one data root at `<data_root>/envs/<id>/` (`data_root` from user
  config, default `$XDG_STATE_HOME/spwn/data`). Every `kind = "dir"` entry without an explicit `path` lives at
  `<root>/<name>/`. On ZFS the root is a dataset and on a btrfs filesystem a subvolume, so the whole root can be
  snapshotted at once; elsewhere it is a directory.
- **FR-2: Template values.** `{{ data.<name>.path }}` is the entry's real path, and `{{ data.<name>.url }}` is its
  rendered `url`. `.spwn/data/<name>` in the worktree is a symlink to the real path, so the spec's documented
  default location keeps working for humans.
- **FR-3: Materialize on `up`.** Between `create` hooks and infra services (spec step 3), each entry is
  materialized once: `source = "empty"` creates an empty directory, and `source = "snapshot:<name>"` clones the
  golden snapshot (004). An entry that already exists is left alone, so re-`up` keeps the data.
- **FR-4: Explicit `path`.** An entry with an explicit `path` is materialized there. If that path is on a
  different filesystem from `data_root`, `up` warns that the entry can only be copied, never cloned, and the
  entry is excluded from atomic snapshots.
- **FR-5: Backend detection.** For each pair of source and destination paths, spwn picks the cheapest working
  mechanism and records it: `zfs` (both in the env's dataset tree), `btrfs` (subvolumes), `apfs` (`clonefile(2)`
  on the directory), `reflink` (`FICLONE` per file, for XFS and btrfs without subvolumes), else `copy`.
  Detection probes with a real clone of a temporary file and never assumes from the filesystem name alone.
- **FR-6: Backend operations.** Every backend implements create root, snapshot root, clone into a new root, and
  destroy, per `data/fs.Backend` in the design. `Atomic()` is true only for `zfs` and `btrfs`.
- **FR-7: Never across volumes silently.** A clone whose source and destination are on different filesystems is
  refused with an error that names both, unless the backend is already `copy`, in which case it copies with a
  warning (spec "Copy-on-write only works within one filesystem").
- **FR-8: Privileges.** spwn never runs `sudo`. When ZFS or btrfs operations fail for lack of permission, the error
  prints the one-time command the user can run (`zfs allow -u <user> create,snapshot,clone,destroy,mount <pool>`,
  or creating the btrfs subvolume and handing it over).
- **FR-9: Destroy on `down`.** `down` destroys the env's data root, after services have stopped. Data shared with
  a child (005 `shared`) is not destroyed while a child uses it.
- **FR-10: Owning services.** `services.<name>.data` and `data.<name>.service` must agree (checked by 001). For
  process services, the entry's path reaches the service through templates and the environment; mounting into
  containers is milestone 4.
- **FR-11: Status.** `status` and `status --json` list each data entry with its path, backend, and size on disk.

### Non-functional

- **NFR-1:** Cloning a 2 GB directory of about 1,000 files completes in under 1 s on APFS and under 100 ms on ZFS
  and btrfs, measured by a Go benchmark (`go test -bench`) on each filesystem.
- **NFR-2:** No new dependencies: `golang.org/x/sys/unix` for `clonefile` and `FICLONE`; ZFS and btrfs through
  their CLIs (`zfs`, `btrfs`) with context and captured stderr.
- **NFR-3:** Every backend operation is idempotent: creating an existing root or destroying a missing one succeeds.

## Interface

```yaml
services:
  postgres:
    run: postgres -D {{ volumes.pgdata.path }} -p {{ ports.pg }} -k /tmp
    ports: [pg/tcp]
    volumes: [pgdata]
    healthcheck: { tcp: pg }

volumes:
  pgdata:
    source: snapshot:seeded
    url: "postgres://postgres@127.0.0.1:{{ ports.pg }}/app?sslmode=disable"
```

```text
$ spwn status
k7mq 01JC4Z... running
  data     pgdata   apfs   412 MB   ~/.local/state/spwn/data/envs/01JC4Z.../pgdata
```

## Acceptance criteria

Verified on macOS (APFS) on 2026-11-08 by the named tests (`go test -race ./...`, run repeatedly) and a manual run of
the built binary. Unticked items need a Linux machine and stay open, so this PRD stays In progress.

- [x] `up` with a `dir` entry creates it under the env's data root, symlinks `.spwn/data/<name>` to it, and
      renders `{{ data.<name>.path }}` to the real path in a service's command. (`engine.TestDataEntryLifecycle`,
      on the detected backend and on `copy`)
- [x] Re-`up` leaves existing data untouched; `down` removes the data root and the symlink.
      (`engine.TestDataEntryLifecycle`)
- [x] Backend detection picks `apfs` on an APFS temp dir and `copy` on a filesystem without clones, with a
      table-driven test using a fake prober for the other cases. (`fs.TestDetectOnThisMachine`, `fs.TestDetectBranches`)
- [x] The `apfs` backend clones a directory tree of 1,000 files and the copy has identical contents and modes;
      a write to the copy does not change the original. Runs untagged on macOS. (`fs.TestAPFSContract`)
- [x] The `copy` backend passes the same contract test everywhere. (`fs.TestCopyContract`)
- [ ] The `zfs` backend passes the same contract test under `-tags integration_zfs` on a file-backed pool, and
      `btrfs` under `-tags integration_btrfs` on a loop device. (The btrfs half passes: `fs.TestBtrfsContract` in
      the test runner container on a loopback btrfs filesystem, 2026-11-08. ZFS still needs a Linux machine with
      the ZFS module; Docker Desktop's kernel has none.)
- [x] The `reflink` backend passes the contract test under `-tags integration_btrfs` (and XFS when available).
      (`fs.TestReflinkContract` on btrfs in the test runner container, `testdata/ci/run.sh`; XFS not available
      there.)
- [x] An explicit `path` on another filesystem warns at `up`; a clone across filesystems on a CoW backend is
      refused with both paths named. (`engine.TestExplicitPathOnAnotherFilesystemWarns` in the test runner, with
      the data root on its overlay filesystem and the path on its btrfs mount; `fs.TestCrossFilesystemRefused`)
- [x] A ZFS permission failure prints the `zfs allow` command (tested with a fake `zfs` on `PATH`).
      (`fs.TestZFSPermissionHint`)
- [x] `status --json` reports each entry's path, backend and size. (`engine.TestDataEntryLifecycle`; manual run)
- [x] The failure-injection teardown table from 002 is extended with data materialization, and `down` leaves no
      data root behind in every case. (`engine.TestFailureAtEachStepThenDown`, now with a "data" step)

NFR-1 measured by `BenchmarkCloneTree` (200 MB, 1,000 files, Apple M3 Pro): APFS 5.7 ms, copy 144 ms. ZFS and btrfs
need Linux.

## Out of scope

- `kind = "sqlite"` (R18, P1). (`kind = "pg-database"` and the `template` strategy were dropped on 2026-11-10.)
- Mounting data into containers (`mount`, milestone 4).
- Golden snapshots and reset (004), forks and quiesce (005).
- `doctor` reconciliation of orphaned data roots (milestone 3).

## Edge cases and failure modes

- `data_root` does not exist: created on first use; if it cannot be created, `up` fails before allocating ports.
- ZFS available but `data_root` is not inside a dataset: falls back to `apfs`/`reflink`/`copy` for that path and
  says why in `status`.
- A data directory the owning service made read-only (Postgres `0700`): clone and destroy preserve and handle
  modes; destroy makes directories writable before removing them.
- Disk full during `copy`: the partial destination is removed and the error says how much space was needed.
- Symlinks inside a data directory are cloned as symlinks, never followed.

## Open questions / decisions

- **2026-11-12:** the schema moved to the Compose shape with [PRD 014](014-compose-shaped-schema.md); `[data.<name>]` is
  now `[volumes.<name>]`, mounted by its owning service's `volumes` entry, and templates read `{{ volumes.<name>.* }}`.
  The example above was rewritten; the requirements keep the earlier names.

- **Decision (approved 2026-11-08):** data lives under `data_root`, not under the worktree as the spec's default `path`
  (`{{ state.dir }}/data/<name>`) suggests, because snapshots need every entry of an env on one filesystem and,
  on ZFS, in one dataset. `.spwn/data/<name>` symlinks keep the documented location. This amends the spec's
  default; the spec copy gets the change when this PRD is approved.
- **Decision (approved 2026-11-08):** provision-hook `inputs` hashes move from the worktree's `.spwn/hooks/` into the env's
  data root (`<root>/.hooks/`). A provision hook such as a migration describes the state of the data, not of the
  code, so its "already done" marker must travel with the data: cloned with a fork, captured in a snapshot,
  restored by a reset. `create` hook hashes stay in the worktree.
- **Decision (2026-11-08, implementation):** a hook's skip-hash covers its command as written in `spwn.yaml`, not
  the rendered command. The rendered command names env-specific paths (`{{ data.db.path }}`), so a hash recorded
  in one env would never match in a clone of its data and migrations would always re-run.
- **Decision (2026-11-08, revised after the first bench run):** a golden build creates every data entry and
  captures some, so its provision hashes hold for "captured entries as in the snapshot, every other entry empty".
  A new env (or a reset) whose snapshot-sourced entries all come from one snapshot S, and whose empty entries are
  ones S does not capture, gets S's hashes; in that case S's root is cloned whole and the empty entries are
  created beside it. The first rule (hashes only when every entry shares one source) re-ran 25 s of seeding on
  every `up` of the bench world, whose Redis cache starts empty; `engine.TestGoldenHashesHoldWithAnEmptyCache`
  guards it.
- **Decision (2026-11-08):** an entry with an explicit `path` is destroyed on `down` only when that path is under
  spwn's own directories (the data root or the env's state directory); anything else is kept and reported.
- **Decision (2026-11-10, resource review):** when the data root (or a worktree's parent directory) has no
  copy-on-write, `up` from a snapshot, `fork`, `snapshot` and the worktree clone print a warning naming the
  directory and the size about to be copied in full, measured before any service is frozen so the pause does not
  grow. On ext4 every env and fork is a full copy. Test: `TestFullCopyWarnings`.
