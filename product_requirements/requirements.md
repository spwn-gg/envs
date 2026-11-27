# spwn: Requirements

**Status:** Draft (PRD v0.1)  

The build backlog for spwn. Product context is in [overview.md](overview.md). Before implementing a requirement, write or find its feature PRD in [features/](features/); see [README.md](README.md).

## Requirements

P0 ships in the 4-week validation release; P1 completes v1.0; P2 is the team server and later. After the competitive analysis, P0 centers on the whole-world fork and its benchmark. The Herdr plugin moves up to P0, the Coder module moves up to P1, and secrets and SSO move down. Kubernetes stays open.

| ID | Requirement | Priority | Change from v0.1 |
| --- | --- | --- | --- |
| R1 | Parse `spwn.toml` v1; `spwn check` reports errors with file and line | P0 | — |
| R2 | Port block per env; named ports exported as env vars; registry | P0 | — |
| R3 | Process driver with `depends_on` ordering and readiness checks | P0 | Container driver split out to P1 in v0.1 (and back, R16). `stage` was replaced by `depends_on` plus the provision default in the Compose-shaped schema (2026-11-12, PRD 014) |
| R4 | Compose override driver via compose-go: per-env project, port remap, volume swap | P0 | — |
| R5 | Data entries for directories: a service's data, forked copy-on-write with the rest of the env | P0 | Database-agnostic. The Postgres-specific `pg-database` entry was dropped on 2026-11-10 (user decision): spwn assumes no particular database; services come from images or a Compose file and are provisioned per worktree |
| R6 | **Atomic world fork:** all data entries plus the worktree in one operation. On ZFS or btrfs it runs without stopping services; on APFS all services pause together briefly | P0 | New; the wedge |
| R7 | Golden snapshots keyed by input hash; reset to base | P0 | — |
| R8 | Hooks: `create`, `provision`, `ready`, `teardown`, with `inputs` skipping | P0 | — |
| R9 | Env-scoped MCP: `env_status`, `env_logs`, `env_reset`, `env_snapshot`, `env_fork`; a fork returns the new env's ports and URL | P0 | Fork semantics made explicit. `env_snapshot` moved here from R22 with PRD 015 (2026-11-27), since `snapshot` was already a verb |
| R10 | `.spwn/AGENT.md` and `.spwn/env` written at `ready`; AGENT.md says when to fork or reset | P0 | — |
| R11 | Claude Code install: `WorktreeCreate`/`WorktreeRemove` hooks and `.mcp.json` entry | P0 | — |
| R12 | Herdr plugin: an env per pane, env health in the sidebar | P0 | Moved up from P1 |
| R13 | `spwn init` drafts a `spwn.toml` from an existing Compose file | P0 | — |
| R14 | Minimal preview: port map plus one `*.localhost` URL per env | P0 | Trimmed |
| R15 | Public benchmark harness: world fork against Layerbase, PGX/PG18, workz and Coasts | P0 | New |
| R16 | Container driver | P0 | Moved down to P1 in v0.1, then back to P0 on 2026-11-08 (user; design decision 10): stateful services default to images. PRD 006 |
| R17 | Coder module, devcontainer feature, air-gapped install guide | P1 | New; moved up from team server |
| R18 | Data driver interface: Layerbase and PGX as optional drivers; Redis and SQLite entries | P1 | New |
| R19 | Worktree fork modes `clone`, `branch`, `shared`; `pre_fork`/`post_fork` hooks | P1 | — |
| R20 | App runtime secrets: one provider plus env vars; never returned over MCP | P1 | Trimmed from four providers |
| R21 | `idle` and `ttl` reaper; `max_envs` and `max_forks` limits | P1 (limits: P0) | The limits moved to P0 on 2026-11-10 (user, after the resource review): without them an agent that keeps forking adds full stacks until the machine runs out. The reaper stays P1 |
| R22 | Cursor integration and `env_exec` | P1 | Profiles and `spwn.local.toml` shipped in P0 with PRD 014; `env_snapshot` moved to R9 with PRD 015 |
| R23 | Team server: remote placement, warm pools, shared snapshot registry, audit log | P2 | SSO and quotas split out |
| R24 | SSO, quotas and authenticated preview URLs, only when a pilot requires them | P2 | Coder already covers SSO |
| R25 | More secrets providers (Doppler, Infisical, Vault) | P2 | Moved down |
| R26 | Remote data drivers: Neon or Xata branches for teams with cloud per-PR environments | P2 | New |
| R27 | Import `devcontainer.json`; documented Tilt recipe | P2 | — |
| R28 | Env lock: `[limits] active` caps running envs per repo; `env_lock`/`env_unlock` park and resume envs with data, ports and URL kept | P1 | New on 2026-11-11 (user): two worktrees cost two stacks of memory; only stopping services with data kept gives it back. PRD 013 |

## Non-functional requirements

The targets below are goals to benchmark against during the validation release, not measured results. The reference repo is the Go API, worker, Postgres and Redis example in the spec.

| Area | Target |
| --- | --- |
| World fork speed | 4 forks of a world (2 GB Postgres, Redis and an uploads directory), mid-run, in under 2 s total on ZFS or btrfs. On APFS, measure and publish the pause. |
| Competitive bar | A world fork beats stitching together Layerbase or PGX/PG18 for the DB plus manual copies of the rest, on both time and steps. |
| `spwn up` time | Under 10 s to `ready` from a built golden snapshot with dependencies cached, excluding app compile time. |
| Footprint | spwn's own overhead under 50 MB of memory; no VM or Docker-in-Docker; zero per-env processes beyond the declared services. |
| Reliability | `up` is idempotent. After a crash or `kill -9`, `spwn doctor` reconciles the registry with no leaked ports, containers or data dirs. |
| Security | App runtime secrets are never written to disk or returned over MCP by default. MCP acts only on its own env and that env's children. The proxy binds 127.0.0.1 only. |
| Portability | One static binary for macOS (APFS) and Linux (ext4 with copy fallback, XFS, btrfs, ZFS). Runs inside a Coder workspace, a devcontainer or an air-gapped host with no network calls. |
| Compatibility | Reads Compose files exactly as `docker compose` does; never edits them. |
| Telemetry | Opt-in only. Anonymous counts of `up`, forks, resets and MCP tool calls, enough to measure the validation metrics. |

## Architecture

spwn is one binary with two front doors: the CLI that hosts call and the MCP server the agent calls. Both drive the same engine, which reads `spwn.toml`. The drivers do the work, and the team server attaches later through `[remote]` without changing the file.

> _Diagram not included in this export: spwn architecture · hosts, binary, runtime. Add it here when available._

The dashed parts ship after v1. Everything inside the binary runs on 127.0.0.1 with no daemon beyond the shared proxy and registry.

## Implementation recommendations

Build the world fork and reuse everything else. The competitive analysis says DB forking, ports, Compose isolation and MCP are already solved; spwn's engineering time should go into forking several services and files together, consistently, while they run.

1. **Fork data, not databases.** spwn forks the directories services keep their data in, whatever the service is, so it needs no database-specific engine. (Revised 2026-11-10: the earlier plan to fork Postgres databases with Postgres 18 `file_copy_method = clone` was dropped, because spwn assumes no particular database.)
2. **One data root per env.** Put every data entry and the worktree for an env under a single ZFS dataset or btrfs subvolume, so one atomic snapshot captures the whole world mid-run. On APFS, pause all services together, clone, then resume, and publish how long the pause takes.
3. **Stay host-side and VM-free.** Agents run on the host and services run as processes or Compose containers. Make spwn itself runnable inside a Coder workspace, a devcontainer or a Docker Sandbox, so platforms become places spwn runs, not rivals.
4. **Make fork semantics env-scoped.** `env_fork` returns a complete new world: env id, worktree path, ports and URL. AGENT.md tells the agent when to fork or reset, and opt-in telemetry measures whether agents do it unprompted.
5. **Distribution first.** The Claude Code hook and the Herdr plugin ship in P0. A Coder module, a devcontainer feature and an air-gapped install guide ship in P1, because that is how the regulated buyer will first run spwn.
6. **Benchmark harness as a public repo.** One world (2 GB Postgres, Redis, uploads directory) at 1, 4 and 8 forks, mid-run, against Layerbase, PGX/PG18, workz and Coasts, on a Mac and a Linux box. Publish the raw numbers either way.
7. **Keep the team server thin.** Warm pools, a shared snapshot registry and an audit log. Coder already gives regulated buyers SSO and quotas, so add those only when a pilot asks.
8. **Watch list before every gate.** Docker Sandboxes release notes, the Claude Code changelog and the workz repo.
