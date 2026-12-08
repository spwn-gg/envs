# 011: spwn init

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-12-08 (every criterion verified against real Docker; status Done)
**Requirements:** R13 (`spwn init` drafts a `spwn.yaml` from an existing Compose file)
**Related:** [spec](../spec/spwn-yaml-v1.md) "Including Compose files", "Volumes, snapshots and forking"; [design §0,
§9 `scaffold`, §10 decision 23](../../design/001-architecture.md); depends on [010](010-compose-driver.md) (the
drafted file includes the Compose file) and [014](014-compose-shaped-schema.md) (the shape the draft is written in;
the draft must pass `spwn check`)

## Summary

`spwn init` reads the repository's Compose file and writes a first `spwn.yaml` that runs the same stack under spwn:
the Compose file included, every published port named, databases given a readiness check and their data volumes
fork settings. The draft passes `spwn check` and comments on every choice it could not make.

## Problem / motivation

The first ten minutes decide adoption. A tech lead with a working `docker-compose.yml` should get a running,
forkable env without reading the whole spec. Writing `spwn.yaml` by hand means learning port names, volumes and
readiness checks before seeing any value.

## User stories

- As a **tech lead**, I want `spwn init && spwn up` to give me my Compose stack per worktree in under a minute, so
  that I can try spwn before committing to it.
- As a **power user**, I want the draft to say what it guessed and what I should check, so that I can trust it.
- As a **platform engineer**, I want `spwn init` to be deterministic and never overwrite an existing file, so that
  running it in CI or a script is safe.

## Requirements

### Functional

- **FR-1: Input.** `spwn init` finds the Compose file the way `docker compose` does (`compose.yaml`, `compose.yml`,
  `docker-compose.yml`, `docker-compose.yaml`, plus a matching `*.override.*`), or uses `--compose <file>` (repeatable).
  It loads it with compose-go (PRD 010 FR-1). With no Compose file it writes a minimal commented `spwn.yaml` with a
  `version`, `name` and one example `run` service, and says so.
- **FR-2: Output.** It writes `spwn.yaml` in the worktree root. It never overwrites an existing `spwn.yaml`: it
  exits 1 naming the file, and `--stdout` prints the draft instead. `--json` prints `{ "path", "name", "files",
  "services", "ports", "notes" }`.
- **FR-3: Name.** `name` is the Compose project name if set, else the repository directory's name, lower-cased to
  Compose's allowed characters.
- **FR-4: Services.** `include` lists the Compose files used. Every Compose service gets a `services.<name>`
  mapping, in the Compose file's order, carrying what the Compose file cannot say: port names, a readiness check, a
  volume to fork, and TODO comments.
- **FR-5: Ports.** Every published container port is named in the service's `ports` list
  (`ports: ["pg:5432/tcp"]`). Names come from a table of well-known ports (5432 → `pg`, 6379 → `redis`, 3306 →
  `mysql`, 27017 → `mongo`, 9200 → `search`, 5672 → `amqp`, 4566 → `aws`, …), otherwise `<service>` for a
  service's only port or `<service>-<port>`. Well-known non-HTTP ports get `/tcp`; others default to `http` (and so
  get a preview URL).
- **FR-6: Known images.** For images it recognises by repository (`postgres`, `redis`, `valkey`, `mysql`,
  `mariadb`, `mongo`, `elasticsearch`/`opensearch`, `rabbitmq`, `minio`, `localstack`): a readiness check that runs
  inside the container (e.g. `pg_isready -h 127.0.0.1`, `redis-cli ping`) and, when the image's data directory is a
  Compose named volume, a `volumes.<compose volume>` mapping with `fork: auto`. Postgres also gets a `url`, built
  from `POSTGRES_USER`, `POSTGRES_PASSWORD` and `POSTGRES_DB` in the Compose file when present. Caches (`redis`,
  `valkey`) get `fork: empty`.
- **FR-7: App services.** Services with `build:` or an unknown image get an `http` readiness check on their first
  HTTP port when they have one, keep their Compose `healthcheck` when they have that instead, and get a `# TODO`
  comment otherwise.
- **FR-8: Comments.** The draft carries a short header saying it was drafted from which files, and a `# spwn
  init:` comment on each line that was a guess (port names, readiness, fork strategy). It adds commented-out
  `snapshots.seeded` and `hooks.provision` examples (the hook with `depends_on` on the database) when a
  database was found, since migrations and seeds cannot be inferred.
- **FR-9: Valid by construction.** The draft is checked with the same loader as `spwn check` before it is written;
  a draft that would not pass is a bug, reported as such, and nothing is written.
- **FR-10: Next steps.** After writing, `init` prints what it found (services, ports, volumes), the notes, and
  `spwn up` as the next command.
- **FR-11: macOS note.** On macOS, when a volume backs a container, `init` adds one note that Docker Desktop's
  file sharing slows databases somewhat and that forks still clone on APFS (design §0); it does not suggest moving
  the database to the host.

### Non-functional

- **NFR-1:** Deterministic: the same Compose input gives byte-identical output (golden tests).
- **NFR-2:** Offline and read-only apart from writing `spwn.yaml`: no image pulls, no network, no Docker needed
  (`docker compose config` is not run; compose-go does the loading).
- **NFR-3:** Runs in under a second on a 30-service Compose file.

## Interface

```text
$ spwn init
spwn: drafted spwn.yaml from docker-compose.yml
  services  postgres (postgres, volume pgdata), redis (redis, volume redisdata, fork empty), api, worker
  ports     pg 5432, redis 6379, api 8080
  notes     api: readiness guessed as http "/" on port api; check it
            worker: no published port and unknown image; no readiness check
            add snapshots.seeded and a provision hook for migrations (commented examples included)
next: spwn up
```

The draft for the Go API fixture (`internal/scaffold/testdata/goapi.golden`) is the reference output.

## Acceptance criteria

- [x] Golden tests over fixture Compose files (a Go API with Postgres and Redis; a Node app with MySQL; a
      Compose file with `extends`, an override file and `.env` interpolation; a file with no published ports) give
      the expected `spwn.yaml`, and each output passes `spwn check` (`internal/scaffold`, `TestDraftGolden`; fixtures
      and goldens under `internal/scaffold/testdata/`, regenerated for the Compose-shaped schema on 2026-11-27).
- [x] `spwn init` with an existing `spwn.yaml` exits 1 and leaves it unchanged; `--stdout` prints the draft
      (`internal/cli`, `TestInitNeverOverwrites`).
- [x] With no Compose file, the minimal draft passes `spwn check` (`TestDraftGolden/minimal`,
      `TestInitWithoutComposeFile`).
- [x] On a fixture Compose file shaped like the bench world (`testdata/compose-world/`: Postgres, Redis, a Go API),
      `spwn init && spwn up && spwn fork` works with no edits (integration_docker), and the fork's Postgres rows
      match the parent's. (`cmd/spwn TestDockerComposeWorldForks`; passed 2026-11-11 on the earlier schema with the
      Compose driver of PRD 010, where the only edit the test makes is `fork: { worktree: shared }`, and again
      2026-12-08 on the Compose-shaped schema against Docker Desktop engine 29.9.2 and Compose 5.6.1, `pause_ms` 140.)
- [x] Running `init` twice on the same input with `--stdout` gives identical bytes (`TestInitStdoutIsDeterministic`;
      `TestDraftGolden` also compares two runs).
- [x] `init` makes no network call and does not need Docker running (`TestDraftGolden` runs with an empty `PATH`;
      the drafter has no exec or net call).

## Out of scope

- Drafting from `devcontainer.json`, Tilt, Procfiles or `package.json` scripts (spec open question; later).
- Inferring migrations, seeds or snapshot `inputs`; the draft only includes commented examples.
- Installing Claude Code hooks or MCP config (`spwn install`, milestone 7).
- Editing the Compose file in any way.

## Edge cases and failure modes

- Two Compose services publish the same well-known port: the second gets `<service>-<name>` (e.g. `pg`,
  `analytics-db-pg`).
- A port published as a range or with `network_mode: host`: left out, with a note pointing at PRD 010's limits.
- A data volume is a bind mount (`./data/mysql:/var/lib/mysql`) rather than a named volume: the draft adds
  `volumes: ["<service>data:/var/lib/mysql"]` to the service's mapping and a `volumes.<service>data` entry (so
  forks work), with a note that the bind path is no longer used under spwn.
- A Compose named volume mounted by two services: no `volumes.<name>` entry (spwn volumes have one owner), with a note.
- Credentials found in the Compose file (`POSTGRES_PASSWORD`) are already in the repo; the draft references them in
  `url` but never copies other secrets (`env_file:` contents, `*_KEY`, `*_TOKEN`); those get a `# TODO secrets`
  note.

## Open questions / decisions

- **Decision (2026-11-11, user):** build now. The user asked for `spwn init` on 2026-11-11, which is the sign-off
  this PRD needed; status moved from Draft to In progress.
- **Decision (2026-11-11):** Compose discovery looks only in the worktree root, not in parent directories as
  `docker compose` also does, because `spwn.yaml` is written there and a Compose file above the repository is not
  this repository's stack. `--compose` paths are relative to the caller's directory.
- **Decision (2026-11-11):** service order comes from the Compose files themselves. compose-go's model keeps
  services in a map, so `scaffold` reads the `services:` keys of each file with compose-go's own YAML parser
  (`go.yaml.in/yaml/v4`, recorded in design §9.1 and §10 decision 23) and appends anything only compose-go knows
  about, sorted.
- **Decision (2026-11-11):** "stated in the Compose file" for `POSTGRES_PASSWORD` means literally: a value that
  reaches the service through `${…}` interpolation (`.env`, the environment) or `env_file:` is never copied into
  `url`; the url is written without a password and carries a `# TODO secrets` comment plus a note. `POSTGRES_USER`
  and `POSTGRES_DB` are taken after interpolation. The same raw scan follows one level of `extends: { file }`.
- **Decision (2026-11-11):** a known infra image whose data directory has no volume at all gets no `volumes.<name>`
  entry (FR-6 says a volume is what makes one) and a note saying there is nothing to fork; a bind mount there gets
  the entry plus the "path no longer used" note from Edge cases. Known images with `build:` count as app code
  (FR-7), since the image name no longer says what runs.
- **Decision (2026-11-11):** `--json` returns `{path, name, files, services, ports, notes}`; with `--stdout` the
  `path` is empty and a `draft` field carries the file, since stdout holds one JSON document. The human summary
  always goes to stderr, so `--stdout` leaves stdout as the bare draft.
- **Decision (2026-11-11):** the macOS note (FR-11) is a note in the summary and `--json`, not a comment in the
  file, so the file is byte-identical across platforms (NFR-1) and the golden tests pin `GOOS`.
- **Decision (2026-11-27, port to the Compose-shaped schema):** the draft is `include: [...]` plus one
  `services.<name>` mapping per Compose service with no driver key (PRD 010 FR-2), so there is no `compose = …`,
  `stage`, `[ports.*]` or `[data.*]`. Volumes keep their Compose names (`volumes.pgdata`, `volumes.db`), since
  that is how PRD 010 ties fork settings to a Compose volume; only a bind-mounted data directory gets a spwn-named
  volume (`<service>data`, `pgdata` for a service called `postgres`). Ordering is not drafted: the Compose
  `depends_on` carries over and the provision default (PRD 014) does the rest. The summary says the recognised
  image kind ("postgres", "redis") where it used to say "infra".
- **Open:** the well-known-port table was extended beyond the FR-5 list with 15672 (`rabbitmq`), 11211
  (`memcached`), 9092 (`kafka`), 1025 (`smtp`), and MinIO's 9000/9001 (`s3`, `minio-console`) when the image is
  MinIO. Add to it as users report ports.
- **Decision (proposed):** keep stateful services as Compose services rather than converting them to `image`
  services: the user's Compose file stays the source of truth for images and settings, which is the adoption
  story R4 and R13 promise.
- **Open:** should `spwn init` also offer `--no-compose`, converting each Compose service into a native `image`
  service so the repo can drop Compose entirely? Proposed: not in P0.
