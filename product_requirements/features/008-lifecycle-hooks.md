# 008: Lifecycle hooks

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R8
**Related:** [007](007-golden-snapshots-and-reset.md), [010](010-agent-context-files.md), [019](019-worktree-fork-modes.md)

## Summary

Let the repo run its own commands at `create`, `provision`, `ready` and `teardown`, with `inputs` so a hook is
skipped when nothing it depends on has changed.

## Problem / motivation

Every stack has setup that spwn can't know: migrations, seed scripts, generated certs, dependency installs. Hooks
make those part of the environment definition, and `inputs` keeps them from running on every `up`.

## User stories

- As a **tech lead**, I want **our migrate-and-seed script to run at `provision`** so that **every env starts seeded**.
- As a **developer**, I want **`npm install` skipped when the lockfile hasn't changed** so that **`up` stays fast**.

## Requirements

### Functional

- **FR-1:** Hooks `create`, `provision`, `ready`, `teardown`, each a list of commands run in order.
- **FR-2:** Hooks run in the worktree with the env's variables (ports, data paths, env id) set.
- **FR-3:** `inputs`: a list of paths whose content hash is stored after a successful run; if unchanged, the hook is skipped.
- **FR-4:** A failing `create` or `provision` hook fails `spwn up` and reports the hook, exit code and output.
- **FR-5:** `teardown` always runs on `spwn down`, even after partial failure; its failure is reported but does not block cleanup.
- **FR-6:** Each hook has a timeout.

### Non-functional

- **NFR-1:** Hooks are never run by `spwn check`.
- **NFR-2:** Hook output is captured in the env's logs.

## Interface

```toml
[hooks]
create    = ["go mod download"]
provision = ["go run ./cmd/migrate", "go run ./cmd/seed"]
ready     = ["echo ready"]
teardown  = ["./scripts/cleanup.sh"]

[hooks.inputs]
provision = ["migrations/", "seed/"]
```

## Acceptance criteria

- [ ] Each of the four hooks runs at its lifecycle point, in the worktree, with `SPWN_*` variables set (fixture hook records cwd and env).
- [ ] Commands within a hook run in order and stop at the first failure.
- [ ] A hook with `inputs` runs on the first `up`, is skipped on the next `up` when inputs are unchanged, and runs again after any input file changes.
- [ ] A failing `create` or `provision` hook makes `spwn up` exit non-zero and print the hook name, command, exit code and captured output.
- [ ] `teardown` runs on `spwn down` even when `up` had failed part-way; a failing `teardown` is reported and `down` still removes the env.
- [ ] A hook exceeding its timeout is killed (with its process group) and reported as a timeout.
- [ ] `spwn check` never executes any hook command.
- [ ] `provision` runs only when no golden snapshot matches the input hash ([007](007-golden-snapshots-and-reset.md)).

## Out of scope

- `pre_fork` / `post_fork` hooks (R19).
- Hooks that run inside containers.

## Edge cases and failure modes

- `inputs` lists a directory with thousands of files: hashing is bounded and uses mtime+size with content fallback, or documents the cost.
- Hook changes a file listed in its own `inputs`: next run detects change; document to avoid loops.
- Hook needs a tool not on the host: fails clearly; the "nothing on the host" principle says such tools belong in an image.

## Open questions / decisions

- Shell used for hook commands (`sh -c` vs. argv) and how `${SPWN_PORT_API}` interpolation works inside `spwn.toml`.
- Does `ready` run before or after `.spwn/AGENT.md` is written ([010](010-agent-context-files.md))?
