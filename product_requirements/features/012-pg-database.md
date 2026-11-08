# 012: Postgres database entries (`kind = "pg-database"`)

**Status:** Draft
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08
**Requirements:** R5 (data entries for directories and Postgres; Postgres forks use Postgres 18
`file_copy_method = clone`)
**Related:** [spec](../spec/spwn-toml-v1.md) "`[data.<name>]`", "Fork strategies" (`template`), open question
"Postgres `template` speed", decision "Postgres paths"; [design §4 `template`, §10 decision 8, §11 milestone
5](../../design/001-architecture.md); builds on [003](003-data-entries.md), [004](004-golden-snapshots-and-reset.md),
[005](005-world-fork.md), [009](009-doctor.md)

## Summary

A `pg-database` entry is one database on a Postgres server that several envs share. Each env gets its own database
on that server; a fork is `CREATE DATABASE child TEMPLATE parent`, which Postgres 18 with
`file_copy_method = clone` turns into a file clone. This is the secondary Postgres path next to a per-env data
directory (`kind = "dir"`), for teams that already run one shared dev Postgres, and the benchmark's comparison line.

## Problem / motivation

`kind = "dir"` gives each env its own Postgres server: the strongest isolation, but one server process per env.
Teams with a shared dev Postgres (on the host, in a team Compose stack, or on a dev server) want per-env databases
on it instead, which is what PGX, worktree-pg and Neon-style branching offer. Today spwn refuses
`kind = "pg-database"` and `fork = "template"`.

## User stories

- As a **power user** with one local Postgres 18 for all my projects, I want each worktree to get its own database
  on it, forked in seconds, so that I do not run a Postgres per env.
- As a **tech lead**, I want golden snapshots, `reset` and `fork` to work the same for a `pg-database` entry as for
  a `dir` entry, so that the agent's tools do not change with the storage choice.
- As a **platform engineer**, I want `spwn doctor` to find databases that spwn created and no env accounts for.

## Requirements

### Functional

- **FR-1: The server.** `service` names an `external` service whose `url` is an administrative connection to the
  shared server (a role with `CREATEDB`; its password through `[secrets]`, never in `spwn.toml`). spwn talks to it
  over the Postgres protocol from the spwn process; nothing is installed on the host and no `psql` is needed.
  `spwn check` refuses a `pg-database` entry whose `service` is not an `external` service.
- **FR-2: Naming.** The env's database is `database` (default `"<name>_{{ env.slug }}"`). Every database spwn
  creates carries `COMMENT ON DATABASE … IS 'spwn env=<id> entry=<name>'` (or `snapshot=<id>` for golden and saved
  ones), which is how doctor reconciles them. spwn never touches a database without that comment.
- **FR-3: Up.** `source = "empty"` creates the database; `source = "snapshot:<name>"` creates it with
  `TEMPLATE <golden>`. `up` is idempotent: an existing database with the env's comment is reused.
  `{{ data.<name>.database }}` is the database name, and `{{ data.<name>.url }}` defaults to the server URL with
  the database name replaced (the admin credentials replaced by the entry's own `url` when one is given), from the
  consumer's point of view.
- **FR-4: Golden snapshots.** A snapshot that captures a `pg-database` entry is a template database on the server,
  `spwn_<project>_<snapshot>_<hash>`, created from the build env's database after its steps, marked
  `IS_TEMPLATE true` and `ALLOW_CONNECTIONS false`. `keep` retention drops old ones. The hash rules are PRD 004's.
- **FR-5: Fork.** `fork = "auto"` on a `pg-database` entry means `template`: spwn sets the parent database to
  `ALLOW_CONNECTIONS false`, terminates its connections, runs `CREATE DATABASE <child> TEMPLATE <parent> STRATEGY
  FILE_COPY`, and always restores `ALLOW_CONNECTIONS true`, whatever happens. A fork point template is created the
  same way for the child's `reset` (PRD 005 FR-8). The parent's app reconnects; the time connections were refused
  is reported in the fork result as `pause_ms`, like a dir entry's pause. `fork = "empty"` and `"shared"` behave as
  the spec says.
- **FR-6: One world fork.** In a fork that has both `dir` and `pg-database` entries, the dir entries' pause and the
  database templates happen in one window: owners frozen, connections to the parent databases refused and
  terminated, clones and templates made, then everything resumed.
- **FR-7: Reset and save.** `reset` drops the env's database (`WITH (FORCE)`) and recreates it from its base
  template. `spwn snapshot <name>` creates a saved template database like FR-4.
- **FR-8: Down.** `down` drops the env's database and its fork point template (`WITH (FORCE)`); saved and golden
  templates stay, as with dir snapshots.
- **FR-9: Clone check.** On first use of a server, spwn reads `server_version_num` and `file_copy_method`. A server
  older than 15 (no `STRATEGY FILE_COPY`) is refused. A server where `file_copy_method` is not `clone` works, with a
  one-line warning in `up`, `status` and `doctor` that forks copy instead of clone.
- **FR-10: Doctor.** Doctor (PRD 009) adds: a database with a spwn comment whose env has no record (destructive fix:
  drop it); a parent database left `ALLOW_CONNECTIONS false` by a crash (fix: allow connections again); a server
  that cannot be reached (info, checks skipped).

### Non-functional

- **NFR-1:** No database is created, dropped or altered unless it carries spwn's comment, except the `CREATE` that
  gives it one. A test runs every verb against a server with a decoy database and checks it is untouched.
- **NFR-2:** The admin password is never written to disk, logged, or returned over MCP; `status` shows the URL with
  the password redacted.
- **NFR-3:** The Postgres protocol client supports cleartext, MD5 and SCRAM-SHA-256 authentication and
  `sslmode=disable|require|verify-full`, and nothing beyond simple queries.
- **NFR-4:** The spec's open question "Postgres `template` speed" is answered with numbers: fork time of a 1 GB
  database with `file_copy_method = clone` on btrfs and XFS (Linux runner) and through Docker Desktop on macOS,
  against `copy`, recorded in this PRD and the spec.

## Interface

```toml
[services.pgserver]
url = "postgres://spwn_admin:{{ secrets.PG_ADMIN_PASSWORD }}@127.0.0.1:5432/postgres?sslmode=disable"

[data.appdb]
kind = "pg-database"
service = "pgserver"
source = "snapshot:seeded"
url = "postgres://app:dev@127.0.0.1:5432/{{ data.appdb.database }}?sslmode=disable"

[secrets]
refs = { PG_ADMIN_PASSWORD = "PG_ADMIN_PASSWORD" }
```

```text
$ spwn fork --json | jq .pause_ms
41
```

## Acceptance criteria

- [ ] `spwn check` refuses a `pg-database` entry whose `service` is not external, with file:line.
- [ ] Against a Postgres 18 server with `file_copy_method = clone` (integration_pg, Linux runner, btrfs): up from a
      golden snapshot, fork while a writer runs, reset, save and down each do what FR-3 to FR-8 say; the child's
      rows are a prefix of the parent's; the parent ends with `ALLOW_CONNECTIONS true`.
- [ ] A world fork with a `dir` entry and a `pg-database` entry pauses the parent once (FR-6).
- [ ] A decoy database without spwn's comment survives every verb and `doctor --fix --yes` (NFR-1).
- [ ] Kill -9 of the daemon during a template fork, then `doctor --fix --yes`, leaves the parent accepting
      connections and no database without a record (PRD 009 table).
- [ ] SCRAM-SHA-256, MD5 and TLS (`require`) connections work against the runner's Postgres; the admin password
      appears nowhere under `.spwn/`, the state directory or `daemon.log`.
- [ ] A server older than 15 is refused; one without `file_copy_method = clone` works with the warning.
- [ ] NFR-4's numbers are recorded.

## Out of scope

- A per-env Postgres server; that is `kind = "dir"` (PRD 003, 006).
- Creating the server, its roles or its configuration; the user runs the server and sets `file_copy_method`.
- Logical replication, Neon, PGX or worktree-pg as drivers (later, if the benchmark says so).
- `sqlite` entries (R18).

## Edge cases and failure modes

- The app holds long transactions: terminating connections aborts them; the fork result says how many
  connections were terminated.
- Two envs fork the same parent at once: forks of one parent are serialized by the daemon's per-env job queue (PRD
  007), so `ALLOW_CONNECTIONS` is never restored by one fork while the other still needs it off.
- The server is unreachable at `up`: the env fails at the data step with the server's address and error; nothing
  else starts.
- The database name exceeds Postgres's 63-byte limit: `check` refuses the template when it can tell, otherwise `up`
  fails before creating anything.
- A shared-worktree child and its parent use the same server: each has its own database name, so nothing changes.

## Open questions / decisions

- **Decision (proposed):** the shared server is an `external` service (FR-1). A `pg-database` entry on a server that
  is one of the env's own services cannot fork: a child env has its own server, and `TEMPLATE` works only inside
  one server. That case is `kind = "dir"`.
- **Open (needs your call):** the Postgres client. Proposed: a small stdlib-only client in `internal/data/pg`
  (startup, the three auth methods, TLS, simple query), since spwn sends a dozen admin statements and reads a few
  text values. The alternative is `github.com/jackc/pgx/v5`: battle-tested but a large dependency, which CLAUDE.md
  asks to justify. Running `psql` from a `postgres` image was considered and dropped: it needs the container to
  reach a host-local server, which Docker Desktop does not do reliably.
- **Open:** should `fork = "auto"` on a `pg-database` entry refuse when `file_copy_method` is not `clone` (forks
  would be slow), rather than warn as proposed?
