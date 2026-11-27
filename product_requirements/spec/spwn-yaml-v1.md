# spwn.yaml — Environment Spec v1 (draft)

**Status:** Draft (spec v1)  
Nov 7, 2026 · @Mark · reshaped on Docker Compose's structure Nov 12, 2026

> Source: the Claude Doc "spwn.toml — Environment Spec v1 (draft)" (https://claude.ai/artifact/UueXpy6M6i7befFTSj3n67), exported 2026-11-08. On 2026-11-12 the schema was reshaped on Docker Compose's structure; [`proposal-compose-shape.md`](proposal-compose-shape.md) holds the mapping from the earlier shape and the decisions behind it, and the Claude Doc predates the reshape. This file is the checked-in copy that R1 (`spwn.yaml` parser and `spwn check`) implements against; the decisions recorded at the end amend the draft.
>
> **Implementation note.** [PRD 014](../features/014-compose-shaped-schema.md) migrated the parser, engine, fixtures and the earlier PRDs to this schema (2026-11-12). A file in the earlier shape (`[ports.*]`, `[data.*]`, `ready`, `stage`, `in`) fails `spwn check` with a diagnostic naming each old key's replacement. Compose files in `include` are read by [PRD 010](../features/010-compose-driver.md) (2026-11-27).
>
> On 2026-11-27 the file format changed from TOML to YAML ([PRD 017](../features/017-yaml-file-format.md)); the schema did not.

## Overview

A committed `spwn.yaml` turns any worktree into its own running environment: allocated ports, services, a forked database, seed data, secrets and a preview URL. Worktrees isolate code; spwn isolates everything else.

The file is the product's contract. The CLI, the MCP server, the Claude Code hook, the Herdr plugin and the future team server all read the same file and behave the same way.

Design principles:

- **Repo-defined.** The environment lives next to the code and is reviewed like code. Machine-specific overrides go in a gitignored `spwn.local.yaml`.
- **Compose-shaped.** A key that means what a Compose key means has the Compose name (`environment`, `volumes`, `healthcheck`, `depends_on`, `profiles`, `include`). Anything a service uses is declared on that service. A top-level key exists only for something shared or env-wide. `run` always means a command on the host, `command` a command inside a container.
- **Host-agnostic.** spwn never runs the agent. Whatever creates the worktree (Claude Code, Herdr, Cursor, a human) calls `spwn up`; whatever removes it calls `spwn down`.
- **Reuse, don't replace.** Compose files and existing scripts are first-class. spwn adds namespacing, port rewriting and state forking around them.
- **Fork is a first-class verb.** Every stateful thing declares how it forks. A forked session gets a forked world in seconds, not a fresh one in minutes.
- **Agent-callable, least privilege.** The agent can inspect, reset and fork its own environment over MCP. Secrets and destructive actions are opt-in.
- **Boring defaults.** A short file should work. Every key below has a default unless marked required.

## Minimal example

A web app with one dev server needs one service and one hook. spwn allocates a free port, writes it to `PORT`, installs dependencies once, starts the server and waits for it to answer.

```yaml
version: 1

hooks:
  create:
    - run: npm ci

services:
  web:
    run: npm run dev
    ports:
      - { name: web, env: PORT }
    healthcheck: { http: / }
```

Running `spwn up` in a worktree prints the environment id and `http://web.<env>.localhost`. `spwn down` stops the server and frees the port.

## Files, layering and templating

spwn looks for `spwn.yaml` at the git root of the current worktree. Two layers merge, later wins: `spwn.yaml`, then `spwn.local.yaml` (gitignored), which plays the role of `compose.override.yml`. Shared bases and Compose files come in through `include`: a `.yaml`/`.yml` file whose name starts with `spwn` (`spwn.base.yaml`) is a spwn base and merges like a layer; any other `.yaml`/`.yml` file is a Compose file; a `.toml` entry is an error.

Merge rules: mappings merge key by key; lists of mappings (hooks, ports, `post_start`) append; a service set to `false` is disabled, e.g. `worker: false` under `services` in `spwn.local.yaml`. A key with no value (`redisdata:`, `GITHUB_TOKEN:`) counts as an empty mapping where a mapping is expected.

### Top-level keys

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `version` | int | required | Spec version. This document is `1`. |
| `name` | string | repo dir name | Project name, used in env slugs, URLs and as the Compose project name (`{{ name }}-{{ env.slug }}`). |
| `include` | list of paths | `[]` | Files merged before this one. A `.yaml`/`.yml` whose name starts with `spwn` is a shared spwn base (e.g. a monorepo root `spwn.base.yaml`); any other `.yaml`/`.yml` is a Compose file, read exactly as Docker reads it, and its services appear by name (see "Including Compose files"). A `.toml` entry is an error. |
| `shell` | string | `"sh -c"` | How `run` strings are executed. |

Top-level keys: `services`, `volumes`, `secrets`, `hooks`, `env_file`, `snapshots`, `proxy`, `fork`, `agent`, `limits`, `integrations`, `remote`. Everything else lives on a service.

### Template syntax

Any string value may contain `{{ expr }}`. Braces were picked so templates survive inside shell strings untouched. Unknown names fail validation at `spwn check`, never at runtime. A value holding `{{` must be quoted when it starts with `{{` (`url: "{{ volumes.pgdata.url }}"`), since YAML reads a bare `{` as a flow mapping, and when it sits inside a flow-style `{ }` mapping or `[ ]` list (`healthcheck: { cmd: "pg_isready -p {{ ports.pg }}" }`), where a plain scalar may not contain braces at all. In block style, on its own line, `{{` later in a value needs no quotes (`cmd: pg_isready -p {{ ports.pg }}`). When a YAML syntax error falls on a line containing `{{`, `spwn check` adds the hint: a value must be quoted when it starts with `{{` or holds `{{` inside a `{ }` mapping.

| Namespace | Example | Value |
| --- | --- | --- |
| `env` | `{{ env.id }}`, `{{ env.slug }}`, `{{ env.parent }}` | Env id (ULID), URL-safe slug, parent id if forked |
| `worktree` | `{{ worktree.path }}` | Absolute worktree path |
| `git` | `{{ git.branch }}`, `{{ git.sha }}` | Branch and commit at `up` time |
| `ports` | `{{ ports.api }}` | Host port allocated to a named port |
| `services` | `{{ services.redis.host }}` | Host a service is reachable on |
| `volumes` | `{{ volumes.pgdata.url }}`, `{{ volumes.pgdata.path }}` | Connection URL or host path of a volume |
| `proxy` | `{{ proxy.api.url }}` | Preview URL for a route |
| `secrets` | `{{ secrets.STRIPE_KEY }}` | Resolved secret (only where secrets are allowed) |
| `state` | `{{ state.dir }}` | Per-env scratch dir, `.spwn/` in the worktree |

Templates render from the consumer's point of view: inside a container `{{ ports.pg }}` is the container port and `{{ services.<name>.host }}` the service's network alias (PRD 006).

State lives in two places: `.spwn/` inside the worktree (env file, logs, agent context) and `$XDG_STATE_HOME/spwn/envs/<id>.json` for the port and data registry.

## Lifecycle and hooks

An environment moves through seven verbs: `up`, `fork`, `snapshot`, `reset`, `down`, plus read-only `status` and `logs`. Each verb runs fixed internal steps, and hooks run at named points between them.

> _Diagram not included in this export: env lifecycle · 6 states. See `design/001-architecture.md` §3 for the state machine._

Fork, snapshot and reset all leave the env running. A fork also creates a child env that starts at Provisioning, with its volumes copied from the parent instead of the golden snapshot.

### What `spwn up` does, in order

- **Allocate** (internal): env id, slug, port block, `.spwn/` dir.
- **`create` hooks**: dependency installs, cache links. No services are running yet.
- **Materialize volumes** (internal): each `volumes.<name>` entry is forked from its source snapshot.
- **Start services and run `provision` hooks, in dependency order.** A service that a `provision` hook `depends_on` starts first, its `post_start` hooks run, and then the hook runs. Every service that no `provision` hook depends on starts after all `provision` hooks have finished. Within those constraints `depends_on` sets the order and a service waits for the health check and `post_start` hooks of each dependency.
- **`ready` hooks**: warmups, notifications. Then `.spwn/env` and `.spwn/AGENT.md` are written and the env is `running`.

There is no `stage` key: migrations declare `depends_on: [postgres]`, which makes Postgres infra and holds the API until the migration is done. A service that needs nothing from provisioning still waits for it, which is the safe default; to start a service alongside infra, list it in a `provision` hook's `depends_on`.

A failing step marks the env `failed`, keeps its logs and exits non-zero. Nothing is torn down automatically, so the agent or human can inspect it.

### Hook points

Host-side hooks live at the top level, one list per point. A command that must run *inside* a container is a `post_start` or `pre_stop` entry on that service (see "Service lifecycle hooks").

| Hook | Runs | Typical use |
| --- | --- | --- |
| `create` | After allocation, before volumes | `npm ci`, `go mod download`, link shared caches |
| `provision` | After the services it `depends_on` are healthy | Migrations, idempotent seed |
| `ready` | After all services are ready | Warm caches, print URLs |
| `pre_fork` | In the parent, before state is cloned | Flush queues, pause workers |
| `post_fork` | In the child, after clone, before services start | Rename buckets, rotate per-env ids |
| `pre_snapshot` | Before a snapshot is taken | Vacuum, truncate logs |
| `post_reset` | After volumes are restored to the base snapshot | Re-run fast fixtures |
| `teardown` | Before services stop on `down` | Export logs or test artifacts |

### Hook keys

Each hook point is a list of mappings under `hooks`, e.g. `hooks.provision`. Hooks in one point run in file order, subject to `depends_on`.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `run` | string | required | Command, run on the host with `shell` in `working_dir`. |
| `name` | string | derived from `run` | Shown in logs and `status`; the name other things `depends_on`. |
| `depends_on` | list | `[]` | Services that must be healthy (and whose `post_start` hooks must have run) first. |
| `working_dir` | string | `{{ worktree.path }}` | Working directory. |
| `environment` | mapping | `{}` | Extra env vars; templates allowed. |
| `inputs` | list of globs | none | Skip the hook when these files hash the same as the last success. Makes `npm ci` free on re-`up`. |
| `timeout` | duration | `"10m"` | Kill and fail after this long. |
| `on_fail` | `"abort"` \| `"warn"` | `"abort"` | Whether failure fails the env. |
| `secrets` | list | `[]` | Names of secrets injected into this hook's environment. |

Every hook also receives `SPWN_ENV_ID`, `SPWN_ENV_SLUG`, `SPWN_PARENT_ID`, `SPWN_PHASE`, `SPWN_WORKTREE`, one `SPWN_PORT_<NAME>` per named port, one `SPWN_URL_<ROUTE>` per preview URL, every var from `env_file`, and `SPWN_CONTEXT`: the path to a JSON file with the full resolved context.

## Ports and preview URLs

Every env gets one contiguous block of host ports, and every named port gets a fixed offset in that block. Nothing listens on 3000 or 5432 by accident, and the agent never has to guess a port.

**Allocation.** The machine-wide range lives in user config (`~/.config/spwn/config.yaml`, default `41000-49999`), not in the repo. Block size defaults to the number of named ports rounded up to 10. spwn starts at `hash(env.id) mod blocks`, takes the first block with no registered env and no foreign listener (a bind test), and records it. Re-running `up` in the same worktree reuses the same env id and, if still free, the same block. Forks always get a new block.

### `services.<name>.ports`

A port belongs to the service that listens on it. The short form mirrors Compose's `HOST:CONTAINER`, with the port name standing in for the host port spwn allocates:

```yaml
services:
  postgres:
    ports: ["pg:5432/tcp"]        # name:container-port[/protocol]

  web:
    ports: [web]                  # a host process: no container port; it reads $WEB_PORT
```

The long form is a list of mappings with the keys below, in flow style (`ports: [{ name: web, env: PORT }]`) or as block-style list items.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `name` | string | required | Port name, unique across the file. `{{ ports.<name> }}`, `SPWN_PORT_<NAME>` and `tcp: <name>` health checks use it. |
| `target` | int | none | Container port (container and Compose services). |
| `protocol` | `"http"` \| `"tcp"` | `"http"` | Only `http` ports get a proxy route. |
| `env` | string | `<NAME>_PORT` | Env var the host port is exported as. |
| `proxy` | string \| `false` | port name | Route name for the preview URL; `false` hides it. |
| `offset` | int | declaration order | Fixed position in the block, for stable debugging. |

### `proxy`

spwn runs one shared reverse proxy per machine. Each `http` port gets `http://<route>.<env.slug>.<domain>`. Browsers and curl resolve `*.localhost` to 127.0.0.1 with no DNS setup.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `enabled` | bool | `true` | Turn routes off entirely. |
| `domain` | string | `"localhost"` | Base domain. The team server sets a wildcard, e.g. `spwn.corp.internal`. |
| `host` | template | `"{{ route }}.{{ env.slug }}.{{ domain }}"` | Override the host pattern. |
| `listen` | int | `80` with `spwn proxy install`, else `8642` | Proxy listen port. |

The proxy is what makes agent-driven browser testing work: a Playwright run in env A hits `web.a1b2.localhost`, never env B by mistake.

## Services

A service is anything long-running in the env. The driver is inferred from the keys: `run` means a host process, `image` a container, `url` an external shared dependency spwn does not start, and a service that exists only in an included Compose file is a Compose service.

### Common keys, `services.<name>`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `depends_on` | list | `[]` | Services, or host hooks by `name`, that must be healthy or finished first. |
| `healthcheck` | mapping | none | Readiness checks; see below. |
| `environment` | mapping | `{}` | Env vars; templates allowed. |
| `ports` | list | `[]` | Named ports this service listens on; see "Ports". |
| `volumes` | list | `[]` | Mounts, Compose syntax: `"pgdata:/var/lib/postgresql/data"` for a named volume, `"./fixtures:/fixtures:ro"` for a bind mount. A host process lists a named volume with no target and uses `{{ volumes.<name>.path }}`. |
| `secrets` | list | `[]` | Names of secrets injected into this service's environment. |
| `profiles` | list | `[]` | Start this service only when one of these profiles is selected. |
| `restart` | `"no"` \| `"on-failure"` | `"on-failure"` | Up to 3 restarts, then the env is `degraded`. |
| `post_start` | list | `[]` | Commands run inside the service after it is healthy; see "Service lifecycle hooks". |
| `pre_stop` | list | `[]` | Commands run inside the service before it stops on `down`. |
| `cpus` / `memory` | number / string | none | Caps for container services. |

### Driver-specific keys

| Driver | Keys |
| --- | --- |
| process | `run` (required), `working_dir`, `stop_signal` (default `SIGTERM`), `stop_grace_period` (default `"10s"`) |
| container | `image` (required), `command`, `cpus`, `memory`; `ports` entries carry `target`, `volumes` entries carry a container path |
| compose | none in `spwn.yaml`: the service is defined in the included Compose file; `services.<name>` may add any common key |
| external | `url` (required). Shared, not isolated: spwn only templates its URL. |

### Environment of a service

A container receives its own `environment`, its listed `secrets`, the automatic `SPWN_*` variables and one variable per port it declares, and nothing else, as in Compose. A host process (`run`) also receives the `env_file` variables, because it runs in the worktree like the shell does. Precedence, later wins: automatic vars, env file (host processes only), the service's own `environment`, its secrets.

### Service lifecycle hooks, `post_start` and `pre_stop`

```yaml
services:
  postgres:
    post_start:
      - name: create bench db
        command: createdb -U postgres bench
        inputs: [spwn.yaml]
```

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `command` | string | required | Command run inside the container (via the driver's exec). |
| `name` | string | derived from `command` | Shown in logs and `status`. |
| `environment` | mapping | `{}` | Extra env vars; templates render from inside the container. |
| `inputs` | list of globs | none | Skip when unchanged since the last success; hashes travel with the service's volumes (PRD 003). |
| `timeout` | duration | `"10m"` | Kill and fail after this long. |
| `on_fail` | `"abort"` \| `"warn"` | `"abort"` | Whether failure fails the env. |
| `secrets` | list | `[]` | Names of secrets injected. |

`post_start` entries run in file order after the service's health check passes; anything that `depends_on` the service waits for them. `pre_stop` entries run before the service stops on `down`. Host processes have no `post_start`: use a `provision` hook that `depends_on` the service.

### Including Compose files

```yaml
include: [docker-compose.yml]
```

A Compose file in `include` is loaded with compose-go exactly as `docker compose` loads it, under the project name `{{ name }}-{{ env.slug }}`, which namespaces containers, networks and volumes per env. Its services appear by their Compose names and start with the env; `services.<name>` in `spwn.yaml` may add any common key to one of them (a `healthcheck` spwn can read, `profiles`, `post_start`), and `volumes.<name>` adds fork settings to a Compose named volume, whose owner and mount come from the one Compose service that mounts it. Published host ports are remapped into the env's block and named after the service (`db`, then `db-5433` for a second one), protocol `http`; the service's `ports` list renames and retypes them (`ports: ["pg:5432/tcp"]`, each entry naming a container port the service publishes or exposes), and its `volumes` list may add a named spwn volume over a path the Compose file leaves anonymous or binds. Compose health checks are honoured as `healthcheck.cmd`, and the Compose file's `depends_on` and `profiles` carry over. A `run`, `image` or `url` key on such a service is an error, as is a `services.<name>` entry whose name is no Compose service.

spwn writes `.spwn/compose.override.yml`: host ports are remapped to the env's block, and named volumes backed by a `volumes.<name>` entry are swapped for that entry's forked path. The original Compose file is never edited. The driver is PRD 010.

### Health checks, `healthcheck: { … }`

All keys given must pass. Defaults: `timeout: 60s`, `interval: 500ms`.

| Key | Example | Passes when |
| --- | --- | --- |
| `http` | `"/healthz"` or a full URL | A 2xx or 3xx comes back. A path uses the service's first `http` port. |
| `tcp` | `"pg"` | The named port accepts a connection. |
| `cmd` | `"pg_isready -p {{ ports.pg }}"` | The command exits 0. For a container service it runs inside the container (PRD 006). `test` is accepted as an alias. |
| `log` | `"listening on"` | A regex matches a line on stdout or stderr. |

Service output goes to `.spwn/logs/<service>.log`, which is what `spwn logs` and the MCP `logs` tool read.

## Volumes, snapshots and forking

Every stateful thing is a named volume: declared once under `volumes.<name>` and mounted by the one service that owns it, exactly as in Compose. Envs start from a golden snapshot built once per change to migrations and seeds. Forks copy-on-write the parent's live state, so a child env starts with the exact rows the parent had.

```yaml
services:
  postgres:
    volumes: ["pgdata:/var/lib/postgresql/data"]

volumes:
  pgdata:
    source: snapshot:seeded
    url: "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"
```

### `volumes.<name>`

A named volume used in a service's `volumes` with no `volumes.<name>` mapping gets the defaults below, so `volumes: ["cache:/data"]` alone is valid. Two services mounting the same volume is a `spwn check` error.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `kind` | `"dir"` \| `"sqlite"` | `"dir"` | A data directory, or a single SQLite file. |
| `path` | template | env data root, linked from `.spwn/data/<name>` | Host path. |
| `source` | string | `"empty"` | Where a fresh env's data comes from: `"empty"` or `"snapshot:<name>"`. |
| `fork` | strategy | `"auto"` | How a fork copies it; see below. |
| `quiesce` | `"auto"` \| `"pause"` \| `"stop"` \| `"checkpoint"` \| `"none"` | `"auto"` | How the owning service is made consistent before the copy. |
| `url` | template | none | Connection string, exposed as `{{ volumes.<name>.url }}`. |

### Fork strategies

| Strategy | Mechanism | Consistency | Cost |
| --- | --- | --- | --- |
| `snapshot` | ZFS snapshot + clone, btrfs subvolume snapshot | Atomic across the whole dir, so `checkpoint` is enough | Constant time |
| `clone` | APFS `clonefile`, btrfs/XFS reflink | Per file, not atomic: the owning service is paused or stopped | Proportional to file count, sub-second for a typical dev DB |
| `copy` | Recursive copy, or dump and restore | Same as `clone` | Slow; fallback only, with a warning |
| `empty` | Fresh, then `provision` hooks seed it | n/a | Seed time |
| `shared` | Child points at the parent's data | None: both see the same rows | Free |

`auto` picks `snapshot` on ZFS or a btrfs subvolume, `clone` on any filesystem with clone support, otherwise `copy`. `quiesce: auto` means `checkpoint` (Postgres `CHECKPOINT`, Redis `BGSAVE`) on atomic backends and `pause` (checkpoint, then `SIGSTOP`/`docker pause`, `sync`, clone, resume) on per-file backends; `stop` stays available for engines that are not crash-safe.

Copy-on-write only works within one filesystem. spwn keeps env data and snapshots under one `data_root` (user config) and refuses to fork across volumes rather than silently copying.

### Golden snapshots, `snapshots.<name>`

A golden snapshot is a seeded starting point that every new env forks from. spwn builds it in a throwaway env, keys it by the hash of its `inputs`, and rebuilds only when those files change.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `from` | string | `"empty"` | Base: `"empty"` or another snapshot, so layers stack (`base` → `fixtures`). |
| `volumes` | list | every declared volume | Which volumes it captures. |
| `services` | list | the owners of those volumes and what they depend on | Services started while building. |
| `steps` | list of strings | `[]` | Commands run after `provision` hooks, before the snapshot is taken. |
| `inputs` | list of globs | required | Cache key, e.g. `db/migrations/**`, `db/seeds/**`. |
| `keep` | int | `3` | Old versions retained. |
| `stale` | `"rebuild"` \| `"use"` | `"rebuild"` | What `up` does when inputs changed: rebuild first, or start from the old one with a warning. |

Snapshot ids look like `base@3f9a1c`. `spwn snapshot` also saves a running env's state on demand, and `spwn reset` restores an env to the snapshot it started from (or `--to <id>`).

### Forking the worktree, `fork`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `worktree` | `"clone"` \| `"branch"` \| `"shared"` | `"clone"` | `clone`: copy-on-write the worktree including untracked and ignored files, register it as a new git worktree on branch `spwn/<child-slug>`. `branch`: fresh `git worktree add` from the parent's HEAD, with uncommitted changes applied as a patch. `shared`: same worktree, only runtime state forks. |
| `branch` | template | `"spwn/{{ env.slug }}"` | Child branch name. |
| `rerun_create` | bool | `false` with `clone`, `true` otherwise | Re-run `create` hooks in the child. A cloned worktree already has its dependencies. |

`shared` covers a common agent move: "let me try this destructive migration on a copy of the database" without touching code.

## Secrets and env file

Secrets are resolved at `up`, held in memory, and injected only into the services and hooks that list them in `secrets`. They never reach the agent: the MCP server reports secret names and whether they resolved, never values.

### `secrets.<name>`

One mapping per secret, as in Compose. The source is one of the keys below; a bare key with no value (`GITHUB_TOKEN:`) means "from the invoking shell, same name".

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `environment` | string | the secret's name | Read this variable from the invoking shell. |
| `file` | string | none | Read the key of the same name from this dotenv file. |
| `ref` | string | none | Provider reference; the scheme picks the provider: `op://`, `doppler://`, `infisical://`, `vault://`, or `cmd:<command that prints the value>`. |
| `generate` | bool | `false` | A fresh random value per env, e.g. `SESSION_SECRET`. |
| `required` | bool | `true` | Fail `up` when the secret does not resolve. |

```yaml
secrets:
  STRIPE_KEY:
    ref: op://dev/stripe/test-key
  SESSION_SECRET:
    generate: true
  GITHUB_TOKEN:                 # $GITHUB_TOKEN from the invoking shell
```

### `env_file`

spwn writes one env file per env so the app, the agent's shell and test runners all see the same values. It is the environment of the worktree: the shell, tests, the agent, host hooks and `run` services receive it; containers do not (see "Environment of a service").

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `path` | string | `".spwn/env"` | Where it is written. Point it at `.env.local` for frameworks that auto-load it. |
| `format` | `"dotenv"` \| `"json"` | `"dotenv"` | File format. |
| `environment` | mapping | `{}` | Name → template, e.g. `DATABASE_URL = "{{ volumes.pgdata.url }}"`. |
| `secrets` | list | `[]` | Secrets written into the file. Empty by default because agents read files. |

The file always includes `SPWN_ENV_ID`, `SPWN_ENV_SLUG`, `SPWN_PARENT_ID`, `SPWN_WORKTREE`, per named port both `SPWN_PORT_<NAME>` and the port's `env` name, and one `SPWN_URL_<ROUTE>` per preview URL (http ports with a route, proxy on); `environment` entries come after and may override them.

spwn writes the file at `ready` and rewrites it on every re-`up`, resume and fork (a child gets its own, with its ports); `down` removes it. `path` is relative to the worktree and must stay inside it; a shared-worktree fork writes `.spwn/forks/<slug>/env` instead and leaves the primary env's file alone. The file opens with a marker (`# spwn env <id>` in dotenv, the key `_spwn` in JSON) and spwn never overwrites a file without one, so an `.env.local` of your own makes `up` fail rather than disappear. With `secrets` listed, the file is 0600 and `up` fails unless git ignores `path`. The dotenv form quotes values that contain whitespace, `#`, quotes, backslashes, `$` or backticks, so `. .spwn/env` in a shell and dotenv readers agree (PRD 016).

## Agent interface

`spwn mcp` is an MCP server scoped to one env: it finds its env from the worktree it starts in, and can act only on that env and the children it forked. The agent can see, reset and fork its own world, but not anyone else's.

### MCP tools

| Tool | Arguments | Returns | Default |
| --- | --- | --- | --- |
| `env_status` | none | State, services and health, URLs, ports, volumes, snapshot id, secret names | on |
| `env_logs` | `service`, `lines`, `grep` | Log tail | on |
| `env_exec` | `service`, `cmd` | Exit code and output of a command inside a service | on |
| `env_reset` | `to` (optional snapshot id) | New status after volumes are restored | on |
| `env_snapshot` | `name` | Snapshot id | on |
| `env_fork` | `name`, `worktree` mode | Child env id, worktree path, URLs | on |
| `env_lock` | `wait` (default `true`), `timeout` (default `"10m"`) | `state` (`active` or `waiting`), holder, queue position, ports, URLs | on when `limits.active ≥ 1`, hidden otherwise |
| `env_unlock` | none | `state: "parked"`, the env that got the slot | on when `limits.active ≥ 1`, hidden otherwise |
| `env_destroy` | `env` (self or a child) | Confirmation | off |

### `agent`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `tools` | list | all except `env_destroy` | Which MCP tools are exposed. |
| `max_forks` | int | `4` | Live descendants one env may have, to stop runaway fan-out. |
| `exec_services` | list | all non-external services | Where `env_exec` may run. |
| `logs_tail` | int | `200` | Default lines for `env_logs`. |
| `context_file` | string | `".spwn/AGENT.md"` | Written at `ready`: URLs, ports, DB URL, commands, notes. Never secrets. |
| `include_in` | list | `[]` | Files that get an `@.spwn/AGENT.md` import line, e.g. `CLAUDE.md`. |
| `notes` | string | `""` | Repo-specific guidance appended to the context file, e.g. which test command hits the env. |

The context file matters as much as the tools. Most agents won't call a tool they don't know about, but they do read a file that tells them where the API is and how to reset the database.

## Limits, profiles, integrations, team server

### `limits`

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `max_envs` | int | `8` | Live envs for this repo on this machine. `up` fails past it. |
| `active` | int | `0` | Envs of this repo that may run at once (the env lock, PRD 013). `0` means no cap. With `n ≥ 1`, the rest are parked (services stopped; data, ports, worktree and URL kept) or waiting, and `env_lock` / `spwn lock` hands the slot over. A fork made by a lock holder shares its slot. |
| `lock_idle` | duration | `"30m"` | How long a lock holder may be silent (no verb, MCP call, hook run or proxy request) before its lock is released and its env parked. |
| `idle` | duration | `"4h"` | With no proxy traffic, MCP calls or hook runs: stop services, keep data. Next `up` resumes. |
| `ttl` | duration | `"7d"` | Destroy an env idle this long, unless it is pinned. |
| `cpus` / `memory` | number / string | none | Per-env caps for container services. |

### Profiles

Profiles follow Compose. A service with `profiles: [full]` starts only with `spwn up --profile full` or `SPWN_PROFILE=full`; a service without `profiles` always starts. There is no profile overlay mapping: machine-specific changes go in `spwn.local.yaml`, where `services.<name>: false` disables a service.

### `integrations`

These declare which hosts the repo wires up, so `spwn install` is idempotent and every teammate gets the same setup.

| Key | What `spwn install` does |
| --- | --- |
| `claude_code: true` | Adds `WorktreeCreate` and `WorktreeRemove` hooks to `.claude/settings.json` that call `spwn up --json` and `spwn down`, and registers `spwn mcp` in `.mcp.json`. |
| `herdr: true` | Registers the spwn Herdr plugin: an env per pane, env health in the sidebar. |
| `cursor: true` | Adds setup and teardown commands to Cursor's worktree config. |

### `remote` (reserved for the team server)

The open-source CLI parses this mapping and ignores it unless a server is configured. It is the seam where the paid product attaches, so it is reserved now to keep v1 files forward-compatible.

| Key | Meaning |
| --- | --- |
| `server` | Team server URL. |
| `placement` | `"local"`, `"remote"` or `"auto"`: where `up` runs the env. |
| `pool` | Warm, pre-seeded envs kept ready so `up` is instant. |
| `registry` | Pull golden snapshots from the shared registry instead of building locally. |

## Full example

A Go API and worker with Postgres and Redis, the shape of a typical service repo. New envs fork a seeded golden Postgres, Redis starts cold, and the agent gets a context file and fork tools. Reading `services.postgres` alone tells you its image, port, data and health check.

```yaml
# spwn.yaml — example: Go API + worker, Postgres, Redis
version: 1
name: orders

# ── Host-side lifecycle ──
hooks:
  create:
    - name: go deps
      run: go mod download
      inputs: [go.sum]                        # skipped when go.sum is unchanged
  provision:
    - name: migrate
      run: go run ./cmd/migrate up            # DATABASE_URL comes from env_file
      depends_on: [postgres]                  # postgres starts first; api and worker wait for this hook
      inputs: ["db/migrations/**"]
  post_fork:
    - name: rekey tenants
      run: go run ./cmd/devtools rekey --env {{ env.slug }}
  teardown:
    - name: keep test artifacts
      run: mkdir -p artifacts && cp -r .spwn/logs artifacts/{{ env.slug }}
      on_fail: warn

# ── Services ──
services:
  postgres:
    image: postgres:17
    ports: ["pg:5432/tcp"]
    environment: { POSTGRES_PASSWORD: dev, POSTGRES_DB: orders }
    volumes: ["pgdata:/var/lib/postgresql/data"]
    healthcheck:
      cmd: pg_isready -h 127.0.0.1 -p {{ ports.pg }}    # runs inside the container

  redis:
    image: redis:7
    ports: ["redis:6379/tcp"]
    volumes: ["redisdata:/data"]
    healthcheck: { tcp: redis }

  api:
    run: go run ./cmd/api
    depends_on: [redis]
    secrets: [STRIPE_KEY, SENDGRID_KEY, SESSION_SECRET]
    healthcheck: { http: /healthz, timeout: 90s }
    ports:
      - name: api
        env: PORT                             # api listens on $PORT
      - name: metrics
        proxy: false                          # http, but no preview URL

  worker:
    run: go run ./cmd/worker
    depends_on: [api]
    secrets: [STRIPE_KEY, SENDGRID_KEY]
    healthcheck: { log: worker started }
    profiles: [full]                          # only with `spwn up --profile full`

# ── Volumes ──
volumes:
  pgdata:
    source: snapshot:seeded                   # new envs fork the golden snapshot
    fork: auto                                # zfs/btrfs snapshot, else APFS/reflink clone
    url: "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"
  redisdata:
    fork: empty                               # cache: children start cold

snapshots:
  seeded:
    volumes: [pgdata]
    steps: [go run ./cmd/seed --fixtures db/seeds/dev.yaml]
    inputs: ["db/migrations/**", "db/seeds/**", "cmd/seed/**"]

fork:
  worktree: clone                             # CoW copy incl. build cache, new branch spwn/<slug>

# ── Secrets and env file ──
secrets:
  STRIPE_KEY:
    ref: op://dev/stripe/test-key
  SENDGRID_KEY:
    ref: op://dev/sendgrid/sandbox
  SESSION_SECRET:
    generate: true

env_file:
  environment:
    DATABASE_URL: "{{ volumes.pgdata.url }}"
    REDIS_URL: "redis://127.0.0.1:{{ ports.redis }}/0"
    API_URL: "http://127.0.0.1:{{ ports.api }}"

# ── Agent, limits, integrations ──
agent:
  include_in: [CLAUDE.md]
  notes: |
    Integration tests run against this env: `make test-int` reads .spwn/env.
    Before a risky migration, call env_fork with worktree = "shared" and try it on the copy.

limits:
  max_envs: 6
  idle: 2h

integrations:
  claude_code: true
  herdr: true
```

On `spwn up`, spwn downloads Go modules unless `go.sum` changed, forks `pgdata` from `seeded@<hash>` (built once), and starts Postgres and Redis. Postgres is infra because `migrate` depends on it; the migration runs (a no-op on a fresh golden snapshot), then the API starts, and spwn writes `.spwn/env` and `.spwn/AGENT.md`. The worker starts only under `--profile full`.

## Open questions

- [x] **One env per worktree?** The spec assumes it, which keeps `up` idempotent. Do we need several envs per worktree, for example two test matrices?
- [ ] **Clone pause.** `fork: clone` stops the parent's Postgres for the length of the clone. Measure the pause on a 2 GB data dir on APFS before deciding whether team servers should require ZFS or btrfs.
- [x] **Postgres `template` speed.** Moot: `pg-database` entries were dropped on 2026-11-10 (see Decisions).
- [ ] **devcontainer.json in v1?** Compose interop is in. Reading `devcontainer.json` broadens adoption but doubles the driver surface.
- [ ] **Secrets and agents.** Is "values never reach the agent" right when e2e tests need sandbox keys? `include_secrets` is the only escape hatch today.
- [ ] **`env_create` for agents.** Agents can only fork or reset today. Should they also be able to start an unrelated sibling env?
- [x] **Proxy port.** `80` needs a privileged helper; `8642` puts a port in every URL. Pick one default.
- [x] **Template syntax.** `{{ }}` was chosen to survive inside shell strings. Confirm before v1 freezes.
- [ ] **Open-core line.** The paid seam is `remote`: warm pools, shared snapshot registry, preview URLs with auth. Does a free local golden-snapshot story undercut the registry, or drive adoption toward it?
- [x] **Platforms.** macOS and Linux only for v1, with Windows through WSL?

## Decisions (2026-11-08, technical design)

Recorded while writing `design/001-architecture.md`. Each amends the draft above. Entries before 2026-11-27 use the TOML-era spelling (`[volumes.<name>]` for `volumes.<name>`, `key = value` for `key: value`); the keys are the same.

- **Compose-shaped schema (2026-11-12, user).** The file is reshaped on Docker Compose's structure; the mapping
  from the earlier shape and the six decisions behind it are in
  [`proposal-compose-shape.md`](proposal-compose-shape.md). In short: ports, mounts, environment, secrets, profiles
  and in-container hooks (`post_start`, `pre_stop`) live on the service; `[volumes.<name>]` replaces `[data.<name>]`
  and is mounted Compose-style (`"pgdata:/path"`); `[secrets.<name>]` is one table per secret with the provider in
  the `ref` scheme; `include` replaces `extends` and `[compose]`; `stage` is replaced by `depends_on` plus the rule
  that services no `provision` hook depends on start after provisioning; profiles are additive per service and the
  `[profiles.<name>]` overlay is gone; the env file reaches host processes, not containers; the default protocol
  stays `http`. Earlier decisions below use the pre-reshape names: read `[data.*]` as `[volumes.*]`, `ready` as
  `healthcheck`, `in = "<svc>"` hooks as `post_start`, and `stage = "infra"` as "a service a `provision` hook
  depends on". PRD 014 implemented the shape (2026-11-12).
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
- **The env lock parks, it does not freeze (2026-11-11, PRD 013, user).** `[limits] active` caps the running envs
  of a repo (default `0`, no cap); the rest are parked, stopped with volumes, ports, worktree and URL kept.
  `env_lock` / `env_unlock` and `spwn lock` / `spwn unlock` hand the slot over; a fork by a holder shares its slot.
  Design §10, decision 20.
- **`spwn mcp` speaks MCP's stdio framing with the standard library (2026-11-11, PRD 013).** The official Go SDK is
  allowed but not vendored; the transport is one file and can be swapped without touching the tools (decision 21).
- **Compose services enter the spec from `include` (2026-11-27, PRD 010).** A `.yml`/`.yaml` entry in `include` is
  loaded through compose-go while the TOML layers merge, with every Compose profile enabled so spwn's selection is
  the one mechanism. Its services appear by their Compose names with published ports named automatically
  (`<service>`, then `<service>-<port>`); the Compose `depends_on`, `profiles` and `healthcheck` carry over, and
  `[volumes.<name>]` owners come from the one Compose service that mounts the volume. The earlier `[compose]` table
  and `compose = "<svc>"` key are gone (decision 25).
- **The MCP server serves what is built (2026-11-27, PRD 015).** `tools/list` and AGENT.md's Tools line come from one
  function, so they never disagree. `env_exec` and `env_destroy` are in the table above but not built: neither is
  listed, and `spwn mcp --enable-destroy` lists nothing until `env_destroy` exists (decision 26).
- **The env file is derived state with a marker (2026-11-27, PRD 016).** `.spwn/env` holds exactly what a host
  process receives from spwn plus `[env_file].environment` and the listed `secrets`; it opens with a marker and spwn
  never replaces a file without one. With secrets listed, `up` fails unless git ignores `path`. The file is rewritten
  at every `ready` and removed on `down` (decision 27).
- **YAML file format (2026-11-27, user, PRD 017).** `spwn.yaml` replaces `spwn.toml` and `spwn.local.yaml` replaces
  `spwn.local.toml`; the schema is unchanged. A value that starts with `{{`, or holds `{{` inside a flow-style `{ }` or `[ ]`, is quoted; in block style a later `{{` stays bare. In `include`, a `.yaml`/`.yml`
  file whose name starts with `spwn` is a spwn base, any other is a Compose file, and `.toml` is an error.
