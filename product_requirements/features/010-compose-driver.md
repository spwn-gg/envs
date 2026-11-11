# 010: Compose driver

**Status:** In progress
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-11
**Requirements:** R4 (Compose override driver via compose-go: per-env project, port remap, volume swap); NFR "never
edit a user's Compose files"
**Related:** [spec](../spec/spwn-toml-v1.md) "Driver-specific keys", "Compose interop, `[compose]`"; [design §5,
§11 milestone 5](../../design/001-architecture.md); builds on [006](006-container-driver.md) (containers, labels,
in-container readiness and hooks), [005](005-world-fork.md) (fork pause), [007](007-daemon.md), [009](009-doctor.md)

## Summary

A team that already runs its stack with `docker compose up` can point `spwn.toml` at its Compose file instead of
rewriting each service. spwn runs the listed Compose services as one Compose project per env, with host ports moved
into the env's block and named volumes that back a `[data.*]` entry swapped for that entry's forked directory. The
user's Compose files are never edited.

## Problem / motivation

Overview goal 5: "Teams already using Compose or Tilt adopt spwn without rewriting their setup." Two worktrees that
both run `docker compose up` collide on project name, host ports and named volumes, which is why several small
tools exist just to rename Compose projects per worktree. None of them forks the data. Today spwn refuses any
`compose = "<service>"` service ("arrive with R4").

## User stories

- As a **tech lead**, I want to add a `spwn.toml` that names services in our existing `docker-compose.yml` so that
  every worktree gets its own copy of the stack with no edits to the Compose file.
- As a **power user**, I want `spwn fork` to copy the Postgres volume of a Compose service the same way it copies a
  container service's data, so that Compose users get the same fork.
- As a **platform engineer**, I want `spwn doctor` to find and remove a Compose env's containers, networks and
  volumes after a crash, the same as for container services.

## Requirements

### Functional

- **FR-1: Loading.** The `[compose]` files (default `["docker-compose.yml"]`, relative to the worktree) are loaded
  with `compose-go/v2` exactly as `docker compose` would: the same `.env` file, variable interpolation from the
  caller's environment, `extends`, profiles off. A load error is reported with the Compose file's own message and
  path at `spwn check`, before anything starts.
- **FR-2: Validation.** `spwn check` fails, with the `spwn.toml` file:line, when a `compose = "<svc>"` names a
  service the Compose project does not have, when a `ports = { <container port> = "<name>" }` key is not a port the
  Compose service publishes or exposes, or when a `[data.*]` entry's `mount` (for a Compose-owned entry) is not a
  volume target of that service.
- **FR-3: Project per env.** Each env runs as one Compose project named by `[compose].project` (default
  `"{{ name }}-{{ env.slug }}"`), lower-cased and stripped to Compose's allowed characters. Containers, networks and
  project-scoped volumes are therefore namespaced per env, and two envs of one worktree's Compose file never share
  them.
- **FR-4: Which services run.** With `include = "listed"` (default), only the services named by `compose = …` in
  `spwn.toml` start, with `--no-deps`; spwn's own stages and `depends_on` order them. With `include = "all"`, every
  Compose service starts; those not named in `spwn.toml` start with the infra stage and have no readiness check.
- **FR-5: The override file.** spwn writes `.spwn/compose.override.yml` (under `.spwn/forks/<slug>/` for a
  shared-worktree child) and passes it as the last `-f`. It holds, per started service:
  - **ports:** published ports replaced (Compose `!override`) by `127.0.0.1:<host port>:<container port>` for each
    mapping in `ports = { … }`, with the host port from the env's block. A published port with no mapping is not
    published at all (Compose `!reset`), and `up` prints one line naming it, so two envs never fight over a host
    port. Nothing is published on any address but 127.0.0.1.
  - **volumes:** a volume whose target is the `mount` of a `[data.*]` entry owned by this service is replaced by a
    bind mount of the entry's path (the same per-env data root as container services, PRD 003). Other named
    volumes stay project-scoped Compose volumes: isolated per env, not forked, not reset.
  - **labels:** `spwn.env`, `spwn.service`, `spwn.project` on containers, and `spwn.env` on the project's networks
    and volumes, so doctor reconciles them by label (PRD 009).
  - **environment:** the service's `env` table from `spwn.toml`, rendered from the consumer's point of view (PRD
    006 decision). Secret values are not written into the file: the override lists the variable name only, and the
    value reaches `docker compose` through its process environment (NFR: secrets never on disk).
- **FR-6: Starting.** `docker compose -p <project> --project-directory <worktree> -f <files…> -f <override> up -d
  --no-deps <services>` per stage, then spwn's readiness checks run as for container services: `cmd` checks and
  `in` hooks inside the container (`docker compose exec`), `http`/`tcp` against the host port. Compose
  `healthcheck`s are not waited on. A Compose `build:` is built by `docker compose` as it would be for the user.
- **FR-7: Stopping and down.** `stop` stops the project's containers; `down` runs `docker compose -p <project> down
  --volumes --remove-orphans` with the same files, then sweeps by `spwn.env` label as for container services. Only
  project-scoped volumes go; a volume the Compose file marks `external` is never removed.
- **FR-8: Fork.** A Compose service's data entries fork exactly like a container service's: `docker pause` of the
  owning containers, checkpoint inside the container for Postgres, clone, `docker unpause`. The child env gets its
  own project, override and block.
- **FR-9: Supervision.** Compose services get the container driver's supervision (restart on failure up to 3,
  then `degraded`), done by spwn through `docker compose up -d --no-deps <svc>`; the Compose `restart:` policy is
  overridden to `"no"` so the two never fight.
- **FR-10: Status and logs.** `spwn status` shows each Compose service's container and state; `spwn logs <svc>`
  shows `docker compose logs`, also mirrored to `.spwn/logs/<svc>.log` like container services.

### Non-functional

- **NFR-1:** The user's Compose files and `.env` are read only; a test hashes them before and after `up`, `fork`,
  `reset` and `down`.
- **NFR-2:** The override generation is a pure function (Compose project + spec + env → YAML), golden-tested
  against fixture Compose files with no Docker.
- **NFR-3:** Needs only what the container driver needs plus Docker Compose v2 (part of Docker Desktop and the
  Linux `docker-compose-plugin`). `spwn check` and `doctor` say so when `docker compose version` fails.
- **NFR-4:** New dependency: `github.com/compose-spec/compose-go/v2`, already approved in CLAUDE.md and design §8.

## Interface

```toml
[compose]
files = ["docker-compose.yml"]
project = "{{ name }}-{{ env.slug }}"
include = "listed"

[ports.pg]
protocol = "tcp"
[ports.api]

[services.db]
compose = "postgres"
stage = "infra"
ports = { 5432 = "pg" }
data = "pgdata"
ready = { cmd = "pg_isready -h 127.0.0.1" }

[services.api]
compose = "api"
ports = { 8080 = "api" }
ready = { http = "/healthz" }

[data.pgdata]
kind = "dir"
service = "db"
mount = "/var/lib/postgresql/data"
```

```text
$ spwn up
spwn: compose  project orders-k3f9, override .spwn/compose.override.yml
spwn: compose  postgres publishes 5433 with no port name; not published
spwn: start    db ready in 2.1s
spwn: start    api ready in 0.9s
```

## Acceptance criteria

- [ ] Golden tests: for fixture Compose files (ports in short and long syntax, named volumes, `external` volumes,
      `build:`, `extends`, `.env` interpolation), the generated override matches the golden YAML.
- [ ] `spwn check` reports each FR-2 error with the `spwn.toml` file:line, and a broken Compose file with the
      Compose loader's message.
- [ ] Two envs from one Compose file (two worktrees) run side by side with different projects, host ports and
      data; `docker ps` shows only 127.0.0.1 bindings (integration_docker).
- [ ] Fork of a Compose env with a Postgres data entry gives a child whose rows match the parent's at the pause,
      with the parent paused once (integration_docker, same oracle as PRD 006).
- [ ] `down` removes the project's containers, networks and project-scoped volumes and keeps an `external`
      volume; `doctor` then reports nothing.
- [ ] Kill -9 of the daemon during a Compose `up`, then `doctor --fix --yes`, leaves no labelled container,
      network or volume (extends PRD 009's crash table).
- [ ] The Compose files and `.env` are byte-identical after up, fork, reset and down.
- [ ] A secret declared for a Compose service reaches the container's environment and appears nowhere under
      `.spwn/` or the state directory.
- [ ] A Compose service that exits non-zero is restarted up to 3 times, then the env is `degraded`.

## Out of scope

- Tilt, `devcontainer.json`, and Kubernetes manifests (spec open questions).
- Compose `profiles`, `deploy:` replicas beyond one, and `docker compose watch`.
- Editing or generating the user's Compose file (that is never done; `spwn init`, PRD 011, writes only `spwn.toml`).
- Podman Compose; Podman's docker-compatible CLI with Docker Compose v2 should work but is not tested in P0.

## Edge cases and failure modes

- A Compose service publishes a host port range or a UDP port: ranges are refused at `check` with a pointer to
  name each port; UDP is mapped like TCP.
- The Compose file uses `network_mode: host`: refused at `check` (its ports cannot be remapped).
- The Compose file binds a host path outside the worktree (`/var/run/docker.sock`, `~/.aws`): allowed, passed
  through unchanged, and listed by `spwn status` so the user knows it is shared between envs.
- A clone-mode fork: relative bind mounts (`./src:/app`) resolve against the child worktree because
  `--project-directory` is the child's worktree.
- The Compose file changes while envs run: the next `up`, `fork` or `reset` regenerates the override; running
  containers are not touched until then.
- `docker compose up` fails halfway: the env is `failed`, and `down` removes everything the project created.

## Open questions / decisions

- **Decision (2026-11-11, user):** the user asked for the Compose driver to be built while this PRD was still
  `Draft`; that request is its sign-off. Status moves to In progress with the PRD as written.
- **Decision (proposed):** unmapped published ports are dropped (`!reset`) with a one-line notice rather than
  refused, so an existing Compose file works on day one; `spwn init` (PRD 011) names every published port so the
  notice is rare.
- **Decision (proposed):** spwn, not Compose, owns ordering, readiness and restarts (FR-4, FR-6, FR-9), so a
  Compose service behaves exactly like a container service everywhere else (fork pause, MCP, doctor).
- **Open:** should named volumes that are *not* backed by a `[data.*]` entry be forked by copying them (slow,
  through a helper container), or stay per-env and start empty in a child, as proposed?
