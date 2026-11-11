# 011: Claude Code integration

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R11
**Related:** [009](009-env-scoped-mcp-server.md), [010](010-agent-context-files.md), [022](022-profiles-local-overrides-cursor-exec-snapshot.md)

## Summary

One command installs spwn into a Claude Code project: `WorktreeCreate` and `WorktreeRemove` hooks that bring an env up
and down with the worktree, and a `.mcp.json` entry for the MCP server.

## Problem / motivation

Claude Code isolates files via worktrees but not ports or databases. Being the best hook citizen is how spwn reaches
the 65% of coding-agent users on Claude Code, and the hook is what makes "every agent gets its own world" automatic.

## User stories

- As a **developer**, I want **a new Claude Code worktree to come with a running env** so that **the agent starts with a working stack**.
- As a **developer**, I want **removing the worktree to tear the env down** so that **nothing leaks**.

## Requirements

### Functional

- **FR-1:** `spwn install claude-code` (name to confirm) adds a `WorktreeCreate` hook that runs `spwn up` in the new worktree and a `WorktreeRemove` hook that runs `spwn down`.
- **FR-2:** Adds a `spwn` server entry to `.mcp.json`.
- **FR-3:** Install is idempotent and merges with existing hooks and servers; an uninstall command removes only what spwn added.
- **FR-4:** The hooks surface `spwn up` failures to the user through the hook's output.

### Non-functional

- **NFR-1:** The MCP server resolves its env from the worktree it is launched in, so one `.mcp.json` entry serves every worktree.
- **NFR-2:** Installing changes only `.claude/settings.json` (or the user's chosen scope) and `.mcp.json`.

## Interface

```bash
spwn install claude-code             # project scope
spwn install claude-code --user      # user scope
spwn uninstall claude-code
```

## Acceptance criteria

- [ ] After install, creating a Claude Code worktree runs `spwn up` there and the env is ready when the agent's first turn starts (or the agent is told it is still starting; see open question).
- [ ] Removing the worktree runs `spwn down`; the registry has no entry and no ports, processes, containers or data dirs remain.
- [ ] `.mcp.json` contains a `spwn` entry and Claude Code lists the four `env_*` tools in that worktree.
- [ ] Running install twice produces the same files as running it once.
- [ ] Install preserves hooks and MCP servers the user already had; uninstall removes only spwn's entries.
- [ ] A failing `spwn up` in the hook shows its error in Claude Code rather than failing silently.
- [ ] The listed hook event names match the current Claude Code hooks documentation (verified against the docs at install time of this PRD, and re-verified before release).

## Out of scope

- Cursor and other hosts (R22).
- Publishing to the Claude Code plugin listings (launch task, tracked in `overview.md`).

## Edge cases and failure modes

- Claude Code not installed or settings file malformed: say which file and stop without writing.
- `spwn.toml` missing in the repo: hook prints a one-line pointer to `spwn init` and exits 0 so the worktree still opens.
- Worktree removed while the env is mid-`up`: `down` waits for or cancels `up`, then cleans.

## Open questions / decisions

- Should `WorktreeCreate` block until `ready` or return at once and let AGENT.md report "starting"? Blocking is simpler; long `up` times argue for async.
- Exact event names and settings scope in Claude Code hooks at implementation time.
