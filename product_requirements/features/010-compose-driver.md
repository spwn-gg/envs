# 010: Compose driver

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-12-08 (every criterion verified against real Docker; status Done)
**Requirements:** R4 (Compose override driver via compose-go: per-env project, port remap, volume swap); NFR "never
edit a user's Compose files"
**Related:** [spec](../spec/spwn-yaml-v1.md) "Including Compose files", "Driver-specific keys"; [design §5, §9
`compose`, §10 decisions 24 and 25, §11 milestone 5](../../design/001-architecture.md); builds on
[014](014-compose-shaped-schema.md) (the schema this PRD is written against), [006](006-container-driver.md)
(containers, labels, in-container readiness and hooks), [005](005-world-fork.md) (fork pause), [007](007-daemon.md),
[009](009-doctor.md)

## Summary

A team that already runs its stack with `docker compose up` adds `include: [docker-compose.yml]` to `spwn.yaml`
instead of rewriting each service. Every Compose service appears in the env by its Compose name; spwn runs them as
one Compose project per env, with published ports moved into the env's block and the named volumes a
`volumes.<name>` entry claims swapped for that volume's forked directory. A `services.<name>` mapping adds spwn's
own keys (port names, a health check, `post_start`, secrets) to a Compose service. The user's Compose files are
never edited.

## Problem / motivation

Overview goal 5: "Teams already using Compose or Tilt adopt spwn without rewriting their setup." Two worktrees that
both run `docker compose up` collide on project name, host ports and named volumes, which is why several small
tools exist just to rename Compose projects per worktree. None of them forks the data. Until this PRD, a `.yml`
entry in `include` failed `spwn check` with "Compose includes arrive with PRD 010".

## User stories

- As a **tech lead**, I want `spwn.yaml` to include our existing `docker-compose.yml` so that every worktree gets
  its own copy of the stack with no edits to the Compose file.
- As a **power user**, I want `spwn fork` to copy the Postgres volume of a Compose service the same way it copies a
  container service's data, so that Compose users get the same fork.
- As a **platform engineer**, I want `spwn doctor` to find and remove a Compose env's containers, networks and
  volumes after a crash, the same as for container services.

## Requirements

### Functional

- **FR-1: Loading.** An `include` entry ending in `.yml` or `.yaml` (relative to the file that lists it) is loaded
  with `compose-go/v2` exactly as `docker compose` would: the project directory's `.env`, variable interpolation
  from the caller's environment, `extends` and override merging. Every Compose profile is enabled at load so each
  service is seen; spwn's own profile selection decides what starts (FR-2). A load error is reported at the
  `include` entry with the Compose loader's own message, by `spwn check` and by `spwn up` before anything is
  allocated. Several Compose files in one `include` form one project, in order.
- **FR-2: Services.** Every service of the project appears in the spec by its Compose name with the `compose`
  driver and starts with the env. A `services.<name>` mapping of that name adds any common key to it (`depends_on`,
  `healthcheck`, `environment`, `secrets`, `profiles`, `restart`, `post_start`, `pre_stop`) plus `ports` (FR-4) and
  `volumes` (FR-5); `run`, `image`, `url` and the container-only keys are errors that say the Compose file defines
  the service. A `services.<name>` entry whose name is neither a Compose service nor sets a driver key is an error listing the Compose
  services. The Compose file's `depends_on` (service names) and `profiles` carry over to the spwn service; a Compose
  `healthcheck` is honoured as `healthcheck.cmd` when the entry sets no `healthcheck`. spwn's profiles apply as to
  any service (PRD 014 FR-9): an unselected Compose service is left out, and a Compose `depends_on` on it goes
  quietly, as `docker compose` leaves it out.
- **FR-3: Project per env.** Each env runs as one Compose project named `{{ name }}-{{ env.slug }}`, lower-cased and
  reduced to the characters Compose allows. Containers, networks and project-scoped volumes are therefore namespaced
  per env, and two envs of one worktree's Compose file never share them.
- **FR-4: Ports.** Every port a Compose service publishes is remapped into the env's block and named after the
  service: the first published port gets the service's name, the next ones `<service>-<container port>`, protocol
  `http`. The mapping's `ports` list renames and retypes them (`ports: ["pg:5432/tcp"]`); each entry needs the
  container port it names, which the Compose service must publish or expose. A published port range and
  `network_mode: host` are errors at `spwn check`, since they cannot be remapped per env.
- **FR-5: Volumes.** `volumes.<name>` for a Compose named volume takes its owner and mount from the one Compose
  service that mounts it (two services mounting it, or none, is an error) and gets every volume setting:
  the env's forked directory is bound over the volume's target, so it is materialized, forked, snapshotted and
  reset like a container service's volume. `volumes: ["<name>:<path>"]` on the mapping adds a spwn volume over a
  path the Compose file leaves anonymous or binds; bind mounts belong in the Compose file. A Compose named volume
  with no `volumes.<name>` entry stays a project-scoped Compose volume: isolated per env, labelled, removed on
  `down`, not forked. A volume the Compose file marks `external` is never labelled or removed.
- **FR-6: The override file.** spwn writes `.spwn/compose.override.yml` (under `.spwn/forks/<slug>/` for a
  shared-worktree child) on every `up`, `fork`, `reset` and adoption, and passes it as the last `-f`. Per service:
  - **ports:** published ports replaced (Compose `!override`) by `127.0.0.1:<host port>:<container port>` for each
    port of FR-4, or `!reset []` for a service with none. Nothing is published on any address but 127.0.0.1.
  - **volumes:** a bind mount of each FR-5 volume's path over its target (read-only when the mount says so).
  - **labels:** `spwn.env`, `spwn.service`, `spwn.project` on containers, and `spwn.env` on the project's networks
    and volumes, so doctor reconciles them by label (PRD 009).
  - **environment:** what a container service gets (PRD 014 FR-16): the automatic variables, the service's own
    ports with container-side values, its `environment` rendered from inside, its listed secrets. A variable whose
    value carries a secret is listed by name only; the value reaches `docker compose` through its process
    environment (NFR: secrets never on disk).
  - **restart:** `"no"`, since spwn restarts (FR-10).
- **FR-7: Starting.** `docker compose -p <project> --project-directory <worktree> [--profile <p>…] -f <files…>
  -f <override> up -d --no-deps <service>` per node of the start graph (PRD 014 FR-14), with the env's profile
  selection passed as `--profile`. Then spwn's readiness checks run as for container services: `cmd` checks and
  `post_start` entries inside the container, `http`/`tcp` against the host port. A Compose `build:` is built by
  `docker compose` as it would be for the user.
- **FR-8: Stopping and down.** `stop` stops and removes the service's container (as PRD 006 FR-13 does; the next
  `up` recreates it); `down` runs `docker compose down --volumes --remove-orphans` for the project, then sweeps
  containers, networks and volumes by `spwn.env` label. Only project-scoped volumes go; an `external` volume is
  never removed.
- **FR-9: Fork.** A Compose service's volumes fork exactly like a container service's: `docker pause` of the owning
  container, checkpoint inside the container for Postgres, clone, `docker unpause`. The child env gets its own
  project, override and block.
- **FR-10: Supervision.** Compose services get the container driver's supervision (restart on failure up to 3,
  then `degraded`), done by spwn through `docker compose up -d --no-deps <svc>`.
- **FR-11: Status and logs.** `spwn status` shows each Compose service's container and state; `spwn logs <svc>`
  reads the container's output through the runtime, as for container services (PRD 006 FR-8).

### Non-functional

- **NFR-1:** The user's Compose files and `.env` are read only; a test hashes them before and after `up`, `fork`,
  `reset` and `down`.
- **NFR-2:** The override generation is a pure function (Compose project + spec + env → YAML), golden-tested
  against fixture Compose files with no Docker.
- **NFR-3:** Needs only what the container driver needs plus Docker Compose v2 (part of Docker Desktop and the
  Linux `docker-compose-plugin`). `spwn check` warns and `doctor` reports when `docker compose version` fails.
- **NFR-4:** New dependency: `github.com/compose-spec/compose-go/v2`, approved in CLAUDE.md and design §8, plus its
  own YAML parser `go.yaml.in/yaml/v4` for the two places that read what compose-go's model drops (the test
  runtime's override parsing, `spwn init`'s raw scan); no new module (design §9.1).

## Interface

```yaml
version: 1
name: orders
include: [docker-compose.yml]             # postgres, api and worker come from here

services:
  postgres:                               # the Compose service, with spwn's keys added
    ports: ["pg:5432/tcp"]                # names the published 5432; unnamed ports are "<service>[-<port>]"
    secrets: [APP_SECRET]
    healthcheck: { cmd: pg_isready -h 127.0.0.1 }
    post_start:
      - command: createdb -U postgres orders || true

volumes:
  pgdata:                                 # the Compose named volume postgres mounts; now forked per env
    url: "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"

secrets:
  APP_SECRET:
```

```text
$ spwn check
spwn.yaml:6:1: error: services.postgres.ports: Compose service "postgres" neither publishes nor exposes port 9999; it has 5432, 5433
spwn.yaml:3:12: error: include[0]: loading docker-compose.yml: yaml: line 3: did not find expected ',' or ']'
spwn.yaml:3:12: warning: include[0]: spwn up will fail: docker compose is not available (...)

$ spwn up
spwn: compose  project orders-k3f9, override .spwn/compose.override.yml
spwn: start    postgres ready in 2.1s
spwn: start    api ready in 0.9s
```

## Acceptance criteria

Verified by `go test -race ./...` (unit tests use the fake runtime in `internal/drivers/drivertest`, which simulates
`docker compose up` and `down`) or by the named Docker run. The integration_docker items were verified on
2026-11-11 and 2026-11-12 against Docker Desktop (engine 29.9.2, Compose 5.6.1) on the branch written against the
earlier schema; after the port to the Compose-shaped schema (2026-11-27) they have not been rerun, so they stay
open until the Docker run is repeated.

- [x] Golden tests: for fixture Compose files (ports in short and long syntax, named volumes, `external` volumes,
      `build:`, `extends`, `.env` interpolation), the generated override matches the golden YAML.
      (`compose.TestOverrideGolden` over `internal/compose/testdata/{basic,extends}`; `TestOverrideMergesAsCompose`
      loads fixture plus override through compose-go and checks the merged project is the per-env one.)
- [x] A Compose include brings its services in by name with auto-named ports, Compose health checks, `depends_on`
      and profiles; a `services.<name>` mapping adds keys; `volumes.<name>` takes its owner from the Compose
      file; profiles drop an unselected Compose service. (`config.TestComposeIncludeResolved`,
      `config.TestComposeProfiles`)
- [x] `spwn check` reports each FR-2, FR-4 and FR-5 error with the `spwn.yaml` file:line (a service of no driver,
      an image shadowing a Compose service, an unpublished port, a bind mount on a Compose service, two owners, a
      port name clash, host networking, a port range) and a broken Compose file at the include entry with the
      Compose loader's message. (`config.TestComposeDiagnostics`, `cli.TestCheckCompose`)
- [x] `up` starts every Compose service through `docker compose up -d --no-deps` with the env's `--profile`
      selection, readiness runs inside the container, the secret reaches the compose CLI's environment and nothing
      under `.spwn/` or argv; `down` runs `compose down --volumes --remove-orphans` and sweeps networks and volumes
      by label; doctor then reports nothing. (`engine.TestComposeUp`, `engine.TestComposeProfilesPassed`)
- [x] Two envs from one Compose file (two worktrees) run side by side with different projects, host ports and
      data; `docker ps` shows only 127.0.0.1 bindings (integration_docker, `cmd/spwn TestDockerComposeWorldForks`;
      passed 2026-11-11 on the earlier schema and again 2026-12-08 on the Compose-shaped schema, Docker Desktop
      engine 29.9.2, Compose 5.6.1).
- [x] Fork of a Compose env with a Postgres volume gives a child whose rows match the parent's at the pause, with
      the parent paused once (integration_docker, same oracle as PRD 006; `TestDockerComposeWorldForks`, passed
      2026-11-11 on the earlier schema with `pause_ms` 111 and 113, and again 2026-12-08 on the Compose-shaped
      schema with `pause_ms` 140, Docker Desktop engine 29.9.2, Compose 5.6.1. The checkpoint, sync,
      pause, unpause order is checked against the fake by `engine.TestComposePostStartAndCheckpoint`.)
- [x] `down` removes the project's containers, networks and project-scoped volumes and keeps an `external`
      volume; `doctor` then reports nothing. (`engine.TestComposeUp`, `engine.TestComposeLeftoverRemovedByLabel`
      against the fake; an external volume is never labelled, `compose.TestOverrideMergesAsCompose`, so neither
      `compose down` nor the label sweep touches it.)
- [x] Kill -9 of the daemon during a Compose `up`, then `doctor --fix --yes`, leaves no labelled container,
      network or volume (extends PRD 009's crash table). (`cmd/spwn TestDockerKill9ComposeUpThenDoctorFix`,
      integration_docker; passed 2026-11-12 on the earlier schema and again 2026-12-08 on the Compose-shaped schema:
      `record_kept` adopted the orphan env, `record_lost` removed 3 containers, the network, the volume and the data
      root, and both ended with "no problems".)
- [x] The Compose files and `.env` are byte-identical after up, fork, reset and down. (`engine.TestComposeFilesReadOnly`)
- [x] A secret declared for a Compose service reaches the container's environment and appears nowhere under
      `.spwn/` or the state directory. (`engine.TestComposeUp`: the value is in the compose CLI's environment and in
      no argv or file under `.spwn/`; `compose.TestOverrideMergesAsCompose`: a name-only entry resolves to it.)
- [x] A Compose service that exits non-zero is restarted up to 3 times, then the env is `degraded`.
      (`engine.TestComposeRestartThenDegraded`, through `docker compose up -d --no-deps <svc>`)
- [x] A Compose file that no longer loads, or a missing `docker compose`, is refused before anything is allocated.
      (`engine.TestComposeBrokenRefusedBeforeAllocation`, `engine.TestComposeNoComposeRefused`)

## Out of scope

- Tilt, `devcontainer.json`, and Kubernetes manifests (spec open questions).
- Compose `deploy:` replicas beyond one and `docker compose watch`.
- Editing or generating the user's Compose file (that is never done; `spwn init`, PRD 011, writes only `spwn.yaml`).
- Podman Compose; Podman's docker-compatible CLI with Docker Compose v2 should work but is not tested in P0.
- Compose long syntax for `ports` and `volumes` in `spwn.yaml` (PRD 014 out of scope).

## Edge cases and failure modes

- A Compose service publishes a UDP port: it is mapped like TCP and published as udp in the override.
- The Compose file binds a host path outside the worktree (`/var/run/docker.sock`, `~/.aws`): allowed, passed
  through unchanged.
- A clone-mode fork: relative bind mounts (`./src:/app`) resolve against the child worktree because
  `--project-directory` is the child's worktree.
- The Compose file changes while envs run: the next `up`, `fork` or `reset` regenerates the override; running
  containers are not touched until then.
- `docker compose up` fails halfway: the env is `failed`, and `down` removes everything the project created.
- A Compose service name that is not a valid spwn identifier (a dot, say): the auto port name replaces the dot
  with a dash; a name spwn cannot use at all is an error at the include entry.
- A Compose service and a `run`/`image` service of the same name: an error at the entry; rename one.
- A Compose service's auto port name collides with a port another service declares: an error at the include entry
  that says how to name the Compose port.

## Open questions / decisions

- **Decision (2026-11-11, user):** the user asked for the Compose driver to be built while this PRD was still
  `Draft`; that request is its sign-off.
- **Decision (accepted 2026-11-11):** spwn, not Compose, owns ordering, readiness and restarts (FR-7, FR-10), so a
  Compose service behaves exactly like a container service everywhere else (fork pause, MCP, doctor).
- **Decision (2026-11-11, implementation):** the compose driver wraps the container driver. `docker compose up -d
  --no-deps <svc>` starts a service and its container is found by Compose's own labels
  (`com.docker.compose.project`, `com.docker.compose.service`); from then on stop, pause, unpause, exec, wait, logs
  and state are the container driver's, on the container id the registry records (design §10, decision 24).
- **Deviation (2026-11-11):** `spwn logs <svc>` reads `docker logs <container>` through the runtime, as for container
  services (PRD 006 FR-8), not `docker compose logs`, and nothing is mirrored to `.spwn/logs/<svc>.log`.
- **Decision (2026-11-11):** the Compose project is loaded twice per `up`: once with the spec (and again before
  anything is allocated, to refuse a file that stopped loading), and once per env with its project name, so
  `COMPOSE_PROJECT_NAME` interpolates as `docker compose -p` would set it. Both loads take milliseconds.
- **Decision (2026-11-11):** the override's `environment` holds the same variables a container service gets, not
  only the entry's `environment`, so `{{ ports.pg }}`, `PGPORT` and `SPWN_ENV_ID` mean the same in both drivers.
  A variable whose rendered value contains any secret's value is written by name only and the value goes in the
  compose CLI's environment.
- **Decision (2026-11-11):** the label sweep on `down` (`container.RemoveEnv`) removes networks and volumes labelled
  `spwn.env=<id>` too, and `doctor` gains a `volume` finding for a labelled volume with no record.
  `docker compose down --volumes --remove-orphans` runs first and its failure is a warning because the sweep is the
  backstop.
- **Decision (2026-11-27, port to the Compose-shaped schema; design §10 decision 25):**
  - Compose services enter the spec from `config.Load`: a `.yml`/`.yaml` include is loaded through
    `internal/compose` (which no longer imports `config`) and its services, ports, volume owners, health checks,
    `depends_on` and profiles are decoded with the rest of the file, so `spwn check`, the engine and `spwn init`
    see one spec. The old `[compose]` table, `compose = "<svc>"` key and `include = "listed" | "all"` are gone:
    every Compose service runs, under its Compose name.
  - Unmapped published ports are no longer dropped with a notice: every published port is named automatically
    (`<service>`, then `<service>-<port>`), so nothing is left unpublished and the `ports` array only renames.
  - The Compose file's `depends_on` and `profiles` carry over, and a Compose `healthcheck` becomes
    `healthcheck.cmd` (its interval and retries are not copied; spwn's defaults apply). Compose-derived
    `depends_on` on a service the profile selection leaves out is dropped quietly.
  - compose-go loads with every profile enabled (`"*"`) so spwn's profile selection is the one mechanism; the
    selection is passed to `docker compose` as `--profile` so a gated service it includes can start.
  - `volumes` on a Compose service's entry is allowed for named spwn volumes only, which lets a bind-mounted or
    anonymous data directory become a forkable volume; the old FR-2 check of a `mount` against the Compose
    service's volume targets is replaced by the owner coming from the Compose file.
- **Open:** a container service and a Compose service of one spec are on different networks (`spwn-<slug>` and
  `<project>_default`), so `{{ services.<name>.host }}` does not resolve across the two. Mixed specs are not
  expected in P0; if they are, the Compose services could join the env network through the override.
- **Open:** should Compose named volumes that no `volumes.<name>` entry claims be forked by copying them (slow,
  through a helper container), or stay per-env and start empty in a child, as implemented?
