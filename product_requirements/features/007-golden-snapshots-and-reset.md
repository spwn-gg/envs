# 007: Golden snapshots and reset

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R7
**Related:** [005](005-data-entries-directories-and-postgres.md), [006](006-atomic-world-fork.md), [008](008-lifecycle-hooks.md), [009](009-env-scoped-mcp-server.md)

## Summary

After the first provisioning, keep a golden snapshot of the seeded world keyed by a hash of its inputs. New envs start
from the snapshot instead of re-seeding, and any env can reset to its base in seconds.

## Problem / motivation

Seeding realistic data is the slow part of `up`. Workflow 5 says only the first new environment after a schema or
seed change should pay that cost. Workflow 3 and the MCP `env_reset` need a known-good base to return to.

## User stories

- As a **developer**, I want **the second env to come up in seconds** so that **starting more agents is cheap**.
- As an **agent**, I want **to reset my env after breaking the database** so that **I recover without asking a human**.
- As a **tech lead**, I want **a seed change to invalidate the snapshot automatically** so that **nobody runs against stale data**.

## Requirements

### Functional

- **FR-1:** Compute an input hash from the declared `inputs` (seed files, migrations, Compose files, images, hooks' inputs).
- **FR-2:** After `provision` succeeds for a given hash, store the data root as the golden snapshot for that hash.
- **FR-3:** `spwn up` with a matching golden snapshot clones it and skips `provision`.
- **FR-4:** `spwn reset` / `env_reset` returns the env's data entries to the golden snapshot; services are ready afterwards.
- **FR-5:** `spwn snapshot` lists snapshots with hash, size and age; a prune command or policy removes unused ones.

### Non-functional

- **NFR-1:** `spwn up` from a golden snapshot reaches `ready` in under 10 s, excluding app compile time, on the reference repo.
- **NFR-2:** Snapshot creation and clone use the same filesystem mechanisms as the world fork.

## Interface

```bash
spwn up          # provisions once per input hash, then clones
spwn reset       # data back to base; worktree untouched
spwn snapshot list
spwn snapshot prune --keep 3
```

## Acceptance criteria

- [ ] The first `spwn up` for a given input hash runs `provision` and stores a golden snapshot keyed by that hash.
- [ ] A second env with the same inputs skips `provision` and reaches `ready` in under 10 s on the reference repo (excluding compile).
- [ ] Changing any declared input (a seed file, a migration) changes the hash; the next `up` re-provisions once, and later envs reuse the new snapshot.
- [ ] `spwn reset` returns every data entry to the golden snapshot: rows inserted and files written after `up` are gone, and all services are ready afterwards.
- [ ] `env_reset` over MCP has the same effect and returns status.
- [ ] `spwn reset` does not modify the worktree.
- [ ] `spwn snapshot list` shows each snapshot's hash, size and age; `prune` removes those not referenced by any live env and never removes one that is.
- [ ] A snapshot interrupted mid-creation is not registered and is cleaned up by `spwn doctor`.

## Out of scope

- Named, user-created snapshots and `env_snapshot` (R22).
- Shared snapshot registry across machines (R23).

## Edge cases and failure modes

- Inputs reference a file that doesn't exist: `spwn check` error.
- Snapshot storage full: `up` fails before provisioning, with the storage path.
- Two envs provisioning the same new hash at once: one provisions, the other waits and clones (lock on the hash).

## Open questions / decisions

- Should reset also restore the worktree to the fork point, or only data? This PRD assumes data only.
- Default retention policy for golden snapshots.
