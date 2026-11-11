# Product Requirements

This folder defines **what** spwn should do. `CLAUDE.md` at the repo root covers **how** to build it.

## Files

| File | Purpose | Read when |
|------|---------|-----------|
| [`overview.md`](overview.md) | Summary, problem, goals and non-goals, users, key workflows, success metrics, roadmap, open decisions | Always, first |
| [`requirements.md`](requirements.md) | Requirements backlog (R1–R27 with priorities), non-functional targets, architecture, implementation recommendations | Before any feature work |
| [`strategy.md`](strategy.md) | Positioning, competitive analysis, packaging and pricing, risks, sources | Product and business decisions; not needed to implement features |
| [`features/`](features/) | One PRD per feature (`NNN-short-name.md`), each covering one or more R-IDs | When building that feature |
| [`features/_template.md`](features/_template.md) | Template for a new feature PRD. Copy it, don't edit it. | When drafting a feature |

Source: spwn PRD v0.1 (Nov 8, 2026), split into the files above. The architecture and roadmap diagrams weren't in the export; placeholders mark where they go.

## How requirements become features

`requirements.md` is the backlog: one line per requirement. Before building, a requirement (or a small group that ships together) gets a feature PRD in `features/` with user stories, interface, testable acceptance criteria and edge cases.

1. Copy `features/_template.md` to the next free number, e.g. `features/001-spwn-toml-parser.md`.
2. List the R-IDs it covers in its `Requirements:` line.
3. Add it to the index below as `Draft`. Leave it `Draft` until reviewed, then set it to `Approved` in both places.

P0 requirements are the 4-week validation release, so they come first.

## Status lifecycle

`Draft` → `Approved` → `In progress` → `Done`

`Deferred` means parked on purpose; the reason goes in the PRD.

Claude only implements feature PRDs marked `Approved` or `In progress`.

## Feature index

One PRD per requirement, numbered to match its R-ID (001 ↔ R1). Each PRD's acceptance criteria are the definition of done for that requirement.

| # | Feature | Requirements | Status | Priority |
|---|---------|--------------|--------|----------|
| [001](features/001-spwn-toml-parser.md) | `spwn.toml` parser and `spwn check` | R1 | Draft | P0 |
| [002](features/002-port-blocks-and-registry.md) | Port blocks and the registry | R2 | Draft | P0 |
| [003](features/003-process-driver.md) | Process driver | R3 | Draft | P0 |
| [004](features/004-compose-override-driver.md) | Compose override driver | R4 | Draft | P0 |
| [005](features/005-data-entries-directories-and-postgres.md) | Data entries: directories and Postgres | R5 | Draft | P0 |
| [006](features/006-atomic-world-fork.md) | Atomic world fork | R6 | Draft | P0 |
| [007](features/007-golden-snapshots-and-reset.md) | Golden snapshots and reset | R7 | Draft | P0 |
| [008](features/008-lifecycle-hooks.md) | Lifecycle hooks | R8 | Draft | P0 |
| [009](features/009-env-scoped-mcp-server.md) | Env-scoped MCP server | R9 | Draft | P0 |
| [010](features/010-agent-context-files.md) | Agent context files (`.spwn/AGENT.md`, `.spwn/env`) | R10 | Draft | P0 |
| [011](features/011-claude-code-integration.md) | Claude Code integration | R11 | Draft | P0 |
| [012](features/012-herdr-plugin.md) | Herdr plugin | R12 | Draft | P0 |
| [013](features/013-spwn-init-from-compose.md) | `spwn init` from an existing Compose file | R13 | Draft | P0 |
| [014](features/014-minimal-preview.md) | Minimal preview: port map and `*.localhost` URL | R14 | Draft | P0 |
| [015](features/015-benchmark-harness.md) | Public benchmark harness | R15 | Draft | P0 |
| [016](features/016-container-driver.md) | Container driver | R16 | Draft | P1 |
| [017](features/017-coder-devcontainer-airgapped.md) | Coder module, devcontainer feature, air-gapped install guide | R17 | Draft | P1 |
| [018](features/018-data-driver-interface.md) | Data driver interface: Layerbase, PGX, Redis, SQLite | R18 | Draft | P1 |
| [019](features/019-worktree-fork-modes.md) | Worktree fork modes and `pre_fork`/`post_fork` hooks | R19 | Draft | P1 |
| [020](features/020-app-runtime-secrets.md) | App runtime secrets | R20 | Draft | P1 |
| [021](features/021-reaper-and-limits.md) | `idle`/`ttl` reaper; `max_envs`/`max_forks` limits | R21 | Draft | P1 |
| [022](features/022-profiles-local-overrides-cursor-exec-snapshot.md) | Profiles, `spwn.local.toml`, Cursor, `env_exec`, `env_snapshot` | R22 | Draft | P1 |
| [023](features/023-team-server.md) | Team server: remote placement, warm pools, shared snapshots, audit log | R23 | Draft | P2 |
| [024](features/024-sso-quotas-and-authenticated-preview.md) | SSO, quotas and authenticated preview URLs | R24 | Draft | P2 |
| [025](features/025-more-secrets-providers.md) | More secrets providers (Doppler, Infisical, Vault) | R25 | Draft | P2 |
| [026](features/026-remote-data-drivers.md) | Remote data drivers: Neon and Xata branches | R26 | Draft | P2 |
| [027](features/027-devcontainer-import-and-tilt-recipe.md) | Import `devcontainer.json`; Tilt recipe | R27 | Draft | P2 |
