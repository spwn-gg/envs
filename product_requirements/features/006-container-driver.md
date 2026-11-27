# 006: Container driver

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08
**Requirements:** R16 (container driver; pulled into P0 by the user on 2026-11-08)
**Related:** [spec](../spec/spwn-yaml-v1.md) "Services", "Driver-specific keys", "Hook keys"; [design §0, §5, §11
milestone 3](../../design/001-architecture.md); builds on [002](002-foreground-env-lifecycle.md),
[003](003-data-entries.md), [005](005-world-fork.md)

## Summary

Run `image = "..."` services as containers, with their data entries bind-mounted from the env's data root so forks,
snapshots and resets keep working by filesystem clone. Every interaction with a containerized service (readiness
commands, Postgres checkpoints, `in = "<service>"` hooks) happens inside its container, so a customer needs nothing
on the host but spwn, git and a container runtime (design §0).

## Problem / motivation

The user's principle (2026-11-08): nothing on the host that doesn't need to be. Today a spec with Postgres needs
Postgres, `psql` and `pg_isready` installed on the host; `up` refuses `image` services (002 FR-22). The spec's own
reference example runs Postgres and Redis as images. The benchmark world and the Postgres consistency test also
need real databases, and should get them from images.

## User stories

- As a **developer**, I want `image = "postgres:17"` to give each env its own Postgres without installing Postgres.
- As an **agent**, I want to fork an env whose database runs in a container, and get a consistent copy.
- As a **tech lead**, I want readiness checks and migration hooks that need database tools to run inside the
  database's container, so teammates install nothing extra.

## Requirements

### Functional

**Running containers**

- **FR-1: Start.** An `image` service starts with `docker run -d` (through the `drivers.Runtime` wrapper around the
  `docker` CLI; Podman's docker-compatible CLI also works). The container is named
  `spwn-<project>-<env slug>-<service>`, labelled `spwn.env=<env id>`, `spwn.service=<name>`, `spwn.project=<name>`,
  and joined to a per-env network `spwn-<env slug>` with the service name as its alias. `command` overrides the
  image's command.
- **FR-2: Ports.** Each `ports = { <container port> = "<named port>" }` mapping publishes
  `127.0.0.1:<host port>:<container port>`. Nothing binds beyond 127.0.0.1.
- **FR-3: Data.** A data entry owned by the service is bind-mounted from its host path (003) at its `mount`. An
  entry with no `mount` on a container service is an error at `spwn check`. `volumes` entries pass through; a named
  volume in `volumes` gets a warning that it cannot be forked.
- **FR-4: Environment.** The container gets the service's `env`, the `[env_file]` vars and the spwn variables
  (002 FR-14), rendered for the container (FR-9). It does not inherit the caller's environment: the host's PATH
  means nothing inside an image.
- **FR-5: Secrets.** For the secrets a service lists, the values reach the container as `docker run -e NAME` with the
  value set only in the `docker` CLI's own environment, so they never appear in a process list, a file, or a log.
- **FR-6: Limits.** `cpus` and `memory` map to `--cpus` and `--memory`; `limits` caps stay R21.
- **FR-7: Images.** A missing image is pulled during `up` with progress on stderr. `up` never pulls an image it
  already has (no network call when everything is present).
- **FR-8: Logs.** Container output is read through the runtime (`docker logs`) for `spwn logs`, the `log`
  readiness check, and failure tails. spwn runs no log-forwarding process.

**Templates from the consumer's point of view**

- **FR-9:** A template rendered for something that runs inside a container sees the env from inside the env's
  network: `{{ ports.<name> }}` is the container port when the named port is mapped by a container service, and
  `{{ services.<name>.host }}` is the service's alias for container services. Rendered for the host (process
  services, host hooks, `env_file`), the same names give `127.0.0.1` and the host port, as today.
  `{{ data.<name>.path }}` inside a container is the entry's `mount`.

**Inside the container**

- **FR-10: Readiness.** For a container service, `ready.cmd` runs inside its container (`docker exec`), rendered per
  FR-9; `tcp` and `http` checks dial the published host port from the host; `log` reads `docker logs`.
- **FR-11: `in` hooks.** A hook with `in = "<service>"` runs inside that service's container with `docker exec`,
  rendered per FR-9; the service must be running at that hook point (`spwn check` rejects `in` on a `create` hook,
  which runs before services start).
- **FR-12: Checkpoint.** Before a fork or save of a Postgres entry owned by a container service, spwn runs
  `psql -U <user> -c CHECKPOINT` inside the container (user from `POSTGRES_USER`, default `postgres`). A
  process-owned Postgres keeps the host `psql` that ships with it. Failure is a warning, as in 005 FR-4.

**Lifecycle, fork and teardown**

- **FR-13: Stop.** Stopping a container service runs `docker stop -t <stop_timeout>` then removes the container;
  its data stays in the bind mount, so the next `up` recreates the container with the same data. `down` also removes
  the env's network.
- **FR-14: Supervision.** The owner watches each container; `restart = "on-failure"` restarts a container that
  exits non-zero, up to 3 times, then the env is `degraded`, as for processes (002 FR-10).
- **FR-15: Fork pause.** `quiesce = "pause"` on a container-owned entry runs the checkpoint (FR-12), `sync` inside
  the container, `docker pause`, a host `sync`, the clone, and `docker unpause`. Every path out of the pause
  unpauses, as in 005 NFR-2. A child's containers start on the child's own network with its own ports and mounts.
- **FR-16: Reconciliation hooks.** `down` finds containers by the `spwn.env` label, not only by recorded ids, so a
  container left by a crashed `up` is still removed.
- **FR-17: No runtime.** A spec with an `image` service on a machine with no reachable container runtime fails `up`
  before allocating anything, naming the runtime it looked for.

**Images only for the bench world and our tests**

- **FR-18:** `testdata/bench-world` runs Postgres and Redis from images and serves uploads from an image;
  `bench.sh` needs only `spwn` and the container runtime.
- **FR-19:** `testdata/ci/` provides the test runner image and script that run the `integration_pg` and
  `integration_btrfs` suites in a container; nothing is installed on the developer's host.

### Non-functional

- **NFR-1:** Container `up` overhead beyond image start-up stays under 1 s per service (create, network, ready).
- **NFR-2:** A fork of a container-owned 2 GB Postgres on APFS reports `pause_ms`; measured and published with the
  runtime named (Docker Desktop, OrbStack), as the benchmark NFR asks.
- **NFR-3:** No dependency on the Docker Engine API or SDK; the `docker` CLI only (design §5).
- **NFR-4:** Unit tests run without Docker: a fake `Runtime` asserts argv against golden files.

## Interface

```yaml
services:
  postgres:
    image: postgres:17
    ports: ["pg:5432/tcp"]
    environment: { POSTGRES_PASSWORD: dev, POSTGRES_DB: orders }
    volumes: ["pgdata:/var/lib/postgresql/data"]
    healthcheck:
      cmd: pg_isready -U postgres -p {{ ports.pg }}    # runs inside the container: port 5432

volumes:
  pgdata:
    url: "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"   # host side: the host port
```

## Acceptance criteria

Verified on 2026-11-08. Unit tests use a fake runtime (`internal/drivers/drivertest`), so no unit test touches real
infrastructure; the real-Docker items ran with `-tags integration_docker` on Docker Desktop (engine 29.9.2) after
its engine was restarted.

- [x] With a fake `Runtime`, `up` of the spec's full example (minus Compose) issues the expected `docker network
      create`, `docker run` (name, labels, network alias, `127.0.0.1` publishes, bind mounts, `--env-file`) and
      `docker exec` readiness calls. (`engine.TestContainerUp`, `container.TestStartRunsWithoutValuesInArgv`; the
      expected argv are asserted in the tests rather than kept as golden files)
- [x] Secret values never appear in the argv the fake `Runtime` records, nor in any file under `.spwn/`.
      (`engine.TestContainerUp`, `container.TestStartRunsWithoutValuesInArgv`)
- [x] Templates render per FR-9: the same `{{ ports.pg }}` gives 5432 inside the Postgres container's readiness
      command and the host port in `env_file`. (`engine.TestContainerUp`: `pg_isready ... -p 5432` runs inside, and
      `PGPORT` is 5432 in the container and the host port on the host)
- [x] `spwn check` rejects a container service's data entry without `mount` and an `in` hook at `create`.
      (`config.TestDiagnostics`: "container data without mount", "hook in at create")
- [x] Real Docker (`-tags integration_docker`): `up` of a Postgres-and-Redis spec brings both up with no Postgres or
      Redis tools on the host's PATH; `status` shows them ready; `down` removes containers, network and data.
      (`engine.TestDockerPostgresRedis` on Docker Desktop 4.66, engine 29.9.2; this Mac has no Postgres or Redis
      tools installed. Up to ready in under 3 s with images present.)
- [x] Real Docker: a fork during a write load gives a child whose Postgres recovers and holds a gap-free prefix of
      the parent's rows (the consistency proof, now images-only), and `pause_ms` is reported.
      (`engine.TestDockerForkConsistency`, run four times: pauses of 144, 156, 170 ms; `amcheck` passes in the
      child. The checkpoint, sync, pause, unpause order is also checked against the fake by
      `engine.TestContainerForkPausesAndCheckpointsInside`.)
- [x] Real Docker: `kill -9` of `spwn up`, then `spwn down`, removes every container with the env's label.
      (`cmd/spwn TestDockerKill9ThenDown`, which also checks the network is gone;
      `engine.TestContainerLeftoverRemovedByLabel` against the fake.)
- [x] Real Docker: a container exiting non-zero is restarted 3 times, then the env is `degraded`.
      (`engine.TestDockerRestartThenDegraded`; `engine.TestContainerRestartThenDegraded` against the fake.)
- [x] `up` with an `image` service and no reachable runtime fails before allocating ports, naming the runtime.
      (`engine.TestContainerNoRuntimeRefusedBeforeAllocation`)
- [x] `testdata/bench-world` passes `spwn check`, uses images for every stateful service, and `bench.sh` forks it 4
      times on this Mac with only spwn and Docker installed, printing each `pause_ms`. (Run 2026-11-08; results in
      PRD 005.)
- [x] `testdata/ci/run.sh` runs `go test -tags integration_pg,integration_btrfs ./...` in the test runner image and
      the Postgres and btrfs suites pass there. (All 18 packages pass with `-race`; the btrfs, reflink and Postgres
      tests ran, not skipped.)

## Out of scope

- Compose services (R4) and `spwn init` (R13): milestone 5.
- `pg-database` entries and the PG18 `template` strategy: dropped on 2026-11-10.
- Container image builds (`build =`): not in the spec.
- Kubernetes (open research decision in the overview).

## Edge cases and failure modes

- Docker Desktop bind mounts and file ownership: the official Postgres image runs as uid 999 and chowns its data
  directory. On macOS file sharing this works with VirtioFS; if a runtime refuses, `up` fails at that service with
  the runtime's error and a hint, rather than retrying.
- A paused container blocks clients for `pause_ms`; a client's statement timeout shorter than the pause fails
  that statement, not the fork.
- Image pull fails (offline): `up` fails naming the image; an air-gapped host must preload images.
- Port already published by a foreign container: the bind test in allocation (002 FR-5) catches it first.
- The runtime restarts (Docker Desktop update) under a running env: containers vanish; the owner sees them exit and
  applies the restart policy.

## Open questions / decisions

- **2026-11-12:** the schema moved to the Compose shape with [PRD 014](014-compose-shaped-schema.md); keys below are the
  earlier names (`ready` → `healthcheck`, `env` → `environment`, `data` + `mount` → `volumes = ["name:/path"]`,
  the boolean `secrets` → a `secrets` list, `in` hooks → `[[services.<name>.post_start]]` and `pre_stop`). Decision 2 of
  the reshape reverses FR-4: a container no longer receives `[env_file]`, only its own `environment`, its ports,
  the automatic variables and its listed secrets.

- **Decision (approved 2026-11-08):** templates render from the consumer's point of view (FR-9). This amends the spec, whose
  full example runs `pg_isready -h 127.0.0.1 -p {{ ports.pg }}` on the host and would need host Postgres tools.
- **Decision (approved 2026-11-08):** readiness `cmd` checks and `in` hooks of container services run inside the container
  (FR-10, FR-11), and Postgres checkpoints for container-owned entries too (FR-12).
- **Decision (approved 2026-11-08):** secrets reach containers through the `docker` CLI's environment (`-e NAME`), never argv
  or an env file (FR-5).
- **Decision (approved 2026-11-08):** containers are removed when an env stops; data persists in bind mounts (FR-13), so
  there is no container state to reconcile beyond labels.
- **Open:** should spwn also accept a runtime other than `docker` by name (`runtime: { cli: podman }` in user
  config), or rely on Podman's `docker` shim? The shim is proposed for v1.
- **Decision (2026-11-08, implementation):** container environments, including secrets, reach the CLI on stdin as
  an env file (`--env-file /dev/stdin`), not through the CLI's own environment as FR-5 first said. Passing them as
  the CLI's environment would let a service variable named `PATH` or `DOCKER_HOST` break the CLI itself. The effect
  FR-5 asks for is the same: no value in argv, in a file, or in a log. Values containing newlines are refused,
  because env files cannot carry them. Whether the runtime accepts `/dev/stdin` here is verified by the first
  real-Docker run.
- **Decision (2026-11-08):** named-port variables (`PGPORT`, `SPWN_PORT_PG`) are also rendered from the consumer's
  point of view. The Postgres server reads `PGPORT` as its default port, so passing it the host port inside the
  container would make it listen on the wrong port.
- **Decision (2026-11-08):** `in` hooks run through the container driver from Go (a hook runner `Exec` function),
  not as a `docker exec` shell command, so they share the env-file path above and keep inputs hashing, timeouts
  and `on_fail`.
- **Open:** golden-snapshot `steps` run on the host, so a seeding step that needs `createdb` or `pgbench` would need
  host tools. The bench world seeds through `provision` hooks with `in = "postgres"` instead, whose skip-hashes
  travel with the snapshot. Should `snapshots.<name>` gain an `in` for its steps?
- **Open (Linux):** with rootful Docker on Linux, files a container writes in a bind mount belong to the
  container's user (Postgres: uid 999, mode 0700). spwn's per-file clones (reflink, copy) need to read them; ZFS
  and btrfs snapshots do not. Likely answer: run data-owning containers as the invoking user (`--user`), which the
  official Postgres image supports. Verify on Linux before choosing.
- **Decision (2026-11-08, first real-Docker run):** Postgres readiness must check over TCP
  (`pg_isready -h 127.0.0.1`), as the spec's own example does. On first start the official image runs a temporary
  server on the Unix socket only, and a socket check passes against it moments before it restarts; a migration
  hook then fails to connect. The bench world and tests use the TCP form.
- **Confirmed (2026-11-08):** Docker accepts `--env-file /dev/stdin` for `run` and `exec`, and the official
  Postgres image initializes on a bind mount through Docker Desktop's file sharing on macOS (both were open risks).
- **Decision (2026-11-08, first Linux run):** a process group whose members are all zombies counts as gone. The
  test runner, like many devcontainers and Coder workspaces, has no init to reap orphans, so a killed service's
  children lingered as zombies and every stop waited out its timeout and then failed. `osproc.GroupAlive` and
  `PidAlive` now ask the kernel for member states (`/proc` on Linux, `kern.proc.pgrp` on macOS); a plain signal
  check cannot tell a zombie from a live process. The runner deliberately runs without `--init`, so it keeps
  proving spwn works in such containers.
- **Decision (2026-11-10, resource review):** each env network gets a /24 from a pool spwn owns (user config
  `network_pool`, default `172.28.0.0/14`, room for 1,024 envs) instead of Docker's default allocation, which hands
  out /16 and /20 networks and runs out after about 30. Subnets Docker already uses are skipped and an overlap
  reported by Docker moves on to the next; an exhausted pool fails with a message pointing at `spwn doctor` and the
  setting. Tested against the fake runtime (`TestEnsureNetworkSubnetFromPool`); not yet against real Docker.
- **Decision (2026-11-10, resource review):** containers run with `--log-driver local` (3 files of 10 MB), because
  Docker's default json-file log grows without bound. `docker logs`, which `spwn logs` reads, works the same.
  Podman's docker-compatible CLI has no `local` driver; Podman is not tested in P0.
