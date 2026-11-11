# 019: Worktree fork modes and `pre_fork` / `post_fork` hooks

**Status:** Draft
**Priority:** P1
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R19
**Related:** [006](006-atomic-world-fork.md), [008](008-lifecycle-hooks.md)

## Summary

Control what happens to the working tree when a world is forked: `clone` copies it including uncommitted changes,
`branch` creates a new git worktree on a new branch, `shared` keeps the parent's worktree and forks only data. Hooks
run just before and after the fork.

## Problem / motivation

Different tasks want different code semantics: an agent trying a migration wants its uncommitted edits in the fork;
a reviewer wants a clean branch; a test-only fork may not need its own worktree at all.

## User stories

- As an **agent**, I want **my uncommitted changes in the fork** so that **the copy tests the code I'm working on**.
- As a **developer**, I want **a fork on a fresh branch** so that **I can push it as a PR**.
- As a **tech lead**, I want **a `post_fork` hook** so that **the fork rewrites its config to point at its own URL**.

## Requirements

### Functional

- **FR-1:** `spwn fork --worktree clone|branch|shared`, with the default configurable in `spwn.toml`.
- **FR-2:** `clone`: copy the worktree including untracked and modified files (respecting `.gitignore` for build artifacts, configurable).
- **FR-3:** `branch`: `git worktree add` on a new branch from the parent's HEAD; uncommitted changes are not carried.
- **FR-4:** `shared`: child reuses the parent's worktree path; only data entries, ports and URL are new.
- **FR-5:** `pre_fork` runs in the parent before the snapshot; `post_fork` runs in the child after it is ready. Both receive parent and child ids.
- **FR-6:** A failing `pre_fork` aborts the fork with no child.

### Non-functional

- **NFR-1:** `clone` of the worktree uses the same copy-on-write mechanism as data where available.

## Interface

```toml
[fork]
worktree = "branch"

[hooks]
pre_fork  = ["./scripts/flush-caches.sh"]
post_fork = ["./scripts/point-config-at-env.sh"]
```

## Acceptance criteria

- [ ] `clone` produces a child worktree containing the parent's committed, modified and untracked files at fork time.
- [ ] `branch` produces a new git worktree on a new branch at the parent's HEAD, with no uncommitted changes carried over.
- [ ] `shared` produces a child with the parent's worktree path, its own data entries, ports and URL.
- [ ] The default mode comes from `spwn.toml` and is overridden by the CLI flag and the MCP argument.
- [ ] `pre_fork` runs in the parent before data is snapshotted and `post_fork` runs in the child after ready, each with `SPWN_PARENT_ENV_ID` and `SPWN_ENV_ID` set (fixture records order and env).
- [ ] A failing `pre_fork` leaves no child: no registry entry, data, worktree or ports.
- [ ] A failing `post_fork` marks the child as failed in status but leaves it inspectable.

## Out of scope

- Merging a fork's changes back into the parent.
- Worktree sharing across machines.

## Edge cases and failure modes

- `branch` with a dirty index: refuse unless `--allow-dirty`, or document that changes are left behind.
- `shared` and `.spwn/` files: the parent's and child's context files would collide; write the child's under a distinct name or refuse `shared` for agents that need AGENT.md.
- `clone` of a very large worktree on ext4: warn about copy time.

## Open questions / decisions

- Default mode: `branch` fits git workflows; `clone` fits mid-task agent experiments. Decide with the first users.
- How `shared` mode exposes its context files.
