# 012: Postgres database entries (`kind = "pg-database"`)

> Written when the file was TOML; since PRD 017 (2026-11-27) the file is `spwn.yaml` and the same keys are YAML. The mapping below is unchanged.

**Status:** Deferred (dropped by the user on 2026-11-10; kept for the record)

> **Dropped.** spwn must not assume anything about the user's infrastructure, Postgres included. The config lists
> images or a Compose file and spwn provisions those services for each worktree; their data is forked as `dir`
> entries. Nothing below will be built. See design §10 decision 18.
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-10
**Requirements:** R5 (data entries for directories and Postgres; Postgres forks use Postgres 18
`file_copy_method = clone`)
**Related:** [spec](../spec/spwn-yaml-v1.md) "`[data.<name>]`", "Fork strategies" (`template`), open question
"Postgres `template` speed", decision "Postgres paths"; [design §0, §4 `template`, §10 decision 8, §11 milestone
5](../../design/001-architecture.md); builds on [003](003-data-entries.md), [004](004-golden-snapshots-and-reset.md),
[005](005-world-fork.md), [006](006-container-driver.md), [009](009-doctor.md)

## Summary

A `pg-database` entry is one database on a Postgres server that spwn runs once per project and shares between that
project's envs. Each env gets its own database on it; a fork is `CREATE DATABASE child TEMPLATE parent`, which
Postgres 18 with `file_copy_method = clone` turns into a file clone. Compared with `kind = "dir"` (a Postgres server
per env), ten envs cost one Postgres process instead of ten. The user declares the server in `spwn.toml` like any
other image service; spwn starts, configures and stops it. Nothing about the user's own infrastructure is assumed.

## Problem / motivation

`kind = "dir"` gives each env its own Postgres server: full isolation, but one server's memory and processes per
env, which adds up when an agent runs many sessions and forks. Per-env databases on one server are cheaper and are
what PGX, worktree-pg and Neon-style branching offer. Today spwn refuses `kind = "pg-database"` and
`fork = "template"`.

## User stories

- As a **power user** running many agent sessions on one project, I want each env to get its own database on one
  Postgres that spwn runs, so that ten sessions do not mean ten Postgres servers.
- As a **tech lead**, I want golden snapshots, `reset` and `fork` to work the same for a `pg-database` entry as for
  a `dir` entry, so that the agent's tools do not change with the storage choice.
- As anyone adopting spwn, I want this to work from `spwn.toml` alone, with no server, role or setting to prepare.

## Requirements

### Functional

- **FR-1: The server is a project service.** `service` names an `image` service in the same `spwn.toml` (a
  Postgres image, 15 or later; 18 recommended). Because `pg-database` entries live on it, spwn runs that service
  **once per project on the machine**, not once per env:
  - it starts with the first env that needs it and stops when no env of the project uses it (any `down`, or doctor);
  - its data directory is `<data_root>/projects/<project-key>/<service>`, where `<project-key>` is the project
    name plus a short hash of the repository's git common directory, so two repos named alike never share a server;
  - it gets one host port of its own, outside every env's block, and joins each env's container network under its
    service name while that env runs, so `{{ ports.<name> }}` and `{{ services.<name>.host }}` work from the
    consumer's point of view (PRD 006) in every env;
  - it carries `spwn.project` and `spwn.shared` labels, and its record is a project record in the registry, so
    doctor can account for it.
  `spwn check` refuses a `pg-database` entry whose `service` is not an `image` service, and a server service that
  also owns a `kind = "dir"` entry (its data is not per env).
- **FR-2: spwn configures the server.** spwn starts it with `file_copy_method = clone` on Postgres 18 (and nothing
  on 15 to 17), and talks to it only through the image's own `psql` inside the container (`docker exec`, local
  socket, the image's default trust for local connections). No credentials are created or stored by spwn; the app
  connects with whatever the service's `env` sets (`POSTGRES_PASSWORD` and friends), as it would without spwn.
- **FR-3: Naming and ownership.** The env's database is `database` (default `"<name>_{{ env.slug }}"`). Every
  database spwn creates carries `COMMENT ON DATABASE … IS 'spwn env=<id> entry=<name>'` (or `snapshot=<id>` for
  golden and saved ones). spwn never alters or drops a database without that comment.
- **FR-4: Up.** `source = "empty"` creates the database; `source = "snapshot:<name>"` creates it with
  `TEMPLATE <golden>`. `up` is idempotent: an existing database with the env's comment is reused.
  `{{ data.<name>.database }}` is the database name; `{{ data.<name>.url }}` is the entry's `url` template.
- **FR-5: Golden snapshots.** A snapshot that captures a `pg-database` entry is a template database on the
  project's server, `spwn_<snapshot>_<hash>`, created from the build env's database after its steps and marked
  `IS_TEMPLATE true`, `ALLOW_CONNECTIONS false`. `keep` retention drops old ones. Hash rules are PRD 004's.
- **FR-6: Fork.** `fork = "auto"` on a `pg-database` entry means `template`: spwn sets the parent database to
  `ALLOW_CONNECTIONS false`, terminates its connections, runs `CREATE DATABASE <child> TEMPLATE <parent> STRATEGY
  FILE_COPY`, creates the child's fork point template the same way (PRD 005 FR-8), and always restores
  `ALLOW_CONNECTIONS true`, whatever happens. The time connections were refused is the fork's `pause_ms`.
  `fork = "empty"` and `"shared"` behave as the spec says.
- **FR-7: One world fork.** In a fork with both `dir` and `pg-database` entries, the dir entries' pause and the
  database templates happen in one window, so the parent is interrupted once.
- **FR-8: Reset, save, down.** `reset` drops the env's database (`WITH (FORCE)`) and recreates it from its base.
  `spwn snapshot <name>` saves a template database like FR-5. `down` drops the env's database and fork point;
  golden and saved templates stay with the project, like dir snapshots.
- **FR-9: Doctor.** Doctor (PRD 009) adds: a database with spwn's comment whose env has no record (destructive fix:
  drop it); a parent left `ALLOW_CONNECTIONS false` by a crash (fix: allow connections); a project server running
  with no env of its project (fix: stop it); a project server container with no project record (fix: remove it).

### Non-functional

- **NFR-1:** No database is altered or dropped unless it carries spwn's comment. A test runs every verb and
  `doctor --fix --yes` against a server holding a decoy database and checks it is untouched.
- **NFR-2:** No new host dependency and no Postgres client library: every statement runs through `psql` in the
  server's own container (design §0).
- **NFR-3:** The spec's open question "Postgres `template` speed" is answered with numbers: fork time of a 1 GB
  database with `file_copy_method = clone` on btrfs and XFS (Linux runner) and through Docker Desktop on macOS,
  against `kind = "dir"` and against `copy`, recorded here and in the spec.

## Interface

```toml
[ports.pg]
protocol = "tcp"

[services.pg]
image = "postgres:18"
ports = { 5432 = "pg" }
env = { POSTGRES_PASSWORD = "dev" }
ready = { cmd = "pg_isready -h 127.0.0.1" }

[data.appdb]
kind = "pg-database"
service = "pg"                  # spwn runs this server once for the project
source = "snapshot:seeded"
url = "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/{{ data.appdb.database }}?sslmode=disable"
```

```text
$ spwn up
spwn: shared   pg for project orders (port 41007), started
spwn: data     appdb  database appdb_k3f9 from seeded@3f9a1c
$ spwn fork --json | jq .pause_ms
41
```

## Acceptance criteria

- [ ] `spwn check` refuses a `pg-database` entry whose `service` is not an image service, and a server service that
      owns a `dir` entry, with file:line.
- [ ] Two envs of one project share one server container; a third project gets its own; the server stops when the
      project's last env goes down (integration_docker).
- [ ] With Postgres 18 (integration_docker, and the Linux runner on btrfs): up from a golden snapshot, fork while a
      writer runs, reset, save and down each do what FR-4 to FR-8 say; the child's rows are a prefix of the
      parent's; the parent ends with `ALLOW_CONNECTIONS true`; `SHOW file_copy_method` is `clone`.
- [ ] A world fork with a `dir` entry and a `pg-database` entry interrupts the parent once (FR-7).
- [ ] A decoy database without spwn's comment survives every verb and `doctor --fix --yes` (NFR-1).
- [ ] Kill -9 of the daemon during a template fork, then `doctor --fix --yes`, leaves the parent accepting
      connections and no database or server that no record accounts for (PRD 009 table).
- [ ] Postgres 15 works (copying, with `file_copy_method` unset); 14 is refused at `up` with the version named.
- [ ] NFR-3's numbers are recorded.

## Out of scope

- Connecting to a Postgres server spwn does not run (an `external` service). The user's own infrastructure is not
  something spwn depends on or configures.
- A Compose service as the server (PRD 010 runs Compose services per env); possible later.
- Project-shared services for anything but a `pg-database` server; the mechanism is internal for now.
- Logical replication, Neon, PGX or worktree-pg as drivers; `sqlite` entries (R18).

## Edge cases and failure modes

- The app holds long transactions: terminating connections aborts them; the fork result says how many connections
  were terminated.
- Two envs fork the same parent at once: the daemon serializes jobs per env (PRD 007), so `ALLOW_CONNECTIONS` is
  never restored by one fork while the other still needs it off.
- Two envs of the project start at once: the first starts the server under the registry lock; the second waits for
  it to be ready.
- The server's image or settings change in `spwn.toml` while envs use it: the running server is kept, and `up`
  warns until the project's envs are all down and it can be recreated.
- The server dies: it is supervised like any service (restart up to 3 times); every env that uses it shows
  `degraded` until it is back.
- The database name exceeds Postgres's 63-byte limit: `check` refuses the template when it can tell, otherwise `up`
  fails before creating anything.

## Open questions / decisions

- **Decision (2026-11-10, user):** spwn must not need to know about the user's infrastructure. The server is a
  service spwn runs from `spwn.toml`, never an admin URL to a server the user operates; spwn sets
  `file_copy_method` itself.
- **Decision (proposed):** statements run through the image's `psql` inside the container, so there is no Postgres
  client in spwn, no credentials to hold, and no dependency to justify.
- **Open:** is a project-shared server worth adding to P0, or should `pg-database` wait for P1, since
  `kind = "dir"` already forks Postgres? The case for P0 is resource cost: one Postgres per project instead of one
  per env and fork.
