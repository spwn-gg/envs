# 027: Import `devcontainer.json`; documented Tilt recipe

**Status:** Draft
**Priority:** P2
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R27
**Related:** [013](013-spwn-init-from-compose.md), [017](017-coder-devcontainer-airgapped.md)

## Summary

Extend `spwn init` to read `devcontainer.json` (its `dockerComposeFile`, `forwardPorts`, `postCreateCommand`) when
drafting `spwn.toml`, and publish a tested recipe for running Tilt per env.

## Problem / motivation

Many repos describe their dev setup in `devcontainer.json`, and Tilt users want per-env fast reload. Kubernetes and
live sync stay open; until decided, the Tilt recipe is the composition path.

## User stories

- As a **developer with a devcontainer**, I want **`spwn init` to use it** so that **ports and setup commands are pre-filled**.
- As a **Tilt user**, I want **a documented way to run Tilt inside a spwn env** so that **each agent gets its own Tilt session on its own ports**.

## Requirements

### Functional

- **FR-1:** `spwn init` reads `.devcontainer/devcontainer.json`: `dockerComposeFile` feeds `[compose]`, `forwardPorts` become named ports, `postCreateCommand` becomes a `create` hook (as a TODO).
- **FR-2:** Tilt recipe: a documented `Tiltfile` pattern that reads `SPWN_PORT_*` and the env's data paths, with a working example in the reference repo.

### Non-functional

- **NFR-1:** Import never modifies `devcontainer.json`.
- **NFR-2:** The recipe is exercised by a test or a scripted manual check before each release.

## Interface

```bash
spwn init          # detects .devcontainer/devcontainer.json alongside Compose
```

## Acceptance criteria

- [ ] In a repo with `devcontainer.json` referencing a Compose file, `spwn init` produces a `spwn.toml` whose `[compose]` points at that file and whose named ports include every `forwardPorts` entry.
- [ ] `postCreateCommand` appears as a `create` hook marked TODO.
- [ ] `devcontainer.json` is byte-identical before and after `init`.
- [ ] The Tilt recipe, followed on the reference repo, runs two envs with Tilt at the same time with no port conflict, each reloading its own services.
- [ ] The resulting `spwn.toml` passes `spwn check`.

## Out of scope

- Running the devcontainer itself; R17 covers installing spwn inside one.
- Kubernetes drivers and live sync into containers (open decision in `overview.md`).

## Edge cases and failure modes

- `devcontainer.json` with comments (JSONC): parse with a JSONC-tolerant parser.
- `forwardPorts` includes `host:port` strings: map to the port part and note the host.

## Open questions / decisions

- Whether the Tilt recipe should become a driver if Kubernetes research says yes.
