# Proposal: a Compose-shaped `spwn.toml`

> Written when the file was TOML; since PRD 017 (2026-11-27) the file is `spwn.yaml` and the same keys are YAML. The mapping below is unchanged.

**Status:** Folded into [`spwn-yaml-v1.md`](spwn-yaml-v1.md) on 2026-11-12; kept as the record of the mapping and the decisions
Nov 12, 2026

> Accepted and folded into [`spwn-yaml-v1.md`](spwn-yaml-v1.md), which is now the contract. Nothing here is implemented yet. The v1 spec is still a
> draft, so this is a revision of v1, not a `version = 2`.

## Why

Today one Postgres is spread over three tables: `[ports.pg]` declares a port, `[services.postgres]` binds it and
names a data entry, and `[data.pgdata]` points back at the service. A reader has to chase three cross-references to
learn that one container owns one directory on one port, and `spwn check` has to validate each of them.

Docker Compose solves the same problem with one rule: **everything lives inside the service that uses it, and the
only top-level tables are shared resources that a service names.** Compose users already know `services`,
`volumes`, `secrets`, `ports`, `environment`, `healthcheck`, `depends_on`, `profiles` and `include`. This proposal
reuses that vocabulary wherever spwn has the same concept and adds a spwn key only where Compose has nothing:
host processes, forking, snapshots, the preview proxy, the agent surface and env-wide limits.

## Rules

1. A key that means the same thing as a Compose key has the Compose name: `environment` not `env`, `volumes` not
   `data`, `healthcheck` not `ready`, `working_dir` not `cwd`, `stop_grace_period` not `stop_timeout`.
2. Anything a service uses is declared on the service: its ports, its mounts, its environment, its secrets, its
   health check, the hooks that run inside it.
3. A top-level table exists only for something shared or env-wide: `volumes`, `secrets`, `hooks` (host-side
   lifecycle), `env_file`, `snapshots`, `proxy`, `fork`, `agent`, `limits`, `integrations`, `remote`.
4. `run` always means "a command on the host", `command` always means "a command inside the container". The
   driver is still inferred from the keys: `run` is a host process, `image` a container, `url` an external
   dependency, and a service that only exists in an included Compose file is a Compose service.

## Mapping

| Compose | spwn.toml today | Proposed | Note |
| --- | --- | --- | --- |
| `name` | `name` | `name` | Also the Compose project name, `{{ name }}-{{ env.slug }}`. |
| `include` | `extends`, `[compose] files` | `include = [...]` | A `.toml` is a shared spwn base; a Compose file is read exactly as Docker reads it and its services appear by name. |
| `services.<s>` | `[services.<s>]` | `[services.<s>]` | |
| `services.<s>.image` | `image` | `image` | |
| `services.<s>.command` | `command` | `command` | In the container. |
| none | `run` | `run` | spwn-only: a host process in the worktree. |
| `services.<s>.working_dir` | `cwd` | `working_dir` | |
| `services.<s>.environment` | `env` | `environment` | Templates allowed. |
| `services.<s>.ports` | `[ports.<p>]` + `ports = { 5432 = "pg" }` | `ports = ["pg:5432"]` or `[[services.<s>.ports]]` | The top-level `[ports]` table is gone; see below. |
| `services.<s>.volumes` | `data = "<d>"` + `[data.<d>] service, mount` | `volumes = ["pgdata:/var/lib/postgresql/data"]` | Same syntax as Compose. The named volume is declared under `[volumes.pgdata]`. |
| `services.<s>.healthcheck` | `ready = { ... }` | `healthcheck = { ... }` | Keys `http`, `tcp`, `cmd`, `log`, `interval`, `timeout` unchanged; `test` is accepted as an alias of `cmd`. |
| `services.<s>.depends_on` | `depends_on`, `stage` | `depends_on` | May also name a hook. `stage` is gone; see Ordering. |
| `services.<s>.restart` | `restart` | `restart` | |
| `services.<s>.secrets` | `secrets = true` | `secrets = ["STRIPE_KEY"]` | A list of names, least privilege, as in Compose. |
| `services.<s>.profiles` | `[profiles.<name>]` overlay | `profiles = ["full"]` | Compose semantics: a service with profiles starts only when one is selected. |
| `services.<s>.stop_signal` | `stop_signal` | `stop_signal` | |
| `services.<s>.stop_grace_period` | `stop_timeout` | `stop_grace_period` | |
| `services.<s>.cpus`, `mem_limit` | `cpus`, `memory` | `cpus`, `memory` | |
| `services.<s>.post_start` | `[[hooks.provision]] in = "<s>"` | `[[services.<s>.post_start]]` | Runs inside the container after it is healthy; dependents wait for it. |
| `services.<s>.pre_stop` | `[[hooks.teardown]] in = "<s>"` | `[[services.<s>.pre_stop]]` | Runs inside the container before it stops. |
| none | `url` | `url` | spwn-only: an external dependency spwn does not start. |
| `volumes.<v>` | `[data.<d>]` | `[volumes.<v>]` | spwn adds `source`, `fork`, `quiesce`, `path`, `url`, `kind`. |
| `secrets.<k>.environment` / `.file` | `[secrets] provider, refs, generate` | `[secrets.<k>]` with `environment`, `file`, `ref` or `generate` | One table per secret, as in Compose. |
| none | `[[hooks.<point>]]` | `[[hooks.<point>]]` | spwn-only: host-side lifecycle hooks. `in` is gone (use `post_start`); `depends_on` is added. |
| none | `[env_file]` | `[env_file]` | spwn-only: the file spwn *writes* for the shell, tests and agent. `vars` becomes `environment`, `include_secrets` becomes `secrets = [...]`. |
| none | `[snapshots.<n>]` | `[snapshots.<n>]` | `data` becomes `volumes`. |
| none | `[proxy]`, `[fork]`, `[agent]`, `[limits]`, `[integrations]`, `[remote]` | unchanged | Env-wide, no owning service. |
| `networks`, `configs`, `build`, `develop` | none | none | Not in scope for spwn. |

Removed top-level tables: `ports`, `data`, `profiles`, `compose`, and the `extends` key. Everything they held now
lives on a service, under `volumes`, or in `include`.

## The pieces in detail

### Ports

A port belongs to the service that listens on it. The short form mirrors Compose's `HOST:CONTAINER`, with the
spwn port name standing in for the host port spwn allocates:

```toml
[services.postgres]
ports = ["pg:5432/tcp"]        # name:container-port[/protocol]

[services.web]
ports = ["web"]                # a host process: no container port, it reads $WEB_PORT
```

The long form takes the same keys as before, plus Compose's `target`:

```toml
[[services.api.ports]]
name = "api"
env = "PORT"                   # exported as $PORT instead of $API_PORT

[[services.api.ports]]
name = "metrics"
proxy = false                  # http, but no preview URL
```

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `name` | string | required | Port name, unique across the file. `{{ ports.<name> }}` and `SPWN_PORT_<NAME>` use it. |
| `target` | int | none | Container port (container and Compose services). |
| `protocol` | `"http"` \| `"tcp"` | `"http"` | Only `http` ports get a proxy route. |
| `env` | string | `<NAME>_PORT` | Env var the host port is exported as. |
| `proxy` | string \| `false` | port name | Route name for the preview URL; `false` hides it. |
| `offset` | int | declaration order | Fixed position in the env's port block. |

Port names stay globally unique so templates, `SPWN_PORT_<NAME>` and readiness checks (`tcp = "pg"`) are
unchanged. Allocation (one block per env, fixed offsets) is unchanged.

### Volumes

A volume is declared once at the top level and mounted by the service that owns it, exactly as in Compose:

```toml
[services.postgres]
volumes = ["pgdata:/var/lib/postgresql/data"]      # named volume
# volumes = ["./fixtures:/fixtures:ro"]            # bind mount, passed through as in Compose

[volumes.pgdata]
source = "snapshot:seeded"
url = "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"
```

`[volumes.<name>]` takes the keys `[data.<name>]` had, minus `service` and `mount`, which the service's `volumes`
entry now supplies: `kind` (`dir`, default, or `sqlite`), `path`, `source`, `fork`, `quiesce`, `url`. A named
volume with no `[volumes.<name>]` table gets the defaults (empty, `fork = "auto"`), so the Compose habit of
declaring `volumes: pgdata:` with nothing under it works.

The owner is the one service that mounts the volume. Two services mounting the same forkable volume is a
`spwn check` error, as it is for the current `service` key. A host process lists a volume with no target
(`volumes = ["pgdata"]`) and reaches it through `{{ volumes.pgdata.path }}`.

Templates move from `{{ data.<name>.* }}` to `{{ volumes.<name>.* }}`.

### Ordering, without `stage`

Compose orders services with `depends_on` and health checks. spwn adds hooks to the same graph:

- A service `depends_on` other services and may also name a host hook by its `name`.
- A host hook `depends_on` services, which must be healthy before it runs.
- A service's `post_start` hooks run inside it after its health check passes; anything that depends on the
  service waits for them too.

`stage = "infra"` is gone. Its safety net is kept by one default: **a service that a `provision` hook depends on
starts before that hook; every other service starts after all `provision` hooks have finished.** So the full
example below behaves as it does today without naming a stage: `migrate` depends on `postgres`, so Postgres is
infra by inference, and `api` and `worker` wait for the migration. A service that says nothing waits for
provisioning, which is the safe default. A service that must start alongside infra without any hook needing it
is listed in a `provision` hook's `depends_on` anyway; that is the one case where the inference needs a nudge.

Hook points are unchanged (`create`, `provision`, `ready`, `pre_fork`, `post_fork`, `pre_snapshot`, `post_reset`,
`teardown`), and they still bracket the same internal steps. `in` is removed; a hook that runs inside a container
is a `post_start` (or `pre_stop`) on that service.

### Secrets

One table per secret, like Compose's top-level `secrets:`. The source is one of:

| Key | Meaning |
| --- | --- |
| `environment` | Read this variable from the invoking shell. Default when the table is empty: the secret's own name. |
| `file` | Read the key of the same name from this dotenv file. |
| `ref` | A provider reference; the scheme picks the provider: `op://`, `doppler://`, `infisical://`, `vault://`, or `cmd:<command>` for anything else. |
| `generate` | `true`: a fresh random value per env. |
| `required` | Default `true`: fail `up` when it does not resolve. |

```toml
[secrets.STRIPE_KEY]
ref = "op://dev/stripe/test-key"

[secrets.SESSION_SECRET]
generate = true

[secrets.GITHUB_TOKEN]            # from $GITHUB_TOKEN in the invoking shell
```

A service or hook lists the names it may see: `secrets = ["STRIPE_KEY", "SESSION_SECRET"]`. Values still live
only in memory and never reach the agent.

### Environment variables, in three places instead of five

| Where | Who sees it | Written how |
| --- | --- | --- |
| Automatic `SPWN_*` and port vars | everything | nothing to write |
| `services.<s>.environment`, `hooks.*.environment` | that process | `environment = { KEY = "value" }` |
| `[env_file]` | the worktree: the shell, tests, the agent, host hooks and `run` services | `[env_file] environment = { ... }` |

Containers receive only their own `environment`, their listed `secrets` and the automatic vars, exactly as in
Compose. Host processes (`run` services and host hooks) also receive the env file, because they run in the
worktree like the shell does. A container that needs `DATABASE_URL` declares it. Precedence, later wins: automatic
vars, env file (host processes only), the process's own `environment`, its secrets.

`[env_file]` keeps `path` and `format`; `vars` is renamed `environment` and `include_secrets` becomes a list,
`secrets = ["STRIPE_KEY"]`, so the same two words mean the same thing everywhere.

### Profiles and overrides

Profiles follow Compose: `profiles = ["full"]` on a service means it starts only with `spwn up --profile full` or
`SPWN_PROFILE=full`. A service without `profiles` always starts. The `[profiles.<name>]` overlay table is gone;
machine-specific overrides go in `spwn.local.toml`, which plays the role of `compose.override.yml`, and
`services.<s> = false` there still disables a service.

### Including Compose files

`include = ["docker-compose.yml"]` loads the file with compose-go exactly as Docker does. Its services appear under
their Compose names; `[services.<s>]` in `spwn.toml` may add spwn-only keys to one of them, and `[volumes.<v>]`
adds fork settings to a Compose named volume. Published ports are remapped into the env's block and named after
the service (`db`, or `db-5433` for a second one). The user's Compose file is never edited. This replaces the
`[compose]` table and the `compose = "<service>"` key; details belong to PRD 010.

## Examples

### Minimal

```toml
version = 1

[[hooks.create]]
run = "npm ci"

[services.web]
run = "npm run dev"
ports = [{ name = "web", env = "PORT" }]
healthcheck = { http = "/" }
```

### Full example, migrated

```toml
# spwn.toml — example: Go API + worker, Postgres, Redis
version = 1
name = "orders"

# ── Host-side lifecycle ──
[[hooks.create]]
name = "go deps"
run = "go mod download"
inputs = ["go.sum"]                       # skipped when go.sum is unchanged

[[hooks.provision]]
name = "migrate"
run = "go run ./cmd/migrate up"           # DATABASE_URL comes from [env_file]
depends_on = ["postgres"]                 # postgres starts first; api and worker wait for this hook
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
image = "postgres:17"
ports = ["pg:5432/tcp"]
environment = { POSTGRES_PASSWORD = "dev", POSTGRES_DB = "orders" }
volumes = ["pgdata:/var/lib/postgresql/data"]
healthcheck = { cmd = "pg_isready -h 127.0.0.1 -p {{ ports.pg }}" }

[services.redis]
image = "redis:7"
ports = ["redis:6379/tcp"]
volumes = ["redisdata:/data"]
healthcheck = { tcp = "redis" }

[services.api]
run = "go run ./cmd/api"
depends_on = ["redis"]
secrets = ["STRIPE_KEY", "SENDGRID_KEY", "SESSION_SECRET"]
healthcheck = { http = "/healthz", timeout = "90s" }

[[services.api.ports]]
name = "api"
env = "PORT"                              # api listens on $PORT

[[services.api.ports]]
name = "metrics"
proxy = false                             # http, but no preview URL

[services.worker]
run = "go run ./cmd/worker"
depends_on = ["api"]
secrets = ["STRIPE_KEY", "SENDGRID_KEY"]
healthcheck = { log = "worker started" }
profiles = ["full"]                       # only with `spwn up --profile full`

# ── Volumes ──
[volumes.pgdata]
source = "snapshot:seeded"                # new envs fork the golden snapshot
fork = "auto"                             # zfs/btrfs snapshot, else APFS/reflink clone
url = "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"

[volumes.redisdata]
fork = "empty"                            # cache: children start cold

[snapshots.seeded]
volumes = ["pgdata"]
steps = ["go run ./cmd/seed --fixtures db/seeds/dev.yaml"]
inputs = ["db/migrations/**", "db/seeds/**", "cmd/seed/**"]

[fork]
worktree = "clone"

# ── Secrets and env file ──
[secrets.STRIPE_KEY]
ref = "op://dev/stripe/test-key"

[secrets.SENDGRID_KEY]
ref = "op://dev/sendgrid/sandbox"

[secrets.SESSION_SECRET]
generate = true

[env_file]
environment = { DATABASE_URL = "{{ volumes.pgdata.url }}", REDIS_URL = "redis://127.0.0.1:{{ ports.redis }}/0", API_URL = "http://127.0.0.1:{{ ports.api }}" }

# ── Agent, limits, integrations ──
[agent]
include_in = ["CLAUDE.md"]
notes = """
Integration tests run against this env: `make test-int` reads .spwn/env.
Before a risky migration, call env_fork with worktree = "shared" and try it on the copy.
"""

[limits]
max_envs = 6
idle = "2h"

[integrations]
claude_code = true
herdr = true
```

### bench-world, migrated

```toml
version = 1
name = "bench-world"

[services.postgres]
image = "postgres:17"
ports = ["pg:5432/tcp"]
environment = { POSTGRES_HOST_AUTH_METHOD = "trust" }
volumes = ["pgdata:/var/lib/postgresql/data"]
healthcheck = { cmd = "pg_isready -q -h 127.0.0.1 -U postgres -p {{ ports.pg }}", timeout = "120s" }

[[services.postgres.post_start]]
name = "create bench db"
command = "psql -q -U postgres -tc \"select 1 from pg_database where datname = 'bench'\" | grep -q 1 || createdb -U postgres bench"
inputs = ["spwn.toml"]

[[services.postgres.post_start]]
name = "pgbench init"
command = "pgbench -q -i -s ${BENCH_SCALE:-140} -U postgres bench"
inputs = ["spwn.toml"]

[services.redis]
image = "redis:7"
command = "redis-server --appendonly yes"
ports = ["redis:6379/tcp"]
volumes = ["redisdata:/data"]
healthcheck = { tcp = "redis" }

[services.api]
image = "nginx:1.27-alpine"
ports = ["api:80"]
volumes = ["uploads:/usr/share/nginx/html"]

[[services.api.post_start]]
name = "uploads"
command = "echo bench-world > {{ volumes.uploads.path }}/index.html && for i in $(seq 1 1000); do head -c 100000 /dev/urandom > {{ volumes.uploads.path }}/upload-$i.bin; done"
inputs = ["spwn.toml"]

[services.load]
image = "postgres:17"
depends_on = ["postgres"]
command = "sh -c '[ -n \"$SPWN_PARENT_ID\" ] && exec sleep 86400; until pg_isready -q -h {{ services.postgres.host }} -U postgres; do sleep 0.2; done; exec pgbench -n -c 2 -T 86400 -h {{ services.postgres.host }} -U postgres bench'"

[volumes.pgdata]
source = "snapshot:seeded"
url = "postgres://postgres@127.0.0.1:{{ ports.pg }}/bench?sslmode=disable"

[volumes.redisdata]

[volumes.uploads]
source = "snapshot:seeded"

[snapshots.seeded]
volumes = ["pgdata", "uploads"]
inputs = ["spwn.toml"]

[fork]
worktree = "shared"
```

Three `[data.*]` tables with back-references and three `in = "..."` hooks become mounts and `post_start` entries
on the services that own them. Reading `[services.postgres]` alone now tells you its image, port, data and seeding.

## Decisions (2026-11-12, user)

Each was put to the user with its alternative; the chosen option is first.

1. **Ordering: `depends_on` plus the provision default; `stage` is dropped.** Services a `provision` hook depends
   on start before it; every other service waits until all `provision` hooks finish. Rejected: keeping `stage` as
   an explicit key, and pure Compose semantics with no implicit wait (a forgotten `depends_on` would start the API
   before migrations).
2. **The env file reaches host processes only.** The shell, tests, the agent, host hooks and `run` services
   receive `[env_file]`; containers receive only their own `environment`, listed `secrets` and the automatic
   `SPWN_*` vars, as in Compose. Rejected: injecting it everywhere (today), and injecting it nowhere.
3. **Profiles are additive, per service.** `profiles = ["full"]` on a service means it starts only when that
   profile is selected. The `[profiles.<name>]` overlay is removed; `spwn.local.toml` is the override file.
4. **Secret providers come from the `ref` scheme** (`op://`, `doppler://`, `infisical://`, `vault://`,
   `cmd:<command>`); `environment`, `file` and `generate` cover the rest. No reserved `default` table.
5. **`include = [...]` replaces `[compose]`** and the per-service `compose = "<svc>"` key. PRD 010 and PRD 011
   are to be written against this shape.
6. **Default protocol stays `http`.** A port gets a preview URL unless it says `/tcp`.

## Migration cost

- **Spec:** rewrite the tables above into `spwn-yaml-v1.md`; the lifecycle, fork strategies, snapshots, proxy,
  agent and limits sections are untouched.
- **Parser (`internal/config`, PRD 001):** new decoder for `services.*.ports`, `services.*.volumes`,
  `services.*.post_start`, `[volumes]`, `[secrets.<k>]`, `include`, `profiles`; the internal `Spec` struct can keep
  flat `Ports` and `Data` maps with an owner field, so the engine and drivers change little.
- **Engine:** `stage` inference from the dependency graph; env-file scoping; secrets as a per-target list.
- **Fixtures and docs:** the full example, `testdata/bench-world/spwn.toml`, every `internal/config/testdata`
  fixture, PRDs 002 to 009 where they quote keys.
- **Timing:** before PRD 010 and PRD 011 land, since both map Compose files onto services and are cheaper to write
  once against the final shape.
