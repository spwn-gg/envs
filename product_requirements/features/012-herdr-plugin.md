# 012: Herdr plugin

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R12
**Related:** [009](009-env-scoped-mcp-server.md), [011](011-claude-code-integration.md)

## Summary

A Herdr plugin that gives each pane its own spwn env and shows env health in the sidebar, so people running many
agents in Herdr get isolated worlds without leaving the tool.

## Problem / motivation

Herdr is a distribution channel for exactly the power user who runs 3–10 sessions a day, and the launch plan lists
the Herdr plugin marketplace. Moved up to P0 for that reason.

## User stories

- As a **power user**, I want **a new pane to get its own env** so that **agents in different panes never collide**.
- As a **power user**, I want **env health in the sidebar** so that **I see which pane's stack is broken without switching to it**.

## Requirements

### Functional

- **FR-1:** Opening a pane in a repo with `spwn.toml` runs `spwn up` for that pane's worktree; closing it runs `spwn down`.
- **FR-2:** The sidebar shows per-pane env state: starting, ready, degraded (a service down), failed, stopped.
- **FR-3:** The plugin drives spwn only through the CLI (and its JSON output), never a private API.
- **FR-4:** Published to the Herdr plugin marketplace with install instructions.

### Non-functional

- **NFR-1:** Health polling cost is negligible (uses `spwn status --json` on an interval or a watch mode).
- **NFR-2:** The plugin fails soft: if spwn is missing, Herdr works as before and the sidebar says so.

## Interface

```bash
spwn status --json     # consumed by the plugin
```

## Acceptance criteria

- [ ] Opening a pane in a repo with `spwn.toml` creates and starts an env for that pane's worktree; two panes have distinct ports and URLs.
- [ ] Closing a pane tears its env down with nothing left in the registry.
- [ ] The sidebar shows the env state for each pane and updates within a few seconds when a service fails or recovers.
- [ ] With spwn not installed, Herdr behaves normally and the plugin shows an install hint.
- [ ] The plugin uses only documented CLI commands and JSON output.
- [ ] The plugin is listed in the Herdr marketplace and installable from there.

## Out of scope

- Session management, terminal multiplexing or an agent UI; Herdr owns that.
- Launching agents.

## Edge cases and failure modes

- Pane opened in a repo without `spwn.toml`: no env, sidebar shows "no spwn.toml" with a pointer to `spwn init`.
- Herdr killed without closing panes: envs persist; next launch reconciles against the registry and offers cleanup.

## Open questions / decisions

- Herdr's plugin API and sidebar extension points; confirm against the Herdr repo before design.
- Should a pane reuse an env for the same worktree across restarts, or always create fresh?
