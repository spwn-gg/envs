# 004: Compose override driver

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R4
**Related:** [002](002-port-blocks-and-registry.md), [005](005-data-entries-directories-and-postgres.md), [013](013-spwn-init-from-compose.md)

## Summary

Run a repo's existing Compose stack once per env by reading the Compose files exactly as Docker does (via
`compose-go`), then generating a per-env project with remapped host ports and per-env volumes, without touching the
user's files.

## Problem / motivation

Teams already have a `compose.yaml` that works. Two Compose projects publishing the same host port still collide,
which is why several small tools exist just for this. Workflow 1 and goal 5 in `overview.md` say adopters keep their
Compose setup unchanged.

## User stories

- As a **tech lead**, I want **spwn to use our Compose file as-is** so that **adopting spwn changes nothing for people who don't use it**.
- As a **developer**, I want **each env to run its own Compose project** so that **containers, networks and volumes never collide across worktrees**.

## Requirements

### Functional

- **FR-1:** Load Compose files with `compose-go`, honoring the same lookup rules, `extends`, profiles, `env_file` and interpolation as `docker compose`.
- **FR-2:** Derive a per-env project name from the env id.
- **FR-3:** Remap every published host port into the env's port block; container ports are unchanged.
- **FR-4:** Swap named volumes to per-env volumes or bind mounts under the env's data root, so data entries (R5) can be forked.
- **FR-5:** Drive `up`, `down` and logs for the project; `down` removes only this env's containers, networks and volumes.

### Non-functional

- **NFR-1:** The user's Compose files are never modified (hash unchanged after any spwn command).
- **NFR-2:** No Docker-in-Docker; the host's container runtime is used.

## Interface

```toml
[compose]
files = ["compose.yaml", "compose.dev.yaml"]
```

```bash
spwn up      # docker compose -p spwn-<env> up, with overrides generated in memory or under .spwn/
spwn down    # removes this project only
```

## Acceptance criteria

- [ ] For each Compose fixture, the configuration spwn loads matches `docker compose config` output after normalization (golden-file test).
- [ ] Two envs of the same repo run their Compose stacks at the same time with distinct project names and no port conflict.
- [ ] Every published host port in the fixture is remapped into the env's block; container-side ports are identical to the original file.
- [ ] Named volumes are replaced by per-env storage under the env's data root; data written in one env is not visible in another.
- [ ] After `spwn up` and `spwn down`, the user's Compose files are byte-identical to before.
- [ ] `profiles`, `env_file`, `extends` and variable interpolation behave as in `docker compose` for the fixtures that use them.
- [ ] `spwn down` removes this env's containers, networks and volumes and leaves other envs' resources untouched.
- [ ] A missing container runtime or Compose plugin produces one clear error naming what is missing.
- [ ] Compose service readiness (healthchecks) feeds `ready`, so `spwn up` returns after containers are healthy.

## Out of scope

- Editing or rewriting the user's Compose file on disk (never).
- Running Compose inside a VM or Docker-in-Docker.
- Non-Compose containers declared directly in `spwn.toml` (R16).

## Edge cases and failure modes

- A service publishes a host port via a range or `host_ip`: remap or reject with a clear message.
- Bind mounts to absolute host paths: left as-is and reported, since they cannot be per-env.
- Compose file uses features `compose-go` rejects: surface its error with file and line.

## Open questions / decisions

- Should the generated override be written under `.spwn/` for debugging, or passed to Compose via stdin only?
- Podman Compose support in P0, or Docker only?
