# 005: Data entries: directories and Postgres

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R5
**Related:** [006](006-atomic-world-fork.md), [007](007-golden-snapshots-and-reset.md), [018](018-data-driver-interface.md)

## Summary

Declare the stateful parts of a world as data entries. v1 supports two kinds: a directory, and a Postgres database
provisioned per env from an image, whose forks use Postgres 18's `file_copy_method = clone`.

## Problem / motivation

Forking a world means forking its state. Directories (uploads, caches) and Postgres cover the reference repo and most
web stacks. Reusing Postgres 18's clone avoids writing a database-branching engine, which the strategy rules out.

## User stories

- As a **developer**, I want **the uploads directory and the database declared as data** so that **a fork or reset covers them together**.
- As an **agent**, I want **a forked Postgres in well under a second** so that **I try a destructive migration on a copy instead of the original**.

## Requirements

### Functional

- **FR-1:** `[data.<name>]` entries of kind `directory` and `postgres`.
- **FR-2:** Each entry lives under the env's single data root, so one snapshot captures all entries (recommendation 2 in `requirements.md`).
- **FR-3:** Postgres entries are provisioned per env from a declared image (nothing installed on the host); spwn sets `file_copy_method = clone` and uses it when forking.
- **FR-4:** Directory entries expose their path to services and hooks as an env var.
- **FR-5:** Teardown removes an entry's data with the env.

### Non-functional

- **NFR-1:** Clone-based Postgres fork time is measured and reported in the benchmark (R15).
- **NFR-2:** On filesystems without reflink/clone support (ext4), fall back to copy and warn.

## Interface

```toml
[data.uploads]
kind = "directory"

[data.db]
kind = "postgres"
image = "postgres:18"
```

Env vars (to confirm): `SPWN_DATA_UPLOADS=/path`, `SPWN_PG_DB_URL=postgres://...`.

## Acceptance criteria

- [ ] A `directory` entry is created under the env's data root on `spwn up`, and its path is exported to services and hooks.
- [ ] A `postgres` entry starts a Postgres 18 server from the declared image per env, with its data directory under the env's data root, and its connection URL is exported.
- [ ] Forking a `postgres` entry uses `file_copy_method = clone` (verified from server settings in the fork) and the forked database contains the parent's data at fork time.
- [ ] Writes to a forked directory or database are not visible in the parent, and vice versa.
- [ ] On ext4 without reflink, the fork completes by copying and prints a warning that names the filesystem.
- [ ] `spwn down` removes every data entry's files for the env and leaves other envs' data intact.
- [ ] Nothing is installed on the host for a Postgres entry; only the image is pulled.

## Out of scope

- Redis, SQLite, Layerbase and PGX drivers (R18).
- Remote branches such as Neon or Xata (R26).
- Schema migration or seeding logic (that is the `provision` hook, R8).

## Edge cases and failure modes

- Image unavailable offline: fail with the image name; no partial data dir left behind.
- Postgres fails to start (bad locale, permissions on the data dir): surface the server log tail.
- Data root on a different filesystem than the worktree: snapshot still covers the data root; document that the worktree may be copied.

## Open questions / decisions

- Postgres per env (one server per env, data dir inside the snapshot) vs. one server per worktree with per-env databases cloned by `CREATE DATABASE ... STRATEGY = FILE_COPY`. The former fits "one data root per env"; the latter is what `file_copy_method = clone` directly accelerates. Decide before [006](006-atomic-world-fork.md).
- Is PG18 the minimum, or do we support older majors with a copy fallback?
