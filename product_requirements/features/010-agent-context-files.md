# 010: Agent context files (`.spwn/AGENT.md` and `.spwn/env`)

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R10
**Related:** [002](002-port-blocks-and-registry.md), [008](008-lifecycle-hooks.md), [009](009-env-scoped-mcp-server.md)

## Summary

When an env reaches `ready`, write two files into the worktree: `.spwn/env`, a sourceable file with the env's ports,
URL and paths, and `.spwn/AGENT.md`, which tells the agent what is running and when to fork or reset.

## Problem / motivation

Ports and URLs differ per env, so the agent must learn them from the env, not the repo. The success metric "agents
call `env_fork` or `env_reset` unprompted" depends on the agent reading guidance that says when to.

## User stories

- As an **agent**, I want **a file that tells me my URL and ports** so that **I run tests against my own env**.
- As an **agent**, I want **clear rules on when to fork or reset** so that **I do it without being told**.
- As a **developer**, I want **`source .spwn/env`** so that **my shell targets the env I'm looking at**.

## Requirements

### Functional

- **FR-1:** Write `.spwn/env` as `KEY=VALUE` lines: env id, every named port, URL, data entry paths, parent id.
- **FR-2:** Write `.spwn/AGENT.md`: services and their state, URL and ports, the MCP tools available, and when to call `env_fork` (before risky or destructive changes) and `env_reset` (when the env is broken or state is unknown).
- **FR-3:** Rewrite both files on `up`, `fork` and `reset`; keep content stable otherwise so diffs stay quiet.
- **FR-4:** Never write secret values into either file.

### Non-functional

- **NFR-1:** Files are written atomically (temp file and rename).
- **NFR-2:** `.spwn/` is excluded from git without editing the user's `.gitignore` (see open question).

## Interface

```bash
source .spwn/env && curl "$SPWN_URL/healthz"
cat .spwn/AGENT.md
```

## Acceptance criteria

- [ ] After `spwn up` reaches `ready`, `.spwn/env` and `.spwn/AGENT.md` exist in the worktree.
- [ ] `.spwn/env` is a valid shell-sourceable file whose values match `spwn status` (env id, ports, URL, data paths).
- [ ] `.spwn/AGENT.md` lists every service, the URL and ports, the four MCP tools, and explicit guidance on when to fork and when to reset.
- [ ] After `spwn fork`, the child's worktree has its own `.spwn/` files with the child's ports and URL, and the parent's are unchanged.
- [ ] After `spwn reset`, both files are rewritten and still correct.
- [ ] Running `up` twice without changes leaves both files byte-identical.
- [ ] Neither file contains any value from the secret store (checked against a fixture with a declared secret once R20 lands; until then, no host environment leaks).
- [ ] `.spwn/` does not appear as an untracked path in `git status` of the worktree.

## Out of scope

- Per-host context files (CLAUDE.md, .cursorrules); the host integrations (R11, R12, R22) may point at AGENT.md.

## Edge cases and failure modes

- Worktree is read-only: `up` warns and continues; MCP still works.
- `.spwn/` already tracked in git by the user: warn, don't delete.

## Open questions / decisions

- How to exclude `.spwn/` from git: `.git/info/exclude` (no user file edited) vs. asking the user to add it to `.gitignore` in `spwn init`.
- Exact AGENT.md wording; it should be short and tested with real agents during the validation release.
