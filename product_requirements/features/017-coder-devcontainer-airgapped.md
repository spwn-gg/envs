# 017: Coder module, devcontainer feature and air-gapped install guide

**Status:** Draft
**Priority:** P1
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R17
**Related:** [011](011-claude-code-integration.md), [023](023-team-server.md)

## Summary

Make spwn runnable where regulated teams already work: a Coder Terraform module, a devcontainer feature, and a
documented air-gapped install that pulls nothing from the network.

## Problem / motivation

Regulated buyers already own Coder or Okteto and cannot send code or data to hosted sandboxes. This is how design
partner zero first runs spwn inside its boundary.

## User stories

- As a **platform engineer**, I want **a Coder module that installs spwn in every workspace** so that **agents in Coder get forkable worlds**.
- As a **developer in a devcontainer**, I want **a feature that adds spwn** so that **my container setup stays declarative**.
- As a **security lead**, I want **an install that makes zero network calls** so that **spwn passes our air-gap review**.

## Requirements

### Functional

- **FR-1:** Coder module: installs the spwn binary, optionally runs `spwn up` on workspace start, exposes the env URL as a Coder app.
- **FR-2:** devcontainer feature: installs a pinned spwn version; works with `postCreateCommand` running `spwn up`.
- **FR-3:** Air-gapped guide: install from a tarball (binary plus checksums) and pre-pulled images; a documented list of every external resource spwn or the reference repo needs.
- **FR-4:** spwn makes no network calls of its own in any mode (telemetry is opt-in and off by default).

### Non-functional

- **NFR-1:** The module and feature pin versions and verify checksums.
- **NFR-2:** The guide is tested, not just written.

## Interface

```hcl
module "spwn" { source = "registry.coder.com/.../spwn" version = "x.y.z" }
```

```json
{ "features": { "ghcr.io/<org>/spwn:1": {} } }
```

## Acceptance criteria

- [ ] A Coder workspace created from a template using the module has `spwn` on PATH at the pinned version, and `spwn up` on the reference repo reaches ready inside the workspace.
- [ ] The env URL is reachable through Coder's app proxy from the user's browser.
- [ ] A devcontainer that includes the feature has `spwn` installed, and `spwn up` works inside it against the host's runtime.
- [ ] Following the air-gapped guide on a host with networking disabled, spwn installs and the reference repo reaches ready using pre-pulled images.
- [ ] With network monitoring on an air-gapped host, spwn opens no outbound connection during `up`, `fork`, `reset`, `down` and MCP use.
- [ ] The guide lists every external resource (binary, images, Go toolchain if compiling) with checksums.

## Out of scope

- Coder marketplace listing or partnership terms (open decision in `overview.md`).
- The team server itself (R23).

## Edge cases and failure modes

- Coder workspace without a container runtime: module documents the requirement and `spwn doctor` says what is missing.
- devcontainer running rootless: document permissions needed for bind mounts.

## Open questions / decisions

- Ship the Coder module officially (needs Coder) or unofficially first? Open decision in `overview.md`.
- Where the devcontainer feature is published (GHCR under which org).
