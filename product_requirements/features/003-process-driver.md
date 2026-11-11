# 003: Process driver

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R3
**Related:** [002](002-port-blocks-and-registry.md), [008](008-lifecycle-hooks.md), [016](016-container-driver.md)

## Summary

Run services declared with a command as host processes, in stages, honoring `depends_on` and readiness checks, so
`spwn up` ends with a stack that is actually ready, not merely started.

## Problem / motivation

Most repos have at least one service that is a plain command (the app under development, a worker). The engine
needs a driver for those before containers (R16) and Compose (R4) cover the rest.

## User stories

- As a **developer**, I want **the API to start only after the database is accepting connections** so that **startup is deterministic**.
- As an **agent**, I want **`spwn up` to fail fast with the failing service's logs** so that **I can fix the cause instead of waiting**.

## Requirements

### Functional

- **FR-1:** Start each command-based service as a child process with the env's port vars, data paths and working directory set.
- **FR-2:** Stages: no service in stage N starts until every service in stage N-1 is ready.
- **FR-3:** `depends_on`: a service starts only after all its dependencies pass their readiness checks.
- **FR-4:** Readiness checks (kinds to confirm): TCP port open, HTTP endpoint returns 2xx, command exits 0; each with a timeout.
- **FR-5:** Capture stdout/stderr per service for `spwn logs` and `env_logs`.
- **FR-6:** `spwn down` stops every process of the env: SIGTERM, then SIGKILL after a grace period.

### Non-functional

- **NFR-1:** No supervisor process per env beyond the declared services (footprint target in `requirements.md`).
- **NFR-2:** Processes are tracked so that `spwn doctor` can find and stop orphans after a crash.

## Interface

```toml
[services.api]
command = "go run ./cmd/api"
stage = 2
depends_on = ["db"]
ready = { http = "http://127.0.0.1:${SPWN_PORT_API}/healthz", timeout = "30s" }
```

```bash
spwn up                 # starts stages in order, waits for readiness
spwn logs api --tail 100
spwn down
```

## Acceptance criteria

- [ ] A command service starts with `SPWN_PORT_*`, `SPWN_ENV_ID` and data path vars set, and its working directory is the worktree.
- [ ] With two stages, no stage-2 process is spawned before all stage-1 services are ready (verified with a fixture that records start order).
- [ ] A service with `depends_on` is not spawned until its dependencies' readiness checks pass.
- [ ] Each readiness check kind (TCP, HTTP, command) passes for a healthy fixture and fails for an unhealthy one.
- [ ] A readiness timeout fails `spwn up` with a non-zero exit, the service name, and the last lines of its logs.
- [ ] `spwn down` leaves no process from the env running, including grandchildren spawned by the service (process group kill).
- [ ] Per-service logs are retrievable after the service exits.
- [ ] A service that exits unexpectedly is shown as failed in `spwn status` / `env_status`.
- [ ] After `kill -9` of `spwn up`, `spwn doctor` finds and stops the env's orphaned processes.
- [ ] The engine itself adds no long-lived process per env (checked by listing processes after `up`).

## Out of scope

- Container-based services (R16) and Compose services (R4).
- Automatic restart of crashed services.

## Edge cases and failure modes

- Command not found: report the command and PATH used.
- Service writes nothing and never becomes ready: timeout message includes the check that was attempted.
- Two services declare the same stage and depend on each other: rejected by `spwn check` (cycle).

## Open questions / decisions

- Which readiness check kinds does the v1 spec define? This PRD assumes TCP, HTTP and command.
- Does a process with no readiness check count as ready immediately or after a short settle time?
- Process tracking after the CLI exits: PID files plus process group, or a cgroup/launchd-free alternative that stays single-binary.
