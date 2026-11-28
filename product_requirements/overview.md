# spwn: Product Overview

**Status:** Draft (PRD v0.1)  
Nov 8, 2026 · @Mark

spwn lets a coding agent fork its whole running world (services, databases, files and the ports and URL bound to them) in seconds, mid-task, and reset it when it breaks something. The world is defined in the repo and driven by the agent over MCP. v1 is an open-source CLI and MCP server that plugs into Claude Code, Herdr and Cursor; the paid tier is a state-forking add-on for Coder or Okteto workspaces and air-gapped Linux hosts.

Part of the spwn PRD v0.1. Build requirements live in [requirements.md](requirements.md); market and business context in [strategy.md](strategy.md).

## Problem

Git worktrees isolate code, not runtime. Five agents on five branches still share one machine's ports, one local database, one Docker daemon and one set of secrets. They collide, and each agent blames its own code.

Three failures recur in almost every 2025–2026 write-up on parallel agents:

- **Ports.** Every dev server wants 3000, 5432 or 8080. One practitioner running 5–10 parallel sessions a day notes there is no standard way to allocate ports across agent environments.
- **Shared databases.** Upsun's guide states worktrees share the same local database, Docker daemon and cache directories, so two agents changing state at once create race conditions. Matrix OS describes one agent resetting the test DB while another asserts against it.
- **Compose collisions.** Two Compose projects that publish the same host port still collide, which is why several small 2026 tools (worktree-compose, Docktree, workz, isola) exist.

The gap has been named outright: a resource orchestrator that, on agent spawn, creates a worktree, allocates ports, provisions a database, writes a `.env` and launches the agent. Existing fixes cover pieces: per-worktree port and Compose tools, local database forks for one engine at a time, or cloud sandboxes. None forks the whole running environment as one unit.

Most evidence is vendor content marketing. It proves the pain is widely discussed, not that people will pay to fix it; the validation plan below tests that.

## Goals and non-goals

**v1 goals**

1. An agent can fork its whole running world (every stateful service, the working tree, ports and URL) as one operation, mid-task, and reset it to a known state.
2. Any repo with a committed `spwn.yaml` can run N isolated copies of its stack on one machine, starting from a seeded golden snapshot rather than a fresh seed.
3. Agents drive their own env over MCP and read a context file that tells them when to fork or reset.
4. spwn plugs into existing hosts (Claude Code hooks, Herdr, Cursor) and existing team platforms (Coder, Okteto) instead of replacing them.
5. Teams already using Compose or Tilt adopt spwn without rewriting their setup.

**Non-goals for v1**

- Session management, terminal multiplexing or an agent UI. Herdr and Claude Code own that layer.
- Running the agent. spwn never launches or supervises Claude, Codex or any other agent.
- Hosted cloud sandboxes. E2B, Daytona, Modal and Morph are well funded there.
- Kubernetes drivers and live file sync into containers. Not a non-goal yet: open pending tech research (see Open decisions). Until decided, compose with Tilt.
- Windows outside WSL.
- Production or CI environments. spwn is for development and agent work.

Also out of scope, based on the competitive analysis: building our own database-branching engine (use Postgres 18 clone and existing tools as drivers), a full dev-environment platform competing with Coder, and a paid tier for individual developers.

## Users and buyers

Individual developers adopt spwn for free; engineering managers and platform teams at orgs running many agents pay for the team server.

| Persona | Situation | What they need from spwn | Pays? |
| --- | --- | --- | --- |
| Power user | Runs 3–10 agent sessions a day on a laptop or home server | Parallel envs that just work; fast forks; agent can reset its own DB | No; every local tool is free, so there's no individual paid tier |
| Tech lead | Wants the team's agents to test against real services | A committed `spwn.yaml` everyone shares; Compose and Tilt reuse | Influences |
| Platform team / EM | Already maintains per-PR preview envs; agent usage growing fast | Shared golden snapshots, warm pools, quotas, audit, one server for the team | Yes |
| Regulated org | Code and data cannot go to E2B, Daytona or Neon | Self-hosted, air-gapped install; secrets brokering; SSO | Hypothesis: highest willingness to pay, as an add-on to Coder or Okteto. Unvalidated |

Design partner zero is Mark's own org: Go services, an existing AWS per-PR preview system, and a regulated (FedRAMP/IL5) boundary.

## Key workflows

Six workflows define v1. Each states what the user needs and how we'll know it works; how spwn delivers it belongs in the spec.

1. **Adopt in an existing repo.** A tech lead wants the team's current local setup to work for parallel agents without rewriting it. *Done when: a repo that already runs locally supports parallel environments within 15 minutes, with its existing files unchanged.*
2. **Every agent gets its own world.** A developer starts several agents on separate branches and wants each one to run and test the full app without stepping on the others or on the developer's own copy. *Done when: 4 agents run the full test suite at the same time on one laptop, with no collisions and no manual setup.*
3. **Experiment safely on a copy.** An agent wants to try something risky against realistic data, such as a destructive migration, without losing the state it has built up. *Done when: the copy is ready in seconds with the same data, and nothing done to it affects the original.*
4. **Review what the agent built.** A developer wants to click through an agent's running work, with the agent's data, before merging. *Done when: every environment opens in a browser with no DNS, hosts-file or port lookup.*
5. **Realistic data stays current.** A team wants every new environment to start with up-to-date, realistic data without each one paying the full seeding cost. *Done when: after a schema or seed change, only the first new environment waits for seeding.*
6. **Nothing leaks.** A developer wants environments to clean up after themselves when work ends or is abandoned. *Done when: a week of heavy agent use leaves no orphaned containers, ports or data on the machine.*

## Success metrics

The validation release passes if, 4 weeks after launch, real repos commit a `spwn.yaml`, at least one team commits money, agents fork or reset on their own, and the world-fork benchmark beats DB-only tools. Stars alone are a fail.

| Metric | Pass | Fail signal |
| --- | --- | --- |
| External repos with a committed `spwn.yaml` | ≥ 10 | Stars without configs |
| Team demand | ≥ 3 teams with a named budget owner and ≥ 1 signed LOI | Interest without a budget owner |
| Agents calling `env_fork` or `env_reset` unprompted (opt-in telemetry) | Seen in some sessions | Users rely on port allocation only |
| Design partner zero | One real repo running agents on spwn envs inside its boundary | Can't get inside the regulated boundary |
| World-fork benchmark | Beats Layerbase, PGX/PG18, workz and Coasts on whole-world fork time, published | A DB-only tool plus a script is just as fast |

**Kill or pivot trigger:** if Docker Sandboxes ships Compose-aware per-worktree data snapshots, or Claude Code ships port or database isolation, before v1.0, shift immediately to the regulated self-hosted path and the Coder add-on.

**Launch plan for the validation release**

1. Ship the P0 set as a single binary, with the Claude Code hook and the Herdr plugin.
2. Show HN, the Herdr plugin marketplace and the Claude Code plugin listings. Demo: 4 agents each fork their world mid-task; one breaks its database and resets it itself.
3. In parallel, interview 10 engineering managers at regulated orgs that run Coder or Okteto about where agents get realistic data to test against today.
4. Decide at the gate.

## Roadmap

Only the validation release has a date range; every later phase starts when its gate passes.

> _Diagram not included in this export: roadmap · 4 phases, 3 gates. Add it here when available._

If gate 1 fails, or the kill/pivot trigger fires, spwn narrows to the regulated path: a state-forking add-on for Coder or Okteto, sold through design partner zero's network.

## Open decisions

- [x] **Language.** Decided: Go (`go.mod`, design §9.1). The recommendation was Go, because `compose-go` reads Compose files exactly as Docker does, the container and proxy tooling is native, and platform engineers contribute in Go. Rust is viable if we prefer it and accept owning a Compose parser; since this is a separate project, existing Rust code doesn't tip the choice.
- [x] **What happens to the current spwn code.** Decided: separate projects. The existing spwn code (session manager, web client, planned git server) continues on its own; this PRD covers only the environment engine, and nothing carries over by default. Ideas such as the APFS clone work can be reimplemented here.
- [x] **License.** Decided (Nov 2026): Apache-2.0 for the engine, i.e. everything in this repository (`LICENSE`, `NOTICE`). The team server stays proprietary; the `remote` mapping is the seam. Noncommercial and PolyForm Shield were considered and rejected for the validation release: both block or slow adoption by developers inside companies, which is the audience gate 1 depends on, and the engine is a local CLI with no hosted component to clone, so the fork-and-resell risk is modest. Revisit only if a well-funded fork of the engine appears.
- [ ] **Clone pause on macOS.** Acceptable for laptops, or do team servers require ZFS or btrfs?
- [ ] **Secrets and agents.** Is "values never reach the agent" right when end-to-end tests need sandbox keys?
- [ ] **Coasts.** Quiet since Apr 2026 and no longer the anchor competitor. Keep it in the benchmark; workz, Docker Sandboxes and Layerbase matter more.
- [ ] **Name and domain.** With two projects, which one keeps the spwn name and spwn.gg? The env engine may want a name of its own.
- [ ] **Who owns what.** Split of engine, integrations, launch and interviews between Mark and Matt.
- [ ] **Kubernetes drivers and live file sync.** Kept open until we do tech research: a k8s driver and live sync into containers could enable good workflows (e.g. agents testing against a real cluster, Tilt-style fast reload per env). Research: how a per-env namespace or vcluster would fork state, what Tilt or Signadot already cover, and the cost to the v1 scope.
- [ ] **workz: compete or interoperate?** It owns worktree setup, MCP and the Claude Code hook. Option: workz manages worktrees, spwn forks worlds. Decide before launch.
- [ ] **Driver or build for data engines.** Confirm PG18 clone covers Postgres, and whether Layerbase or PGX licenses allow bundling them as drivers.
- [ ] **Coder partnership.** Approach Coder about a module listing, or ship it unofficially first?
- [ ] **Pricing.** Validate $20–40/seat/month and a $40–60k regulated floor in the 10 interviews.
