# 026: Remote data drivers: Neon and Xata branches

**Status:** Draft
**Priority:** P2
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R26
**Related:** [018](018-data-driver-interface.md), [006](006-atomic-world-fork.md)

## Summary

Data drivers that fork a Postgres entry as a Neon or Xata branch, for teams whose per-PR environments already use a
cloud database, while the rest of the world (directories, Redis, worktree) still forks locally.

## Problem / motivation

Some teams run cloud per-PR environments and keep the database in Neon or Xata. A world fork for them should branch
that database rather than run a local Postgres.

## User stories

- As a **developer on a Neon-backed app**, I want **a world fork to create a Neon branch** so that **my env's data matches how production is shaped**.

## Requirements

### Functional

- **FR-1:** `driver = "neon" | "xata"` on a `postgres` entry; fork creates a branch from the parent's branch; reset recreates it from the golden branch; teardown deletes it.
- **FR-2:** Connection strings are exposed to services like local Postgres; credentials are secrets (R20), never on disk.
- **FR-3:** The world fork remains one operation: local entries snapshot while the remote branch is created, and failure of either rolls back both.

### Non-functional

- **NFR-1:** This is the one place spwn makes network calls, and only when the user configures it; air-gapped mode is unaffected.
- **NFR-2:** Branch naming carries the env id so orphans can be found by `spwn doctor`.

## Interface

```toml
[data.db]
kind = "postgres"
driver = "neon"
project = "proj_123"
```

## Acceptance criteria

- [ ] Forking an env with a Neon-backed entry creates a Neon branch from the parent's branch and the child's services connect to it.
- [ ] The same holds for Xata.
- [ ] `reset` returns the branch to the golden state and `down` deletes the branch; no branch remains for a torn-down env.
- [ ] A failure creating the remote branch leaves no local child env, and a failure in the local snapshot deletes the just-created branch.
- [ ] Credentials for the provider never appear on disk, in `.spwn/`, or in MCP responses.
- [ ] With no remote driver configured, spwn makes no network calls (regression check from R17).
- [ ] `spwn doctor` lists remote branches tagged with env ids that no longer exist and offers to delete them.

## Out of scope

- Other remote engines; add via the same interface when asked.
- Managing the provider's project, billing or users.

## Edge cases and failure modes

- Provider API slow: fork time is dominated by the remote call; report it separately in status.
- Branch limits on the provider plan: surface the provider's error with the env name.

## Open questions / decisions

- Whether Neon's whole-backend fork (Sep 2026) changes the design: it may fork more than the database.
