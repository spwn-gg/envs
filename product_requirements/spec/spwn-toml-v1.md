# spwn.toml — Environment Spec v1 (draft)

**Status:** Draft (spec v1)  
Nov 7, 2026 · @Mark

> Source: the Claude Doc "spwn.toml — Environment Spec v1 (draft)" (https://claude.ai/artifact/UueXpy6M6i7befFTSj3n67), exported 2026-11-08. This file is the checked-in copy that R1 (`spwn.toml` parser and `spwn check`) implements against; the decisions recorded at the end amend the draft. Keep the two in sync when either changes.

## Overview

A committed `spwn.toml` turns any worktree into its own running environment: allocated ports, services, a forked database, seed data, secrets and a preview URL. Worktrees isolate code; spwn isolates everything else.

The file is the product's contract. The CLI, the MCP server, the Claude Code hook, the Herdr plugin and the future team server all read the same file and behave the same way.

Design principles:

- **Repo-defined.** The environment lives next to the code and is reviewed like code. Machine-specific overrides go in a gitignored `spwn.local.toml`.
- **Host-agnostic.** spwn never runs the agent. Whatever creates the worktree (Claude Code, Herdr, Cursor, a human) calls `spwn up`; whatever removes it calls `spwn down`.
- **Reuse, don't replace.** Compose files and existing scripts are first-class. spwn adds namespacing, port rewriting and state forking around them.
- **Fork is a first-class verb.** Every stateful thing declares how it forks. A forked session gets a forked world in seconds, not a fresh one in minutes.
- **Agent-callable, least privilege.** The agent can inspect, reset and fork its own environment over MCP. Secrets and destructive actions are opt-in.
- **Boring defaults.** A five-line file should work. Every key below has a default unless marked required.

## Minimal example

A web app with one dev server needs five lines. spwn allocates a free port, writes it to `PORT`, installs dependencies once, starts the server and waits for it to answer.

```toml
version = 1

[ports.web]
env = "PORT"

[[hooks.create]]
run = "npm ci"

[services.web]
run = "npm run dev"
ready = { http = "/" }
```

Running `spwn up` in a worktree prints the environment id and `http://web.<env>.localhost`. `spwn down` stops the server and frees the port.

## Files, layering and templating

spwn looks for `spwn.toml` at the git root of the current worktree. Three layers merge in order, later wins: `spwn.toml`, then the selected `[profiles.<name>]` table, then `spwn.local.toml` (gitignored).

Merge rules: tables merge key by key; arrays of tables (hooks) append; a key set to `false` on a service or hook disables it, e.g. `services.worker = false`.

### Top-level keys

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `version` | int | required | Spec version. This document is `1`. |
| `name` | string | repo dir name | Project name, used in env slugs and URLs. |
| `extends` | string | none | Path to a shared base file, e.g. a monorepo root `spwn.base.toml`. |
| `shell` | string | `"sh -c"` | How `run` strings are executed. |

### Template syntax

Any string value may contain `{{ expr }}`. Braces were picked so templates survive inside shell strings untouched. Unknown names fail validation at `spwn check`, never at runtime.

| Namespace | Example | Value |
| --- | --- | --- |
| `env` | `{{ env.id }}`, `{{ env.slug }}`, `{{ env.parent }}` | Env id (ULID), URL-safe slug, parent id if forked |
| `worktree` | `{{ worktree.path }}` | Absolute worktree path |
| `git` | `{{ git.branch }}`, `{{ git.sha }}` | Branch and commit at `up` time |
| `ports` | `{{ ports.api }}` | Host port allocated to a named port |
| `services` | `{{ services.redis.host }}` | Host a service is reachable on |
| `data` | `{{ data.appdb.url }}`, `{{ data.appdb.path }}` | Connection URL or data path |
| `proxy` | `{{ proxy.api.url }}` | Preview URL for a route |
| `secrets` | `{{ secrets.STRIPE_KEY }}` | Resolved secret (only where secrets are allowed) |
| `state` | `{{ state.dir }}` | Per-env scratch dir, `.spwn/` in the worktree |

State lives in two places: `.spwn/` inside the worktree (env file, logs, agent context) and `$XDG_STATE_HOME/spwn/envs/<id>.json` for the port and data registry.

## Lifecycle and hooks

An environment moves through seven verbs: `up`, `fork`, `snapshot`, `reset`, `down`, plus read-only `status` and `logs`. Each verb runs fixed internal steps, and hooks run at named points between them.

> _Diagram not included in this export: env lifecycle · 6 states. See `design/001-architecture.md` §3 for the state machine._

Fork, snapshot and reset all leave the env running. A fork also creates a child env that starts at Provisioning, with its data copied from the parent instead of the golden snapshot.

### What `spwn up` does, in order

- **Allocate** (internal): env id, slug, port block, `.spwn/` dir.
- **`create` hooks**: dependency installs, cache links. No services are running yet.
- **Materialize data** (internal): each `[data.*]` is forked from its source snapshot.
- **Start `stage = "infra"` services** and wait for their readiness checks.
- **`provision` hooks**: migrations, extra seed, anything that needs the database up.
- **Start `stage = "app"` services** (the default stage) and wait for readiness.
- **`ready` hooks**: warmups, notifications. Then `.spwn/env` and `.spwn/AGENT.md` are written and the env is `running`.

A failing step marks the env `failed`, keeps its logs and exits non-zero. Nothing is torn down automatically, so the agent or human can inspect it.

### Hook points

| Hook | Runs | Typical use |
| --- | --- | --- |
| `create` | After allocation, before data | `npm ci`, `go mod download`, link shared caches |
| `provision` | After infra services are ready | Migrations, idempotent seed |
| `ready` | After all services are ready | Warm caches, print URLs |
| `pre_fork` | In the parent, before state is cloned | Flush queues, pause workers |
| `post_fork` | In the child, after clone, before services start | Rename buckets, rotate per-env ids |
| `pre_snapshot` | Before a snapshot is taken | Vacuum, truncate logs |
| `post_reset` | After data is restored to the base snapshot | Re-run fast fixtures |
| `teardown` | Before services stop on `down` | Export logs or test artifacts |

### Hook keys

Each hook point is an array of tables: `[[hooks.provision]]`. Hooks in one point run in file order.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `run` | string | required | Command, run with `shell` in `cwd`. |
| `name` | string | derived from `run` | Shown in logs and `status`. |
| `cwd` | string | `{{ worktree.path }}` | Working directory. |
| `in` | string | host | Run inside this service's container instead of on the host. |
| `env` | table | `{}` | Extra env vars; templates allowed. |
| `inputs` | array of globs | none | Skip the hook when these files hash the same as the last success. Makes `npm ci` free on re-`up`. |
| `timeout` | duration | `"10m"` | Kill and fail after this long. |
| `on_fail` | `"abort"` \| `"warn"` | `"abort"` | Whether failure fails the env. |
| `secrets` | bool | `false` | Inject resolved secrets into this hook's env. |

Every hook also receives `SPWN_ENV_ID`, `SPWN_ENV_SLUG`, `SPWN_PARENT_ID`, `SPWN_PHASE`, `SPWN_WORKTREE`, one `SPWN_PORT_<NAME>` per named port, every var from `[env_file]`, and `SPWN_CONTEXT`: the path to a JSON file with the full resolved context.

## Ports and preview URLs

Every env gets one contiguous block of host ports, and every named port gets a fixed offset in that block. Nothing listens on 3000 or 5432 by accident, and the agent never has to guess a port.

**Allocation.** The machine-wide range lives in user config (`~/.config/spwn/config.toml`, default `41000-49999`), not in the repo. Block size defaults to the number of named ports rounded up to 10. spwn starts at `hash(env.id) mod blocks`, takes the first block with no registered env and no foreign listener (a bind test), and records it. Re-running `up` in the same worktree reuses the same env id and, if still free, the same block. Forks always get a new block.

### `[ports.<name>]`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `env` | string | `<NAME>_PORT` | Env var the host port is exported as. |
| `offset` | int | declaration order | Fixed position in the block, for stable debugging. |
| `protocol` | `"http"` \| `"tcp"` | `"http"` | Only `http` ports get a proxy route. |
| `proxy` | string \| `false` | port name | Route name for the preview URL; `false` hides it. |

### `[proxy]`

spwn runs one shared reverse proxy per machine. Each `http` port gets `http://<route>.<env.slug>.<domain>`. Browsers and curl resolve `*.localhost` to 127.0.0.1 with no DNS setup.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `enabled` | bool | `true` | Turn routes off entirely. |
| `domain` | string | `"localhost"` | Base domain. The team server sets a wildcard, e.g. `spwn.corp.internal`. |
| `host` | template | `"{{ route }}.{{ env.slug }}.{{ domain }}"` | Override the host pattern. |
| `listen` | int | `80` with `spwn proxy install`, else `8642` | Proxy listen port. |

The proxy is what makes agent-driven browser testing work: a Playwright run in env A hits `web.a1b2.localhost`, never env B by mistake.

## Services

A service is anything long-running in the env. The driver is inferred from the keys: `run` means a host process, `image` a container, `compose` a service from an existing Compose file, `url` an external shared dependency spwn does not start.

### Common keys, `[services.<name>]`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `stage` | `"infra"` \| `"app"` | `"app"` | Infra starts before `provision` hooks, app after. |
| `depends_on` | array | `[]` | Start order within a stage. |
| `ready` | inline table | none | Readiness checks; see below. |
| `env` | table | `{}` | Env vars; templates allowed. `[env_file]` vars are always included. |
| `data` | string | none | Name of a `[data.*]` volume this service owns. |
| `restart` | `"no"` \| `"on-failure"` | `"on-failure"` | Up to 3 restarts, then the env is `degraded`. |
| `secrets` | bool | `false` | Inject resolved secrets into this service's env. |

### Driver-specific keys

| Driver | Keys |
| --- | --- |
| process | `run` (required), `cwd`, `stop_signal` (default `SIGTERM`), `stop_timeout` (default `"10s"`) |
| container | `image` (required), `command`, `ports` (container port → named port, e.g. `{ 5432 = "pg" }`), `volumes`, `cpus`, `memory` |
| compose | `compose` (service name in the Compose file), `ports` (same mapping as container) |
| external | `url` (required). Shared, not isolated: spwn only templates its URL. |

### Compose interop, `[compose]`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `files` | array | `["docker-compose.yml"]` | Compose files to load. |
| `project` | template | `"{{ name }}-{{ env.slug }}"` | Compose project name, which namespaces containers, networks and volumes. |
| `include` | `"listed"` \| `"all"` | `"listed"` | Start only services named in `spwn.toml`, or all of them. |

spwn writes `.spwn/compose.override.yml`: host ports are remapped to the env's block, and named volumes backed by a `[data.*]` entry are swapped for that entry's forked path. The original Compose file is never edited.

### Readiness, `ready = { … }`

All keys given must pass. Defaults: `timeout = "60s"`, `interval = "500ms"`.

| Key | Example | Passes when |
| --- | --- | --- |
| `http` | `"/healthz"` or a full URL | A 2xx or 3xx comes back. A path uses the service's first `http` port. |
| `tcp` | `"pg"` | The named port accepts a connection. |
| `cmd` | `"pg_isready -p {{ ports.pg }}"` | The command exits 0. |
| `log` | `"listening on"` | A regex matches a line on stdout or stderr. |

Service output goes to `.spwn/logs/<service>.log`, which is what `spwn logs` and the MCP `logs` tool read.

## Data, snapshots and forking

Every stateful thing is a `[data.*]` entry that says where it comes from and how it forks. Envs start from a golden snapshot built once per change to migrations and seeds. Forks copy-on-write the parent's live state, so a child env starts with the exact rows the parent had.

### `[data.<name>]`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `kind` | `"dir"` \| `"sqlite"` | required | A data directory owned by a service, or a single SQLite file. |
| `service` | string | required for `dir` | The owning service. |
| `path` | template | `{{ state.dir }}/data/<name>` | Host path (`dir`, `sqlite`). |
| `mount` | string | none | Container path the dir is mounted at (container and compose drivers). |
| `source` | string | `"empty"` | Where a fresh env's data comes from: `"empty"` or `"snapshot:<name>"`. |
| `fork` | strategy | `"auto"` | How a fork copies it; see below. |
| `quiesce` | `"auto"` \| `"stop"` \| `"checkpoint"` \| `"none"` | `"auto"` | How the parent is made consistent before the copy. |
| `url` | template | none | Connection string, exposed as `{{ data.<name>.url }}`. |

### Fork strategies

| Strategy | Mechanism | Consistency | Cost |
| --- | --- | --- | --- |
| `snapshot` | ZFS snapshot + clone, btrfs subvolume snapshot | Atomic across the whole dir, so `checkpoint` is enough | Constant time |
| `clone` | APFS `clonefile`, btrfs/XFS reflink | Per file, not atomic: the owning service must be stopped | Proportional to file count, sub-second for a typical dev DB |
| `copy` | Recursive copy, or dump and restore | Same as `clone` | Slow; fallback only, with a warning |
| `empty` | Fresh, then `provision` hooks seed it | n/a | Seed time |
| `shared` | Child points at the parent's data | None: both see the same rows | Free |

`auto` picks `snapshot` on ZFS or a btrfs subvolume, `clone` on any filesystem with clone support, otherwise `copy`. `quiesce = "auto"` means `checkpoint` (Postgres `CHECKPOINT`, Redis `BGSAVE`) for `snapshot` and `stop` for `clone`. A `stop` pauses the parent's service for the duration of the clone, then restarts it.

Copy-on-write only works within one filesystem. spwn keeps env data and snapshots under one `data_root` (user config) and refuses to fork across volumes rather than silently copying.

### Golden snapshots, `[snapshots.<name>]`

A golden snapshot is a seeded starting point that every new env forks from. spwn builds it in a throwaway env, keys it by the hash of its `inputs`, and rebuilds only when those files change.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `from` | string | `"empty"` | Base: `"empty"` or another snapshot, so layers stack (`base` → `fixtures`). |
| `data` | array | all `[data.*]` | Which data entries it captures. |
| `services` | array | infra services | Services started while building. |
| `steps` | array of strings | `[]` | Commands run after `provision` hooks, before the snapshot is taken. |
| `inputs` | array of globs | required | Cache key, e.g. `db/migrations/**`, `db/seeds/**`. |
| `keep` | int | `3` | Old versions retained. |
| `stale` | `"rebuild"` \| `"use"` | `"rebuild"` | What `up` does when inputs changed: rebuild first, or start from the old one with a warning. |

Snapshot ids look like `base@3f9a1c`. `spwn snapshot` also saves a running env's state on demand, and `spwn reset` restores an env to the snapshot it started from (or `--to <id>`).

### Forking the worktree, `[fork]`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `worktree` | `"clone"` \| `"branch"` \| `"shared"` | `"clone"` | `clone`: copy-on-write the worktree including untracked and ignored files, register it as a new git worktree on branch `spwn/<child-slug>`. `branch`: fresh `git worktree add` from the parent's HEAD, with uncommitted changes applied as a patch. `shared`: same worktree, only runtime state forks. |
| `branch` | template | `"spwn/{{ env.slug }}"` | Child branch name. |
| `rerun_create` | bool | `false` with `clone`, `true` otherwise | Re-run `create` hooks in the child. A cloned worktree already has its dependencies. |

`shared` covers a common agent move: "let me try this destructive migration on a copy of the database" without touching code.

## Secrets and env files

Secrets are resolved at `up`, held in memory, and injected only into services and hooks that set `secrets = true`. They never reach the agent: the MCP server reports secret names and whether they resolved, never values.

### `[secrets]`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `provider` | `"env"` \| `"dotenv"` \| `"1password"` \| `"doppler"` \| `"infisical"` \| `"vault"` \| `"cmd"` | `"env"` | Where values come from. `env` reads the invoking shell. |
| `file` | string | `".env.secrets"` | Source file for `dotenv`. |
| `run` | template | none | For `cmd`: a command that prints one secret, e.g. `"op read {{ ref }}"`. |
| `refs` | table | `{}` | Secret name → provider reference, e.g. `STRIPE_KEY = "op://dev/stripe/test"`. |
| `generate` | array | `[]` | Names that get a fresh random value per env, e.g. `SESSION_SECRET`. |
| `required` | bool | `true` | Fail `up` when a ref does not resolve. |

### `[env_file]`

spwn writes one env file per env so the app, the agent's shell and test runners all see the same values.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `path` | string | `".spwn/env"` | Where it is written. Point it at `.env.local` for frameworks that auto-load it. |
| `format` | `"dotenv"` \| `"json"` | `"dotenv"` | File format. |
| `vars` | table | `{}` | Name → template, e.g. `DATABASE_URL = "{{ data.appdb.url }}"`. |
| `include_secrets` | bool | `false` | Write resolved secrets into the file. Off by default because agents read files. |

The file always includes `SPWN_ENV_ID`, `SPWN_ENV_SLUG` and one `SPWN_PORT_<NAME>` per named port.

## Agent interface

`spwn mcp` is an MCP server scoped to one env: it finds its env from the worktree it starts in, and can act only on that env and the children it forked. The agent can see, reset and fork its own world, but not anyone else's.

### MCP tools

| Tool | Arguments | Returns | Default |
| --- | --- | --- | --- |
| `env_status` | none | State, services and health, URLs, ports, data entries, snapshot id, secret names | on |
| `env_logs` | `service`, `lines`, `grep` | Log tail | on |
| `env_exec` | `service`, `cmd` | Exit code and output of a command inside a service | on |
| `env_reset` | `to` (optional snapshot id) | New status after data is restored | on |
| `env_snapshot` | `name` | Snapshot id | on |
| `env_fork` | `name`, `worktree` mode | Child env id, worktree path, URLs | on |
| `env_lock` | `wait` (default `true`), `timeout` (default `"10m"`) | `state` (`active` or `waiting`), holder, queue position, ports, URLs | on when `[limits] active ≥ 1`, hidden otherwise |
| `env_unlock` | none | `state: "parked"`, the env that got the slot | on when `[limits] active ≥ 1`, hidden otherwise |
| `env_destroy` | `env` (self or a child) | Confirmation | off |

### `[agent]`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `tools` | array | all except `env_destroy` | Which MCP tools are exposed. |
| `max_forks` | int | `4` | Live descendants one env may have, to stop runaway fan-out. |
| `exec_services` | array | all non-external services | Where `env_exec` may run. |
| `logs_tail` | int | `200` | Default lines for `env_logs`. |
| `context_file` | string | `".spwn/AGENT.md"` | Written at `ready`: URLs, ports, DB URL, commands, notes. Never secrets. |
| `include_in` | array | `[]` | Files that get an `@.spwn/AGENT.md` import line, e.g. `CLAUDE.md`. |
| `notes` | string | `""` | Repo-specific guidance appended to the context file, e.g. which test command hits the env. |

The context file matters as much as the tools. Most agents won't call a tool they don't know about, but they do read a file that tells them where the API is and how to reset the database.

## Limits, profiles, integrations, team server

### `[limits]`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `max_envs` | int | `8` | Live envs for this repo on this machine. `up` fails past it. |
| `active` | int | `0` | Envs of this repo that may run at once (the env lock, PRD 013). `0` means no cap. With `n ≥ 1`, the rest are parked (services stopped; data, ports, worktree and URL kept) or waiting, and `env_lock` / `spwn lock` hands the slot over. A fork made by a lock holder shares its slot. |
| `lock_idle` | duration | `"30m"` | How long a lock holder may be silent (no verb, MCP call, hook run or proxy request) before its lock is released and its env parked. |
| `idle` | duration | `"4h"` | With no proxy traffic, MCP calls or hook runs: stop services, keep data. Next `up` resumes. |
| `ttl` | duration | `"7d"` | Destroy an env idle this long, unless it is pinned. |
| `cpus` / `memory` | number / string | none | Per-env caps for container services. |

### `[profiles.<name>]`

A profile is a partial `spwn.toml` merged on top of the base. Select it with `spwn up --profile <name>` or `SPWN_PROFILE`. Typical use: a `light` profile for docs or refactor tasks that skips the worker and the search cluster.

### `[integrations]`

These declare which hosts the repo wires up, so `spwn install` is idempotent and every teammate gets the same setup.

| Key | What `spwn install` does |
| --- | --- |
| `claude_code = true` | Adds `WorktreeCreate` and `WorktreeRemove` hooks to `.claude/settings.json` that call `spwn up --json` and `spwn down`, and registers `spwn mcp` in `.mcp.json`. |
| `herdr = true` | Registers the spwn Herdr plugin: an env per pane, env health in the sidebar. |
| `cursor = true` | Adds setup and teardown commands to Cursor's worktree config. |

### `[remote]` (reserved for the team server)

The open-source CLI parses this table and ignores it unless a server is configured. It is the seam where the paid product attaches, so it is reserved now to keep v1 files forward-compatible.

| Key | Meaning |
| --- | --- |
| `server` | Team server URL. |
| `placement` | `"local"`, `"remote"` or `"auto"`: where `up` runs the env. |
| `pool` | Warm, pre-seeded envs kept ready so `up` is instant. |
| `registry` | Pull golden snapshots from the shared registry instead of building locally. |

## Full example

A Go API and worker with Postgres and Redis, the shape of a typical service repo. New envs fork a seeded golden Postgres, Redis starts cold, and the agent gets a context file and fork tools. The file parses with Python `tomllib`, and a cross-reference check confirms every port, service, data entry, snapshot and template name resolves.

```toml
# spwn.toml — example: Go API + worker, Postgres, Redis
# Spec v1 (draft). Every env gets its own ports, a forked Postgres, a
# fresh Redis, per-env secrets and http://api.<slug>.localhost.

version = 1
name = "orders"

# ── Ports ──
[ports.api]
env = "PORT"                     # api listens on $PORT

[ports.metrics]
proxy = false                    # http, but no preview URL

[ports.pg]
protocol = "tcp"
env = "PGPORT"

[ports.redis]
protocol = "tcp"

# ── Hooks ──
[[hooks.create]]
name = "go deps"
run = "go mod download"
inputs = ["go.sum"]              # skipped when go.sum is unchanged

[[hooks.provision]]
name = "migrate"
run = "go run ./cmd/migrate up"  # DATABASE_URL comes from [env_file]
inputs = ["db/migrations/**"]

[[hooks.post_fork]]
name = "rekey tenants"
run = "go run ./cmd/devtools rekey --env {{ env.slug }}"

[[hooks.teardown]]
name = "keep test artifacts"
run = "mkdir -p artifacts && cp -r .spwn/logs artifacts/{{ env.slug }}"
on_fail = "warn"

# ── Services ──
[services.postgres]
stage = "infra"
image = "postgres:17"
ports = { 5432 = "pg" }
env = { POSTGRES_PASSWORD = "dev", POSTGRES_DB = "orders" }
data = "pgdata"
ready = { cmd = "pg_isready -h 127.0.0.1 -p {{ ports.pg }}" }

[services.redis]
stage = "infra"
image = "redis:7"
ports = { 6379 = "redis" }
data = "redisdata"
ready = { tcp = "redis" }

[services.api]
run = "go run ./cmd/api"
secrets = true
ready = { http = "/healthz", timeout = "90s" }

[services.worker]
run = "go run ./cmd/worker"
depends_on = ["api"]
secrets = true
ready = { log = "worker started" }

# ── Data ──
[data.pgdata]
kind = "dir"
service = "postgres"
mount = "/var/lib/postgresql/data"
source = "snapshot:seeded"       # new envs fork the golden snapshot
fork = "auto"                    # zfs/btrfs snapshot, else APFS/reflink clone
url = "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"

[data.redisdata]
kind = "dir"
service = "redis"
mount = "/data"
fork = "empty"                   # cache: children start cold

[snapshots.seeded]
data = ["pgdata"]
steps = ["go run ./cmd/seed --fixtures db/seeds/dev.yaml"]
inputs = ["db/migrations/**", "db/seeds/**", "cmd/seed/**"]

[fork]
worktree = "clone"               # CoW copy incl. build cache, new branch spwn/<slug>

# ── Secrets and env file ──
[secrets]
provider = "1password"
refs = { STRIPE_KEY = "op://dev/stripe/test-key", SENDGRID_KEY = "op://dev/sendgrid/sandbox" }
generate = ["SESSION_SECRET"]

[env_file]
vars = { DATABASE_URL = "{{ data.pgdata.url }}", REDIS_URL = "redis://127.0.0.1:{{ ports.redis }}/0", API_URL = "{{ proxy.api.url }}" }

# ── Agent ──
[agent]
include_in = ["CLAUDE.md"]
notes = """
Integration tests run against this env: `make test-int` reads .spwn/env.
Before a risky migration, call env_fork with worktree = "shared" and try it on the copy.
"""

# ── Limits, profiles, integrations ──
[limits]
max_envs = 6
idle = "2h"

[profiles.light.services]
worker = false                   # spwn up --profile light

[integrations]
claude_code = true
herdr = true
```

On `spwn up`, spwn downloads Go modules unless `go.sum` changed, forks `pgdata` from `seeded@<hash>` (built once), and starts Postgres and Redis. It then runs migrations (a no-op on a fresh golden snapshot), starts the API and worker, and writes `.spwn/env` and `.spwn/AGENT.md`.

## Open questions

- [x] **One env per worktree?** The spec assumes it, which keeps `up` idempotent. Do we need several envs per worktree, for example two test matrices?
- [ ] **Clone pause.** `fork = "clone"` stops the parent's Postgres for the length of the clone. Measure the pause on a 2 GB data dir on APFS before deciding whether team servers should require ZFS or btrfs.
- [x] **Postgres `template` speed.** Moot: `pg-database` entries were dropped on 2026-11-10 (see Decisions).
- [ ] **devcontainer.json in v1?** Compose interop is in. Reading `devcontainer.json` broadens adoption but doubles the driver surface.
- [ ] **Secrets and agents.** Is "values never reach the agent" right when e2e tests need sandbox keys? `include_secrets` is the only escape hatch today.
- [ ] **`env_create` for agents.** Agents can only fork or reset today. Should they also be able to start an unrelated sibling env?
- [x] **Proxy port.** `80` needs a privileged helper; `8642` puts a port in every URL. Pick one default.
- [x] **Template syntax.** `{{ }}` was chosen to survive inside shell strings. Confirm before v1 freezes.
- [ ] **Open-core line.** The paid seam is `[remote]`: warm pools, shared snapshot registry, preview URLs with auth. Does a free local golden-snapshot story undercut the registry, or drive adoption toward it?
- [x] **Platforms.** macOS and Linux only for v1, with Windows through WSL?

## Decisions (2026-11-08, technical design)

Recorded while writing `design/001-architecture.md`. Each amends the draft above.

- **Proxy port.** Default `listen = 8642`. `spwn proxy install` for port 80 is P1.
- **`proxy.<route>.url` is browser-only.** Chromium and Firefox resolve `*.localhost` internally; the macOS system resolver (and therefore Go, Node, Python and curl) does not. Code that calls a service uses `http://127.0.0.1:{{ ports.<name> }}`. `spwn doctor` tests resolution. The full example's `API_URL` should be `http://127.0.0.1:{{ ports.api }}`, with `{{ proxy.api.url }}` offered to humans in `AGENT.md` and `status`.
- **Quiesce `pause`.** `quiesce` gains a `"pause"` value: `CHECKPOINT`/`BGSAVE`, then `SIGSTOP` of the owning service's whole process group (or `docker pause`), `sync`, clone, `SIGCONT`. The clone is a crash-consistent image that Postgres (`fsync = on`) and Redis recover from. `quiesce = "auto"` means `checkpoint` on atomic backends (ZFS, btrfs subvolume) and `pause` on per-file backends (APFS `clonefile`, reflink, copy); `stop` stays available for engines that are not crash-safe. The fork result reports `pause_ms`.
- **One env per worktree, with shared-worktree children.** A `fork` with `worktree = "shared"` creates a child env of the path's primary env; its `.spwn/` state lives under `.spwn/forks/<child-slug>/`. The worktree index maps a path to its primary env plus shared children.
- **Worktree fork modes.** `clone` and `shared` ship in P0; `branch` is P1 (R19). Cloned worktrees are created as siblings of the parent worktree so copy-on-write stays on one filesystem.
- **Container driver in P0.** `image = ...` services ship in the validation release (user decision, 2026-11-08), so the full example runs as written.
- **No `sudo`.** spwn never escalates. On ZFS and btrfs, `spwn doctor` prints the one-time `zfs allow` / subvolume ownership setup for the user to run.
- **No database-specific entries (2026-11-10, user).** spwn does not assume the user runs Postgres or any other database. Services come from images or a Compose file and are provisioned per worktree; their data is a `kind = "dir"` entry, forked copy-on-write like any directory. `kind = "pg-database"` and the `template` fork strategy are removed.
- **macOS and containers.** `spwn init` and `spwn doctor` warn when a `dir` entry backs a container on macOS: Docker Desktop bind mounts are slow for databases and named volumes inside the VM cannot be forked. The benchmark world runs Postgres as a `process` service there.
- **Template syntax.** `{{ }}` confirmed for v1.
- **Platforms.** macOS (APFS) and Linux (ext4 with copy fallback, XFS, btrfs, ZFS) for v1; Windows only through WSL.
- **Data location (PRD 003).** A `kind = "dir"` entry without an explicit `path` lives in the env's data root under
  `data_root` (user config), not under `{{ state.dir }}/data/`; `.spwn/data/<name>` is a symlink to it, so the
  documented location still works. Snapshots need every entry of an env on one filesystem.
- **Provision hashes travel with the data (PRD 003).** `inputs` hashes of `provision` hooks are stored in the data
  root, so they are cloned by forks, captured by snapshots and restored by resets. Every hook's hash covers its
  command as written in `spwn.toml`, not as rendered.
- **`pre_snapshot` timing (PRD 004).** In a golden build, `pre_snapshot` hooks run after `steps` and before the
  build's services stop, so a `VACUUM` can reach the database.
- **Reset takes over (PRD 004).** Until the daemon exists, `spwn reset` stops a running `spwn up` that owns the
  env and becomes the owner itself.
- **`quiesce = "stop"` waits for the daemon (PRD 005)**; `pause` is the default on per-file backends.
- **`--env`.** Env verbs accept `--env <id|slug>`; that is how a `shared`-worktree fork is addressed.
- **Nothing on the host that doesn't need to be (design §0, 2026-11-08).** Stateful services default to `image`
  services; spwn never needs a database's client tools on the host.
- **Approved with PRD 006 (2026-11-08):** templates render from the consumer's point of view, so inside a
  container `{{ ports.pg }}` is the container port and `{{ services.<name>.host }}` the service's network alias;
  readiness `cmd` checks, `in` hooks and Postgres checkpoints of container services run inside the container. The
  full example's `ready = { cmd = "pg_isready -h 127.0.0.1 -p {{ ports.pg }}" }` then runs inside the Postgres
  container against port 5432, with no Postgres tools on the host.
