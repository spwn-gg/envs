# Product Requirements

This folder defines **what** spwn should do. `CLAUDE.md` at the repo root covers **how** to build it.

## Files

| File | Purpose | Read when |
|------|---------|-----------|
| [`overview.md`](overview.md) | Summary, problem, goals and non-goals, users, key workflows, success metrics, roadmap, open decisions | Always, first |
| [`requirements.md`](requirements.md) | Requirements backlog (R1–R28 with priorities), non-functional targets, architecture, implementation recommendations | Before any feature work |
| [`strategy.md`](strategy.md) | Positioning, competitive analysis, packaging and pricing, risks, sources | Product and business decisions; not needed to implement features |
| [`features/`](features/) | One PRD per feature (`NNN-short-name.md`), each covering one or more R-IDs | When building that feature |
| [`features/_template.md`](features/_template.md) | Template for a new feature PRD. Copy it, don't edit it. | When drafting a feature |
| [`spec/spwn-yaml-v1.md`](spec/spwn-yaml-v1.md) | The `spwn.yaml` v1 contract: schema, lifecycle, fork strategies, MCP tools, plus the decisions that amend the draft | Before touching config parsing (R1), drivers, data or MCP |
| [`spec/proposal-compose-shape.md`](spec/proposal-compose-shape.md) | Record of the 2026-11-12 reshape of `spwn.toml` on Docker Compose's structure: mapping from the earlier shape, decisions and alternatives | When migrating code or PRDs written against the earlier shape |

Source: spwn PRD v0.1 (Nov 8, 2026), split into the files above. The architecture and roadmap diagrams weren't in the export; placeholders mark where they go. The technical design that implements these requirements is [`design/001-architecture.md`](../design/001-architecture.md).

## How requirements become features

`requirements.md` is the backlog: one line per requirement. Before building, a requirement (or a small group that ships together) gets a feature PRD in `features/` with user stories, interface, testable acceptance criteria and edge cases.

1. Copy `features/_template.md` to the next free number, e.g. `features/001-spwn-toml-parser.md`.
2. List the R-IDs it covers in its `Requirements:` line.
3. Leave it as `Draft` until reviewed, then set it to `Approved` and add it to the index below.

P0 requirements are the 4-week validation release, so they come first.

## Status lifecycle

`Draft` → `Approved` → `In progress` → `Done`

`Deferred` means parked on purpose; the reason goes in the PRD.

Claude only implements feature PRDs marked `Approved` or `In progress`.

## Feature index

| # | Feature | Requirements | Status | Priority |
|---|---------|--------------|--------|----------|
| [001](features/001-spwn-toml-parser.md) | `spwn.yaml` parser and `spwn check` | R1 | Done | P0 |
| [002](features/002-foreground-env-lifecycle.md) | Foreground env lifecycle: ports, process services, hooks | R2, R3, R8 | Done | P0 |
| [003](features/003-data-entries.md) | Data entries and copy-on-write backends | R5 | In progress | P0 |
| [004](features/004-golden-snapshots-and-reset.md) | Golden snapshots and reset | R7 | Done | P0 |
| [005](features/005-world-fork.md) | World fork | R6 | Done | P0 |
| [006](features/006-container-driver.md) | Container driver | R16 | Done | P0 |
| [007](features/007-daemon.md) | Per-user daemon and detached verbs | NFR reliability, footprint | Done | P0 |
| [008](features/008-preview-proxy.md) | Preview proxy | R14 | Done | P0 |
| [009](features/009-doctor.md) | spwn doctor | NFR reliability | Done | P0 |
| [010](features/010-compose-driver.md) | Compose driver | R4 | In progress | P0 |
| [011](features/011-spwn-init.md) | `spwn init` from a Compose file | R13 | In progress | P0 |
| [012](features/012-pg-database.md) | Postgres database entries (`pg-database`), dropped | — | Deferred | — |
| [013](features/013-env-lock.md) | Env lock: one active env at a time, parked envs resume on request | R28, R21, R9, R10, R11 | Done | P1 |
| [014](features/014-compose-shaped-schema.md) | Compose-shaped `spwn.yaml` schema: migrate parser, engine, fixtures and PRDs | R1; behaviour under R3, R5, R8, R16; schema only for R20, R22 | In progress | P0 |
| [015](features/015-mcp-env-tools.md) | Env-scoped MCP tools: `env_fork`, `env_reset`, `env_snapshot`, `env_logs`; AGENT.md lists the served set | R9 | Done | P0 |
| [016](features/016-env-file.md) | The env file: `.spwn/env` (dotenv or JSON) written at `ready`, secrets only by opt-in, removed on `down` | R10 | Done | P0 |
| [017](features/017-yaml-file-format.md) | `spwn.yaml`: the environment file in Compose-style YAML, replacing TOML | R1, R13 | Done | P0 |

<!-- Example row:
| [001](features/001-spwn-toml-parser.md) | `spwn.yaml` parser and `spwn check` | R1 | Approved | P0 |
-->
