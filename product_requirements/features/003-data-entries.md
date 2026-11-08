# 003: Data entries and copy-on-write backends

**Status:** In progress
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08
**Requirements:** R5 (directory entries; `pg-database` arrives with milestone 4)
**Related:** [spec](../spec/spwn-toml-v1.md) "Data, snapshots and forking"; [design §2, §4, §6](../../design/001-architecture.md);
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

```toml
[services.postgres]
stage = "infra"
run = "postgres -D {{ data.pgdata.path }} -p {{ ports.pg }} -k /tmp"
data = "pgdata"
ready = { tcp = "pg" }

[data.pgdata]
kind = "dir"
service = "postgres"
source = "snapshot:seeded"
url = "postgres://postgres@127.0.0.1:{{ ports.pg }}/app?sslmode=disable"
```

```text
$ spwn status
k7mq 01JC4Z... running
  data     pgdata   apfs   412 MB   ~/.local/state/spwn/data/envs/01JC4Z.../pgdata
```

## Acceptance criteria

- [ ] `up` with a `dir` entry creates it under the env's data root, symlinks `.spwn/data/<name>` to it, and
      renders `{{ data.<name>.path }}` to the real path in a service's command.
- [ ] Re-`up` leaves existing data untouched; `down` removes the data root and the symlink.
- [ ] Backend detection picks `apfs` on an APFS temp dir and `copy` on a filesystem without clones, with a
      table-driven test using a fake prober for the other cases.
- [ ] The `apfs` backend clones a directory tree of 1,000 files and the copy has identical contents and modes;
      a write to the copy does not change the original. Runs untagged on macOS.
- [ ] The `copy` backend passes the same contract test everywhere.
- [ ] The `zfs` backend passes the same contract test under `-tags integration_zfs` on a file-backed pool, and
      `btrfs` under `-tags integration_btrfs` on a loop device. (Requires a Linux machine; not verifiable on the
      current Mac.)
- [ ] The `reflink` backend passes the contract test under `-tags integration_btrfs` (and XFS when available).
- [ ] An explicit `path` on another filesystem warns at `up`; a clone across filesystems on a CoW backend is
      refused with both paths named.
- [ ] A ZFS permission failure prints the `zfs allow` command (tested with a fake `zfs` on `PATH`).
- [ ] `status --json` reports each entry's path, backend and size.
- [ ] The failure-injection teardown table from 002 is extended with data materialization, and `down` leaves no
      data root behind in every case.

## Out of scope

- `kind = "pg-database"` and the `template` strategy (milestone 4, with containers), `kind = "sqlite"` (R18, P1).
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

- **Decision (proposed):** data lives under `data_root`, not under the worktree as the spec's default `path`
  (`{{ state.dir }}/data/<name>`) suggests, because snapshots need every entry of an env on one filesystem and,
  on ZFS, in one dataset. `.spwn/data/<name>` symlinks keep the documented location. This amends the spec's
  default; the spec copy gets the change when this PRD is approved.
- **Decision (proposed):** provision-hook `inputs` hashes move from the worktree's `.spwn/hooks/` into the env's
  data root (`<root>/.hooks/`). A provision hook such as a migration describes the state of the data, not of the
  code, so its "already done" marker must travel with the data: cloned with a fork, captured in a snapshot,
  restored by a reset. `create` hook hashes stay in the worktree.
