# 016: Container driver

**Status:** Draft
**Priority:** P1
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R16
**Related:** [003](003-process-driver.md), [004](004-compose-override-driver.md), [005](005-data-entries-directories-and-postgres.md)

## Summary

Run a service declared with an `image` in `spwn.toml` as a container per env, with ports mapped into the env's block,
volumes under the env's data root, and the same stages and readiness checks as the process driver.

## Problem / motivation

Many repos have no Compose file but need a database or cache. The "nothing on the host" principle means those come
from images. Split out of P0 because Compose (R4) covers most early adopters.

## User stories

- As a **developer**, I want **to declare `image = "redis:7"`** so that **each env gets its own Redis with no Compose file**.
- As an **operator**, I want **orphaned containers found by `spwn doctor`** so that **a crash never leaves containers behind**.

## Requirements

### Functional

- **FR-1:** Services with `image` run as containers named and labeled with the env id.
- **FR-2:** Container ports map to the env's port block; env vars, command and volumes come from `spwn.toml`.
- **FR-3:** Volumes are bind mounts under the env's data root so data entries can be forked.
- **FR-4:** Participates in stages, `depends_on` and readiness like the process driver.
- **FR-5:** `spwn down` removes the env's containers; `spwn doctor` removes containers whose env label has no registry entry.

### Non-functional

- **NFR-1:** No Docker-in-Docker; uses the host's runtime socket.
- **NFR-2:** Works with Docker; Podman compatibility is tested or explicitly unsupported.

## Interface

```toml
[services.cache]
image = "redis:7"
ports = ["cache:6379"]
ready = { tcp = "cache" }
```

## Acceptance criteria

- [ ] A service with `image` starts as a container with the env id label, and its declared port is reachable at the mapped host port from the env's block.
- [ ] Two envs run the same image at the same time without name, port or volume conflicts.
- [ ] Container volumes live under the env's data root and are included in a world fork.
- [ ] Stages, `depends_on` and readiness checks behave identically to the process driver fixtures.
- [ ] `spwn down` removes the env's containers and leaves other envs' containers running.
- [ ] After `kill -9` during `up`, `spwn doctor` removes containers labeled with an env id that has no registry entry.
- [ ] The driver never launches a nested Docker daemon (checked by process listing).
- [ ] Image pull failure offline is reported with the image name and nothing partial is left.

## Out of scope

- Building images from a Dockerfile (use Compose for that).
- Kubernetes drivers (open decision in `overview.md`).

## Edge cases and failure modes

- Runtime socket missing or no permission: one clear error with the socket path.
- Container exits immediately: show its log tail in the `up` failure.

## Open questions / decisions

- Talk to the runtime via the Docker API client library or shell out to the `docker` CLI? API avoids parsing; CLI avoids a dependency.
- Podman support level in v1.0.
