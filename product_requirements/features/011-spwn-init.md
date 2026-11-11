# 011: spwn init

**Status:** In progress
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-11
**Requirements:** R13 (`spwn init` drafts a `spwn.toml` from an existing Compose file)
**Related:** [spec](../spec/spwn-toml-v1.md) "Compose interop", "Data, snapshots and forking"; [design §0, §9
`scaffold`](../../design/001-architecture.md); depends on [010](010-compose-driver.md) (the drafted file uses the
Compose driver) and [001](001-spwn-toml-parser.md) (the draft must pass `spwn check`)

## Summary

`spwn init` reads the repository's Compose file and writes a first `spwn.toml` that runs the same stack under spwn:
each Compose service listed, every published port named, databases marked as infra with readiness checks and their
data volumes turned into forkable `[data.*]` entries. The draft passes `spwn check` and comments on every choice it
could not make.

## Problem / motivation

The first ten minutes decide adoption. A tech lead with a working `docker-compose.yml` should get a running,
forkable env without reading the whole spec. Writing `spwn.toml` by hand means learning port names, stages, data
entries and readiness checks before seeing any value.

## User stories

- As a **tech lead**, I want `spwn init && spwn up` to give me my Compose stack per worktree in under a minute, so
  that I can try spwn before committing to it.
- As a **power user**, I want the draft to say what it guessed and what I should check, so that I can trust it.
- As a **platform engineer**, I want `spwn init` to be deterministic and never overwrite an existing file, so that
  running it in CI or a script is safe.

## Requirements

### Functional

- **FR-1: Input.** `spwn init` finds the Compose file the way `docker compose` does (`compose.yaml`, `compose.yml`,
  `docker-compose.yaml`, `docker-compose.yml`, plus a matching `*.override.*`), or uses `--compose <file>` (repeatable).
  It loads it with compose-go (PRD 010 FR-1). With no Compose file it writes a minimal commented `spwn.toml` with a
  `version`, `name` and one example `run` service, and says so.
- **FR-2: Output.** It writes `spwn.toml` in the worktree root. It never overwrites an existing `spwn.toml`: it
  exits 1 naming the file, and `--stdout` prints the draft instead. `--json` prints `{ "path", "services",
  "notes" }`.
- **FR-3: Name.** `name` is the Compose project name if set, else the repository directory's name, lower-cased to
  Compose's allowed characters.
- **FR-4: Services.** Every Compose service becomes `[services.<name>]` with `compose = "<name>"`, in the Compose
  file's order. `[compose].files` lists the files used.
- **FR-5: Ports.** Every published container port becomes a `[ports.<name>]` and a `ports = { <container port> =
  "<name>" }` mapping. Names come from a table of well-known ports (5432 → `pg`, 6379 → `redis`, 3306 → `mysql`,
  27017 → `mongo`, 9200 → `search`, 5672 → `amqp`, 4566 → `aws`, …), otherwise `<service>` for a service's only
  port or `<service>-<port>`. Well-known non-HTTP ports get `protocol = "tcp"`; others default to `http` (and so
  get a preview URL).
- **FR-6: Known images.** For images it recognises by repository (`postgres`, `redis`, `valkey`, `mysql`,
  `mariadb`, `mongo`, `elasticsearch`/`opensearch`, `rabbitmq`, `minio`, `localstack`): `stage = "infra"`, a
  readiness check that runs inside the container (e.g. `pg_isready -h 127.0.0.1`, `redis-cli ping`), and, when the
  image's data directory is a named volume in the Compose file, a `[data.<service>data]` entry with `kind = "dir"`,
  `service`, `mount` and `fork = "auto"`. Postgres also gets a `url`, built from `POSTGRES_USER`,
  `POSTGRES_PASSWORD` and `POSTGRES_DB` in the Compose file when present. Caches (`redis`, `valkey`) get
  `fork = "empty"`.
- **FR-7: App services.** Services with `build:` or an unknown image stay `stage = "app"` with an `http` readiness
  check on their first HTTP port when they have one, and a `# TODO` comment otherwise.
- **FR-8: Comments.** The draft carries a short header saying it was drafted from which files, and a `# spwn
  init:` comment on each line that was a guess (port names, readiness, fork strategy). It adds commented-out
  `[snapshots.seeded]` and `[[hooks.provision]]` examples when a database was found, since migrations and seeds
  cannot be inferred.
- **FR-9: Valid by construction.** The draft is checked with the same loader as `spwn check` before it is written;
  a draft that would not pass is a bug, reported as such, and nothing is written.
- **FR-10: Next steps.** After writing, `init` prints what it found (services, ports, data entries), the notes,
  and `spwn up` as the next command.
- **FR-11: macOS note.** On macOS, when a data entry backs a container, `init` adds one note that Docker Desktop's
  file sharing slows databases somewhat and that forks still clone on APFS (design §0); it does not suggest moving
  the database to the host.

### Non-functional

- **NFR-1:** Deterministic: the same Compose input gives byte-identical output (golden tests).
- **NFR-2:** Offline and read-only apart from writing `spwn.toml`: no image pulls, no network, no Docker needed
  (`docker compose config` is not run; compose-go does the loading).
- **NFR-3:** Runs in under a second on a 30-service Compose file.

## Interface

```text
$ spwn init
spwn: drafted spwn.toml from docker-compose.yml
  services  postgres (infra, data pgdata), redis (infra, data redisdata, fork empty), api, worker
  ports     pg 5432, redis 6379, api 8080
  notes     api: readiness guessed as http "/" on port api; check it
            worker: no published port and unknown image; no readiness check
            add [snapshots.seeded] and a provision hook for migrations (commented examples included)
next: spwn up
```

## Acceptance criteria

- [ ] Golden tests over fixture Compose files (a Go API with Postgres and Redis; a Node app with MySQL; a
      Compose file with `extends`, an override file and `.env` interpolation; a file with no published ports) give
      the expected `spwn.toml`, and each output passes `spwn check`.
- [ ] `spwn init` with an existing `spwn.toml` exits 1 and leaves it unchanged; `--stdout` prints the draft.
- [ ] With no Compose file, the minimal draft passes `spwn check`.
- [ ] On a fixture Compose file shaped like the bench world (`testdata/compose-world/`: Postgres, Redis, a Go API),
      `spwn init && spwn up && spwn fork` works with no edits (integration_docker), and the fork's Postgres rows
      match the parent's.
- [ ] Running `init` twice on the same input with `--stdout` gives identical bytes.
- [ ] `init` makes no network call and does not need Docker running (tested with no `docker` on PATH).

## Out of scope

- Drafting from `devcontainer.json`, Tilt, Procfiles or `package.json` scripts (spec open question; later).
- Inferring migrations, seeds or snapshot `inputs`; the draft only includes commented examples.
- Installing Claude Code hooks or MCP config (`spwn install`, milestone 7).
- Editing the Compose file in any way.

## Edge cases and failure modes

- Two Compose services publish the same well-known port: the second gets `<service>-<name>` (e.g. `pg`,
  `analytics-pg`).
- A port published as a range or with `network_mode: host`: left out, with a note pointing at PRD 010's limits.
- A data volume is a bind mount (`./data/pg:/var/lib/postgresql/data`) rather than a named volume: the draft still
  adds a `[data.*]` entry (so forks work), with a note that the bind path is no longer used under spwn.
- Credentials found in the Compose file (`POSTGRES_PASSWORD`) are already in the repo; the draft references them in
  `url` but never copies other secrets (`env_file:` contents, `*_KEY`, `*_TOKEN`); those get a `# TODO secrets`
  note.

## Open questions / decisions

- **Decision (2026-11-11, user):** build now. The user asked for `spwn init` on 2026-11-11, which is the sign-off
  this PRD needed; status moved from Draft to In progress. The Compose runtime driver (010) stays out of scope: the
  draft uses `compose = "<name>"` and `[compose].files`, which `internal/config` already accepts, so the draft passes
  `spwn check` before 010 lands; `spwn up` on it waits for 010.
- **Decision (proposed):** keep stateful services as Compose services rather than converting them to `image`
  services: the user's Compose file stays the source of truth for images and settings, which is the adoption
  story R4 and R13 promise.
- **Open:** should `spwn init` also offer `--no-compose`, converting each Compose service into a native `image`
  service so the repo can drop Compose entirely? Proposed: not in P0.
