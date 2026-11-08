# spwn: Strategy

**Status:** Draft (PRD v0.1)  

Positioning, competition, pricing and risks behind the product decisions in [overview.md](overview.md). Business context; not needed to implement features.

## Positioning

**Fork the whole running world (services, data and files) in seconds, mid-task, from inside the agent.** Database branches fork one database; spwn forks the world: every stateful service, the working tree, and the ports and URL bound to them, as one operation the agent can call.

Per-agent database forking became a commodity in 2026 (Postgres 18, PGX, worktree-pg, mitosis, Layerbase), and ports, Compose isolation and MCP are table stakes (workz, worktree-compose, Docktree). No one ships the whole environment forked as one unit, while running, under agent control, on a laptop or inside an air-gapped boundary. The combination is the niche; no single row of it is.

| Capability | spwn (planned) | workz | Layerbase CLI | PGX / mitosis / worktree-pg | Coasts | Docker Sandboxes | Neon / Lakebase | Coder |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Runtime isolation (ports, services) | ✓ | ◐ ports, DB, Compose | ◐ DB ports | ◐ DB only | ✓ | ✓ microVM | ✗ DB only | ✓ workspace |
| Needs Docker-in-Docker or a VM | ✗ | ✗ | ✗ | ✗ | ✓ DinD | ✓ microVM | n/a | template-dependent |
| Golden snapshots | ✓ hash-keyed | ◐ carry-from | ◐ | ✓ worktree-pg | ◐ build-time copy | ◐ whole-VM template | ✓ | ✗ |
| Copy-on-write fork | ✓ | ? | ✓ | ✓ | ✗ | ✗ | ✓ | ✗ |
| Fork while running | ✓ ZFS/btrfs; pause on APFS | ? | ? | ◐ mitosis on ZFS | ✗ | ✗ | ✓ | ✗ |
| Multi-service world fork | ✓ | ✗ | ✗ one engine at a time | ✗ | ✗ | ◐ whole VM | ◐ Neon backend, cloud only | ✗ |
| Agent control over MCP | ✓ env-scoped | ✓ worktree-level | ? | ✓ mitosis; PGX skill | ◐ CLI and skills | ◐ CLI | ✓ | ✓ |
| Compose compatible | ✓ | ✓ | ✗ | ✗ | ✓ | ✓ inside VM | ✗ | ◐ |
| Air-gapped self-host | P1–P2 | ✗ | ✗ | ◐ | ? | ✗ | ✗ | ✓ |
| Team features | P2 | ✗ | ◐ cloud | ✗ | ✗ | ◐ via sales | ✓ | ✓ |
| Price | Free OSS; per-seat team tier | Free | Free CLI | Free | Free | Free CLI; cloud $0.07–1.12/hr | Usage | ~$50k/yr anchor |

✓ yes · ◐ partial · ✗ no · ? not verified. spwn's column is planned, everyone else's is shipped as of Nov 2026.

## Competitive analysis

The threat is platforms absorbing environments, not startups. Docker Sandboxes, Claude Code and workz are the ones to watch; Coasts has been quiet since April 2026. Revenue in this market exists only at the team, governance and self-hosted layer: every local tool is free.

### Landscape by segment

| Segment | Key players (Nov 2026) | What it means for spwn |
| --- | --- | --- |
| Local per-worktree env tools | [workz](https://github.com/rohansx/workz): MCP server, native Claude Code hook, "environment engine" tagline, very active. [Coasts](https://github.com/coast-guard/coasts): Docker-in-Docker, last release Apr 20, 2026. worktree-compose, Docktree | Ports, Compose and MCP are table stakes. workz is the one to beat to multi-service forking |
| Database branching | Postgres 18 `file_copy_method = clone`. [PGX](https://github.com/pgrundev/pgx): ~674 ms branch of a 10 GB template. [worktree-pg](https://github.com/LysCongThanh/worktree-pg): ~1.6 s clone, one migration for 16 agents. [mitosis](https://github.com/irfanfaraaz/mitosis): MCP, forks a running ZFS DB. Layerbase CLI: 20+ engines, no Docker. Neon: agents create 80% of databases and 97% of branches; whole-backend fork since Sep 17, 2026. Xata: Apache-2.0 since Apr 2026. Lakebase: Copilot agent-mode branching | DB-only forking is a commodity. Use these as drivers and benchmark against them |
| Agent sandboxes | Docker Sandboxes: Compose inside a per-agent microVM, snapshot templates, credential proxy, Cloud from $0.07/hr (Sep 24, 2026). E2B, Northflank. Daytona went closed-source and dropped self-hosting | Docker is the most likely absorber. spwn stays host-side and VM-free, and can run inside a sandbox |
| Self-hosted team platforms | Coder: air-gapped, runs inside customer ATO boundaries, $50k/12-month AWS Marketplace contract. Okteto: per seat, air-gapped option. Signadot, Bunnyshell. Ona exited self-hosting after OpenAI bought it | Regulated buyers already own Coder or Okteto. Neither forks state, so sell spwn alongside them |
| Hosts | Claude Code: worktrees, hooks, self-hosted runners, credential masking, no port or DB isolation. Cursor worktree config, Copilot CLI `/worktree`, Herdr. Conductor bought by Meta (Nov 4, 2026) | Hosts isolate files only. Be the best hook and plugin citizen |

### Differentiator verdicts

| PRD claim | Who already offers it | Verdict |
| --- | --- | --- |
| Forkable state, golden snapshots | PG18, PGX, worktree-pg, mitosis, Layerbase, Neon | **Sharpen** to a whole-world fork while running. DB-only forking is commodity |
| Agent fork and reset over MCP | mitosis, pgrun, Neon, workz, Coder | **Keep as table stakes.** The edge is env-scoped semantics: a fork returns a new world with its own ports and URL |
| No Docker-in-Docker | workz, Layerbase, PGX | **Comparison line against Coasts only** |
| Secrets never shown to the agent | Docker Sandboxes proxy, Claude Code credential masking (Aug 2026) | **Drop as a headline.** Keep as a compliance item for app runtime secrets |
| Self-hosted regulated team server | Coder, Okteto, Northflank | **Sharpen** to the state-forking engine inside Coder or Okteto workspaces and air-gapped Linux hosts |

**Where not to compete:** hosted sandboxes, Kubernetes namespaces (Okteto, Signadot), a full dev-environment platform (Coder), building a database-branching engine, Coasts' port checkout and UI, and an individual paid tier.

### Market signals

- GitHub Octoverse 2026: more than 40% of pull requests started from an agent's first draft in Sep 2026, up from 17% in March.
- Stack Overflow 2026: Claude Code is used by 65.5% of coding-agent users. In May, only 16% ran multiple coordinated agents, so parallel agent work is still a power-user minority.
- Neon telemetry: agents create 80% of databases and 97% of branches. Agents use forks when a fork is one call away.
- No evidence anyone pays for local agent environment tooling. Regulated budgets exist for self-hosted dev environments (Coder, Okteto), but not yet for state forking specifically.

## Packaging

Free for one developer on one machine; paid per seat for teams; sold to regulated orgs as an add-on to the Coder or Okteto platform they already run. The `[remote]` table in `spwn.toml` is the seam between free and paid.

|  | Open source (Apache-2.0) | Team tier (commercial) |
| --- | --- | --- |
| Spec and CLI | `spwn.toml`, `up`, `down`, `fork`, `reset`, `snapshot`, `check`, `init`, `doctor` | Same |
| Runtime | Port blocks, process and Compose drivers, local copy-on-write world fork, golden snapshots, proxy | Remote placement, warm pools of pre-seeded envs |
| Agent | MCP server, context file, Claude Code, Herdr and Cursor integrations | Same, plus policy on which data an agent may touch |
| Data | Local snapshots | Shared snapshot registry: one golden world every agent forks |
| Platforms | Runs inside Coder, devcontainers, air-gapped hosts | Coder module support, air-gapped bundle, audit log, compliance docs |

**Pricing benchmarks (Nov 2026)**

| Product | Model | Published price |
| --- | --- | --- |
| Coder Premium | Per user, annual | $50,000 / 12-month contract on AWS Marketplace |
| Okteto | Per seat, annual | Free up to 5 seats; no per-environment or per-agent fees |
| Signadot | Usage tiers | Business $250/mo for 100 sandboxes |
| Bunnyshell | Per active environment | $0.007/min, no seat fees |
| Docker Sandboxes | Free CLI, cloud usage | Cloud $0.07–$1.12/hr |
| Layerbase | Flat | CLI free; cloud $0–15/mo |

**Pricing hypotheses to test (inference, not market data):**

- Team tier: per seat per year with unlimited servers, roughly $20–40/seat/month and a 10-seat minimum.
- Regulated: a platform floor of roughly $40–60k/year including N seats, priced as an add-on beside a Coder contract.
- No per-server SKU (it penalizes warm pools), no individual paid tier, and no usage pricing, since the customer owns the compute.

## Risks

Top three: platforms absorb per-session environments for free; workz or a DB tool ships multi-service forking first; and regulated buyers extend Coder or Okteto instead of paying for spwn. Likelihoods and timings below are judgment calls, not data.

| Threat | Evidence | Likelihood (12 mo) | Mitigation |
| --- | --- | --- | --- |
| Docker Sandboxes adds Compose-aware per-worktree envs with data snapshots | Already runs Compose in a microVM, saves snapshot templates, hides credentials; Cloud launched Sep 24, 2026 | High, 3–9 months | Stay host-side and VM-free; win on fork-while-running and multi-service forks; run inside sandboxes as a target |
| workz adds copy-on-write and golden snapshots | Owns the "environment engine" tagline, MCP and a native Claude Code hook; very active | High, 1–6 months | Ship fast; publish the benchmark; propose interop (workz manages worktrees, spwn forks worlds) |
| Claude Code ships port or DB isolation | Self-hosted runners and credential masking (Aug 2026), cloud sessions GA (Sep 23), no port or DB isolation yet | Medium, 6–12 months | Be the best hook citizen and get listed; stay harness-agnostic; kill/pivot trigger |
| DB-branching vendors add local or worktree modes | Layerbase is already local and multi-engine; Xata says local is close; Neon forks whole backends in the cloud | Medium | Use them as drivers; they fork the DB, spwn forks the world |
| Meta (Conductor) or OpenAI (Ona into Codex) ship integrated environments | Conductor promises something new by early 2027 | Medium, early 2027 | Likely cloud-first; lean into local and air-gapped |
| Coder or Okteto add state forking | Coder has prebuilt workspaces and MCP, no forking seen | Low–medium, 12+ months | Partner first: Coder module, Okteto recipe |
| Paid tier has no buyer | Every local tool is free; no evidence anyone pays for local state forking | Medium | LOI gate; design partner zero; interviews with Coder/Okteto shops |
| Side-project bandwidth | Two founders with day jobs | High | Hold scope to P0; the gate forces a decision |

## Sources

- Config contract: spwn.toml — Environment Spec v1 (draft)
- [Upsun: git worktrees for parallel AI coding agents](https://developer.upsun.com/posts/ai/git-worktrees-for-parallel-ai-coding-agents)
- [Matrix OS: avoiding parallel-agent port and database conflicts](https://matrix-os.com/blog/avoid-parallel-agent-port-database-conflicts)
- [Signadot: running coding agents in parallel](https://www.signadot.com/blog/running-coding-agents-in-parallel/)
- [Claude Code agents docs](https://code.claude.com/docs/en/agents)
- [Herdr](https://github.com/ogulcancelik/herdr)
- [Coasts Show HN](https://www.hnshowcase.com/post/47575417/coasts-containerized-hosts-for-agents)
- [Aspire isolated mode](https://devblogs.microsoft.com/aspire/aspire-isolated-mode-parallel-development/)
- [Tilt CLI: tilt up](https://docs.tilt.dev/cli/tilt_up.html)
- [worktree-compose](https://www.worktree-compose.com/), [workz](https://github.com/rohansx/workz), [isola](https://github.com/cyucelen/isola)
- [Docker Sandboxes](https://www.docker.com/products/docker-sandboxes/)
- [Neon on agents and branching](https://neon.com/guides/best-postgres-hosting-saas-and-ai-agents-2026)
- [Coder Agents GA](https://coder.com/blog/coder-agents-ga)

Competitive analysis sources (Nov 2026):

- [workz](https://github.com/rohansx/workz), [PGX](https://github.com/pgrundev/pgx), [worktree-pg](https://github.com/LysCongThanh/worktree-pg), [mitosis](https://github.com/irfanfaraaz/mitosis)
- [Postgres 18 clone per worktree (dev.to)](https://dev.to/gabrielanhaia/five-agents-one-dev-database-clone-a-postgres-per-worktree-with-postgres-18-je7)
- [Layerbase comparison](https://layerbase.com/blog/pgrun-alternatives)
- [Xata open-source branching](https://xata.io/blog/open-source-postgres-branching-copy-on-write), [Xata GitHub App](https://xata.io/blog/introducing-the-xata-github-app)
- [Neon object storage branching (Datapace)](https://datapace.ai/blog/neon-object-storage-branch-fork)
- [Docker Sandboxes 0.48.0](https://collabnix.com/docker-sandboxes-0-48-0-local-snapshots-and-lifecycle-fixes/), [Docker Cloud Sandboxes (The Register)](https://www.theregister.com/ai-and-ml/2026/09/24/dockers-new-sandboxes-aim-to-contain-ai-agents-for-real/5298964)
- [Claude Code what's new, 2026 week 32](https://code.claude.com/docs/en/whats-new/2026-w32)
- [Coder on AWS Marketplace](https://aws.amazon.com/marketplace/pp/prodview-laypqph2nuvaq), [Coder pricing](https://coder.com/pricing), [Okteto billing](https://www.okteto.com/docs/admin/billing/)
- [Meta acquires Conductor (TechCrunch)](https://techcrunch.com/2026/11/04/meta-acquires-ai-coding-startup-conductor/), [Ona and OpenAI (bex)](https://bex.co/blog/2026/07/28/ona-openai-acquisition-self-hosted-agent-infra)
- [Stack Overflow 2026 survey: AI agents](https://survey.stackoverflow.co/2026/ai/data/ai-code-agent), [Databricks State of AI Agents (Paperclipped)](https://www.paperclipped.de/en/blog/databricks-state-ai-agents-2026/)

Competitive figures come from the November 2026 research report and move monthly; recheck before external use.
