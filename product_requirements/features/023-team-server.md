# 023: Team server: remote placement, warm pools, shared snapshot registry, audit log

**Status:** Draft
**Priority:** P2
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R23
**Related:** [007](007-golden-snapshots-and-reset.md), [017](017-coder-devcontainer-airgapped.md), [024](024-sso-quotas-and-authenticated-preview.md)

## Summary

The commercial tier. A `[remote]` table in `spwn.toml` points the same CLI and MCP server at a self-hosted team
server that places envs on shared machines, keeps warm pools of pre-seeded envs, hosts one golden snapshot registry
for the team, and writes an audit log. The file and the agent-facing tools do not change.

## Problem / motivation

Revenue in this market exists only at the team, governance and self-hosted layer. Platform teams want shared
snapshots, warm pools and audit; the `[remote]` table is the seam between free and paid.

## User stories

- As a **platform engineer**, I want **one golden world every agent forks** so that **seeding happens once for the team**.
- As an **engineering manager**, I want **an audit log of who forked what** so that **I can answer a compliance question**.
- As a **developer**, I want **`spwn up` to work unchanged against the server** so that **I don't learn a second tool**.

## Requirements

### Functional

- **FR-1:** `[remote] url = "..."`: `up`, `fork`, `reset`, `down` and MCP tools execute on the server; the client receives ports/URL reachable from the client.
- **FR-2:** Warm pools: the server keeps N pre-provisioned envs per golden hash; `up` claims one.
- **FR-3:** Shared snapshot registry: golden snapshots pushed and pulled by hash; clients and servers reuse them.
- **FR-4:** Audit log: every `up`, `fork`, `reset`, `exec`, `down` with user, env, parent, timestamp and outcome; exportable.
- **FR-5:** Remote placement across several machines behind one server.

### Non-functional

- **NFR-1:** Self-hosted, air-gapped capable; runs inside Coder or on bare Linux.
- **NFR-2:** Thin: no SSO or quotas here (R24).
- **NFR-3:** Keep the same reliability bar: `doctor` reconciles the server's registry after a crash.

## Interface

```toml
[remote]
url = "https://spwn.internal"
```

## Acceptance criteria

- [ ] With `[remote]` set, `spwn up`, `fork`, `reset` and `down` complete against the server with the same CLI output shape as local, and the returned URL and ports are reachable from the client.
- [ ] A client with a warm pool configured for its golden hash reaches ready in a fraction of cold `up` time (target set during the pilot).
- [ ] A golden snapshot built on one machine is reused by an `up` on another through the shared registry.
- [ ] Every lifecycle operation appears in the audit log with user, env id, parent id, timestamp and outcome, and the log is exportable.
- [ ] The server runs on an air-gapped Linux host with no outbound connections.
- [ ] The MCP server, pointed at a remote env, still acts only on that env and its children.
- [ ] After a server crash, `spwn doctor` on the server reconciles its registry with no leaked envs.

## Out of scope

- SSO, quotas, authenticated preview URLs (R24).
- Hosted (vendor-run) service; this is self-hosted only.

## Edge cases and failure modes

- Server unreachable: client fails fast with the URL and does not fall back to local silently.
- Client and server versions differ: refuse with both versions.

## Open questions / decisions

- License for the server (source-available vs. Apache-2.0): open decision in `overview.md`.
- Start only after gate 1 passes; the pilot defines warm-pool and placement targets.
