# 014: Compose-shaped `spwn.yaml` schema

**Status:** In progress
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-12
**Requirements:** R1 (the parser and `spwn check` implement the contract); behaviour changes under R3 (start order
replaces stages), R5 (`[volumes.*]` replaces `[data.*]`), R8 (hooks: `depends_on`, `post_start`, `pre_stop`) and
R16 (container environment scoping); schema only, no new runtime, for R20 (`[secrets.<name>]`) and R22 (per-service
`profiles`, `include`)
**Related:** [spec](../spec/spwn-yaml-v1.md) (the contract, reshaped 2026-11-12);
[proposal-compose-shape.md](../spec/proposal-compose-shape.md) (mapping from the earlier shape and the six
decisions); [design §9 `config`, §10 decision 22](../../design/001-architecture.md); supersedes the schema parts of
[001](001-spwn-toml-parser.md); changes behaviour described in [002](002-foreground-env-lifecycle.md),
[003](003-data-entries.md), [004](004-golden-snapshots-and-reset.md), [006](006-container-driver.md); must land
before [010](010-compose-driver.md) and [011](011-spwn-init.md) are written

## Summary

Move the parser, the engine, every fixture and the earlier PRDs from the first `spwn.toml` shape (`[ports.*]`,
`[data.*]`, `stage`, `ready`, `in`, one `[secrets]` table) to the Compose-shaped contract the spec now defines:
everything a service uses is declared on the service, top-level keys exist only for shared or env-wide things,
and Compose key names are used wherever the concept matches. Files in the earlier shape fail `spwn check` with a
diagnostic that names the old key and its replacement.

## Problem / motivation

The user reshaped the spec on 2026-11-12 (design §10, decision 22; the six decisions in
[`proposal-compose-shape.md`](../spec/proposal-compose-shape.md)). The code still implements the earlier shape:
`internal/config` decodes `[ports.*]`, `[data.*]`, `stage`, `ready`, `in`, `env`, `cwd`, `stop_timeout`,
`secrets = true`, `[env_file] vars` and `include_secrets`, and the engine orders services by `stage`. The spec's
own minimal and full examples no longer pass `spwn check`, and `testdata/bench-world/spwn.yaml` is in the old
shape. PRDs 010 (Compose driver) and 011 (`spwn init`) both map Compose files onto services and are cheaper to
write once against the final shape, so this migration goes first.

Overview workflow 1 ("adopt in an existing repo within 15 minutes") is the reason for the reshape: a Compose user
should recognise `services`, `ports`, `volumes`, `environment`, `healthcheck`, `depends_on`, `profiles` and
`include` and read one `services.postgres` mapping to learn its image, port, data, health check and seeding,
instead of chasing three cross-referenced mappings.

## User stories

- As a **tech lead** who knows Compose, I want `spwn.yaml` to use the Compose names and put everything a service
  needs on that service, so that I can write and review it without learning a second vocabulary.
- As a **tech lead** with a `spwn.yaml` in the earlier shape, I want `spwn check` to tell me, for each old key,
  what it became, so that I can migrate the file in one pass.
- As an **agent**, I want a container to receive only the environment its service declares, so that a forgotten
  `DATABASE_URL` is a visible error and not a value smuggled in from the env file.
- As a **spwn developer**, I want the internal `config.Spec` to keep flat port and volume maps with an owner
  field, so that the engine and drivers change little while the file changes a lot.

## Requirements

### Functional

**Parser (`internal/config`)**

- **FR-1: Top-level keys.** The accepted top-level keys are `version`, `name`, `include`, `shell` and the mappings
  `services`, `volumes`, `secrets`, `hooks`, `env_file`, `snapshots`, `proxy`, `fork`, `agent`, `limits`,
  `integrations`, `remote`. `ports`, `data`, `profiles`, `compose` and `extends` are no longer keys; see FR-13.
- **FR-2: `services.<name>.ports`.** An array. Each element is either the short string `name[:target][/protocol]`
  (`"pg:5432/tcp"`, `"api:80"`, `"web"`) or a mapping with `name` (required), `target`, `protocol` (`http` default,
  `tcp`), `env` (default `<NAME>_PORT`), `proxy` (route name or `false`) and `offset`. Both flow style
  (`ports: [{ name: web, env: PORT }]`) and block-style list items decode alike. Port names
  stay unique across the whole file; `env` names and route names stay unique as today. Block size, offsets and
  allocation are unchanged (PRD 002 FR-4, FR-5). A `target` is required on a container service's port and is an
  error on a `run` service's port; an `external` service has no ports.
- **FR-3: `services.<name>.volumes`.** An array of Compose short-syntax strings. `"<volume>:<path>[:ro]"` mounts the
  named volume `<volume>` at `<path>` in a container service; `"<volume>"` with no path is a named volume a `run`
  service reaches through `{{ volumes.<volume>.path }}`; a source that starts with `/`, `./` or `../` is a bind
  mount passed through to the driver unchanged (container services only). The service that mounts a named volume
  is its owner. Two services mounting the same named volume is an error; a `volumes.<name>` mapping that no service
  mounts is an error; a path on a `run` service's named volume is an error.
- **FR-4: `volumes.<name>`.** Keys: `kind` (`dir` default, `sqlite`), `path`, `source` (`empty` default or
  `snapshot:<name>`), `fork`, `quiesce`, `url`, with the same values and defaults `[data.<name>]` had. A named
  volume used by a service with no `volumes.<name>` mapping gets every default, so `volumes: ["cache:/data"]`
  alone is valid. `service` and `mount` are not keys: they come from the owner's `volumes` entry (FR-3).
  `[snapshots.<name>] data` becomes `volumes`; its default is every named volume.
- **FR-5: Renamed service and hook keys.** On services: `environment` (was `env`), `healthcheck` (was `ready`;
  `test` is accepted as an alias of `cmd`), `working_dir` (was `cwd`), `stop_grace_period` (was `stop_timeout`).
  On host hooks: `environment` (was `env`), `working_dir` (was `cwd`), plus a new `depends_on` list. `secrets` on a
  service, a host hook, a `post_start`/`pre_stop` entry and `env_file` is a list of secret names (was a bool;
  `[env_file]` had `include_secrets`). `[env_file] vars` becomes `environment`. Defaults are unchanged.
- **FR-6: `post_start` and `pre_stop`.** Entries of `services.<name>.post_start` and `services.<name>.pre_stop` take
  `command` (required), `name` (derived from `command`), `environment`, `inputs`, `timeout` (10m), `on_fail`
  (`abort`), `secrets`. They are accepted only on container and Compose services; on a `run` or `external` service
  they are an error that points at a `provision` hook with `depends_on`. Host hooks no longer take `in`.
- **FR-7: `secrets.<NAME>`.** One mapping per secret with `environment` (default: the secret's own name), `file`,
  `ref`, `generate` (bool), `required` (default `true`). Exactly one source among `environment`, `file`, `ref`,
  `generate` may be set explicitly; a bare key with no value means `environment: <NAME>`. `ref` must use one of the
  schemes `op://`, `doppler://`, `infisical://`, `vault://` or `cmd:`; anything else is an error listing them.
  Secret names follow the env-var name rule. A `secrets` list anywhere may name only declared secrets.
- **FR-8: `include`.** A list of paths relative to the file that lists them. A spwn base (a `spwn*.yaml` since PRD 017; a `.toml` at the time) is
  merged before the including file (mappings merge key by key, lists append, `services.<name>: false`
  disables, later wins) with a `keypath → {file, line}` side table, so every diagnostic names the file and line of
  the layer that set the value (design §9 `config`). Includes may nest; a cycle is an error. A `.yml`/`.yaml` entry
  is an error: "Compose includes arrive with PRD 010 (R4)". The `[compose]` table and the per-service `compose`
  key are gone (FR-13).
- **FR-9: `profiles`.** `services.<name>.profiles` is a list of names. `config.LoadOptions.Profiles` (replacing the
  single `Profile`, which today is an error) selects profiles; a service with a non-empty `profiles` list whose
  names are all unselected is dropped from the typed spec the way a disabled service is, and references to it from
  always-on services (`depends_on`, a hook's `depends_on`, `snapshots.*.services`, `agent.exec_services`) are
  errors, as in Compose. The `[profiles.<name>]` overlay table is gone.
- **FR-10: Templates.** The `volumes` namespace replaces `data`: `{{ volumes.<name>.path }}` always, and
  `{{ volumes.<name>.url }}` when the volume sets `url`. `{{ secrets.<NAME> }}` is allowed only in a string that
  belongs to a target whose `secrets` list contains `<NAME>`: a service, a host hook, a `post_start`/`pre_stop`
  entry, or `env_file.environment`. `{{ name }}` is no longer context-only for `compose.project` (there is no
  such key). Everything else in PRD 001 FR-10 stands.
- **FR-11: Cross-references and graph checks.** `depends_on` on a service names a service or a `provision` hook by
  `name`; `depends_on` on a hook names services. A `depends_on` on a `create` hook is an error (no service runs
  yet). The combined graph of services and `provision` hooks (FR-14) has no cycles. `healthcheck.tcp` names a port
  of the file; a path-only `healthcheck.http` requires an `http` port on that service (the spec: "a path uses the
  service's first `http` port"). `snapshots.*.volumes`, `snapshots.*.services`, `snapshots.*.from`,
  `source: snapshot:<name>`, `agent.exec_services` are checked as today.
- **FR-12: Defaults recorded in the typed spec.** Every default in the spec's tables is applied, as PRD 001 FR-3
  requires, including the new ones: port `protocol: http`, volume `kind: dir`, secret `required: true`,
  `env_file.secrets: []`, `snapshots.<name>.services` = the owners of the captured volumes plus everything they
  depend on (transitively).
- **FR-13: Diagnostics for the earlier shape.** Every key of the earlier shape produces one error that names the
  old key and its replacement, placed at the old key's line, instead of the generic "unknown key" message. The
  full table is under Interface. A file in the earlier shape reports every such key in one pass (PRD 001 NFR-3).

**Engine (`internal/engine`)**

- **FR-14: Start order without `stage`.** `up` builds one dependency graph of the non-external services and the
  `provision` hooks. Edges: a service → each entry of its `depends_on` (service or hook); a `provision` hook → each
  service in its `depends_on`; `provision` hook *i* → hook *i−1* (file order is kept); and every service that no
  `provision` hook depends on, directly or through other services' `depends_on`, → the last `provision` hook. Nodes
  start when all their edges are satisfied; independent nodes start concurrently; a service counts as satisfied
  when its health check has passed and its `post_start` entries have run. With no `provision` hooks the graph is
  `depends_on` alone. Stop order on `down` is the reverse of the start order. The registry states stay `starting`
  → `provisioning` → `starting` → `running`; `provisioning` covers the span from the first `provision` hook to the
  last.
- **FR-15: `post_start` and `pre_stop` execution.** `post_start` entries run inside the container through the
  driver's exec, in file order, after the health check passes and before anything that depends on the service
  starts, with `inputs` hashes stored in the data root like `provision` hashes so they travel with forks, snapshots
  and resets (PRD 003 decision). `pre_stop` entries run before the container stops on `down`, after `teardown`
  hooks. Both render templates from inside the container (PRD 006 FR-9).
- **FR-16: Environment scoping.** A container service's environment is: the automatic variables (`SPWN_ENV_ID`,
  `SPWN_ENV_SLUG`, `SPWN_PARENT_ID`), `SPWN_PORT_<NAME>` and the `env` variable for each port the service itself
  declares (container-side values), the service's `environment`, its listed secrets; later wins. It does not
  receive `env_file.environment`. A `run` service and a host hook receive the caller's environment, the
  automatic variables, every port's variables, `env_file.environment`, their own `environment`, their listed
  secrets. `.spwn/env` is written as today and includes `env_file.secrets` values when listed.
- **FR-17: Secrets as per-target lists.** `up` resolves each `secrets.<NAME>` with `environment` from the
  caller's environment and `generate` to a fresh value per env, as today's `env` provider does. A secret with
  `file` or `ref` is parsed and validated but refused by `up` with "arrives with R20", as other providers are
  today. A target receives exactly the secrets its `secrets` list names, no others. Values still never reach disk,
  `context.json`, logs or MCP.
- **FR-18: Volumes.** Materialize, fork, snapshot, reset, quiesce and `status` work on `volumes.<name>` exactly as
  they do on `[data.*]` today, with the owner and mount read from the owning service's `volumes` entry. Bind
  mounts in `volumes` pass through to the container driver as today. User-facing output (`status`,
  `status --json`, AGENT.md, MCP `env_status`) says "volumes"; the registry's on-disk field names are unchanged.
- **FR-19: Golden snapshot identity.** The snapshot id (PRD 004 FR-1) covers the `post_start` entries of the
  snapshot's services in place of `provision` hooks with `in`, and `provision` hooks with their `depends_on`.
  Captured volume definitions hash as today (name, kind, owner, mount).
- **FR-20: Profiles at `up`.** `spwn up --profile <name>` (repeatable) and `SPWN_PROFILE` (comma-separated) select
  profiles; the selection is recorded in the env and reused by re-`up`, `fork` and resume. An unknown profile is an
  error listing the profiles the file declares. Volumes owned by an unselected service are not materialized.

**Fixtures, docs and earlier PRDs**

- **FR-21: Fixtures.** `testdata/bench-world/spwn.yaml`, `internal/config/testdata/{minimal,full,check_mixed}.yaml`
  and `check_mixed.golden.json`, and every inline `spwn.yaml` in tests (`internal/config/config_test.go`,
  `internal/engine/*_test.go`, `internal/daemon/*_test.go`, `internal/mcp/daemon_test.go`,
  `cmd/spwn/*_e2e_test.go`) are rewritten in the new shape. The old `full.toml` is kept as
  `internal/config/testdata/legacy_full.yaml` (`legacy_full.toml` until PRD 017) with a golden diagnostics file, as the fixture for FR-13.
- **FR-22: Earlier PRDs and the design doc.** The file examples and the key names quoted in PRDs 001 to 009 are
  updated to the new shape, with one note per PRD saying the schema moved with 014 (see "Which PRDs change" under
  Interface). `design/001-architecture.md` §9 rows `config`, `hooks`, `agentctx`, the `compose` row in §5, and the
  `in = "<service>"` and `[data.*]` mentions in §1 and §6 are updated.

### Non-functional

- **NFR-1:** `spwn check` on the spec's full example stays under 100 ms (PRD 001 NFR-2); all diagnostics in one
  pass (NFR-3).
- **NFR-2:** No new dependencies. `include` of Compose files, and therefore `compose-go`, is PRD 010.
- **NFR-3:** The registry's on-disk format (`envs/<id>.json`, field `data`, `data_root`) is unchanged; envs recorded
  before the migration are still read, adopted and torn down by the new binary. `doctor` needs no new finding.
- **NFR-4:** Golden snapshot ids change at most once for a given file (FR-19). After the migrated bench-world has
  built its snapshot once, re-`up` reuses it.
- **NFR-5:** `go test ./...` runs with no Docker; container behaviour (FR-15, FR-16) is tested against the
  `drivertest` fake runtime, and once against real Docker under `-tags integration_docker`.
- **NFR-6:** Secret values never appear in diagnostics, `context.json`, logs, `status` or MCP output, as today.

## Interface

### Schema in one view

```yaml
version: 1
name: orders
include: [spwn.base.yaml]                 # a spwn*.yaml is a base; any other .yaml is a Compose file (PRD 010)

hooks:
  provision:
    - name: migrate
      run: go run ./cmd/migrate up        # host; gets env_file
      depends_on: [postgres]              # postgres starts first; everything else waits for this hook
      inputs: ["db/migrations/**"]

services:
  postgres:
    image: postgres:17
    ports: ["pg:5432/tcp"]                # name:target[/protocol]
    environment: { POSTGRES_PASSWORD: dev }
    volumes: ["pgdata:/var/lib/postgresql/data"]
    healthcheck:
      cmd: pg_isready -h 127.0.0.1 -p {{ ports.pg }}
    post_start:                           # inside the container, after healthy, before dependents
      - command: createdb -U postgres orders || true
        inputs: [spwn.yaml]

  api:
    run: go run ./cmd/api
    ports: [{ name: api, env: PORT }]
    secrets: [STRIPE_KEY]
    healthcheck: { http: /healthz }
    profiles: []                          # always on; [full] = only with --profile full

volumes:
  pgdata:
    source: snapshot:seeded
    url: "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"

secrets:
  STRIPE_KEY:
    ref: op://dev/stripe/test-key         # parsed now, resolved with R20

env_file:
  environment:
    DATABASE_URL: "{{ volumes.pgdata.url }}"
  secrets: []
```

The authoritative tables are in the [spec](../spec/spwn-yaml-v1.md).

### `spwn check` on a file in the earlier shape

Each row is one error at the old key's position. `<svc>`, `<n>`, `<d>` are filled from the file. The old-key column keeps the TOML-era spelling the earlier shape was written in (history); the messages are phrased in YAML since PRD 017.

| Old key | Message (after `error: <key>:`) |
| --- | --- |
| `[ports.<n>]` | ports moved onto services: declare `ports: ["<n>"]` (or a `ports` list entry with `name: <n>`) on the service that listens on it |
| `services.<svc>.ports = { 5432 = "<n>" }` (table) | is now a list: `ports: ["<n>:5432"]` |
| `[data.<d>]` | is now `volumes.<d>`, mounted by its service with `volumes: ["<d>:<mount>"]`; `service` and `mount` move to that entry |
| `services.<svc>.data = "<d>"` | is now `volumes: ["<d>:<mount>"]` (or `["<d>"]` for a host process) |
| `services.<svc>.stage` | was removed; a service a `provision` hook `depends_on` starts before provisioning, every other service after it |
| `services.<svc>.ready` | is now `healthcheck` |
| `services.<svc>.env`, `hooks.*.env` | is now `environment` |
| `services.<svc>.cwd`, `hooks.*.cwd` | is now `working_dir` |
| `services.<svc>.stop_timeout` | is now `stop_grace_period` |
| `services.<svc>.secrets = true`, `hooks.*.secrets = true` | is now a list of secret names: `secrets: [NAME]` |
| `services.<svc>.compose = "<s>"` | Compose services come from `include: [docker-compose.yml]` (PRD 010) |
| `hooks.<point>[i].in = "<svc>"` | was removed; a command inside a container is a `services.<svc>.post_start` entry (or `pre_stop` for teardown) |
| `[compose]` | is now `include: [docker-compose.yml]` |
| `extends` | is now `include` |
| `[profiles.<n>]` | profile overlays were removed; put `profiles: [<n>]` on each service of the profile, or use spwn.local.yaml |
| `[secrets] provider` / `refs` / `generate` / `file` / `run` / `required` | is now one mapping per secret: `secrets.NAME` with `environment`, `file`, `ref` or `generate` |
| `[env_file] vars` | is now `environment` |
| `[env_file] include_secrets` | is now a list: `secrets: [NAME]` |
| `[snapshots.<n>] data` | is now `volumes` |
| `{{ data.<d>.path }}`, `{{ data.<d>.url }}` (templates) | is now `{{ volumes.<d>.path }}` / `{{ volumes.<d>.url }}` |

The existing "did you mean" suggestion still applies to keys not in this table.

### CLI

```bash
spwn check                                # unchanged; see the table above for earlier-shape files
spwn up --profile full --profile debug    # select profiles; SPWN_PROFILE=full,debug is the same
spwn status                               # "volumes" replaces "data" in the human and --json output
```

### Internal `Spec` (recommendation, not a contract)

Keep the flat maps the engine already reads and add the owner, so drivers and the data layer change little:

- `Spec.Ports []Port` stays; `Port` gains `Service string` (owner) and `Target int` (container port, 0 for a host
  process). `Service.PortMap map[int]string` stays as a resolved field filled from the owner's ports, so
  `engine/container.go` is unchanged.
- `Spec.Data map[string]*Data` becomes `Spec.Volumes map[string]*Volume`; `Volume` keeps `Service` (owner) and
  `Mount`, filled from the owner's `volumes` entry, so `engine/data.go`, `engine/fork.go`, `engine/snapshot.go`
  and `internal/data` change only by the rename. `Service.Data string` is dropped (derive from `Volumes`);
  `Service.Volumes []string` holds bind mounts only.
- `Service`: `Stage` removed; `Ready` → `Healthcheck`; `Env` → `Environment`; `Cwd` → `WorkingDir`;
  `StopTimeout` → `StopGracePeriod`; `Secrets bool` → `[]string`; new `Profiles []string`,
  `PostStart, PreStop []ServiceHook`.
- `Hook`: `In` removed; `Cwd` → `WorkingDir`; `Env` → `Environment`; `Secrets bool` → `[]string`; new `DependsOn`.
- `Spec.Secrets Secrets` → `map[string]*Secret{Environment, File, Ref, Generate, Required}`.
- `EnvFile`: `Vars` → `Environment`; `IncludeSecrets bool` → `Secrets []string`.
- `Spec.Compose`, `Spec.Profiles`, `Stage` and `Profile` are removed; `Spec.Include []string` and
  `Spec.Profiles []string` (the names the file declares) are added.
- `drivers.Service.StopTimeout` and `hooks.Hook.Secrets` are internal and may keep their names.

### Files and packages touched (inventory, read 2026-11-12)

| Area | Files | What changes |
| --- | --- | --- |
| Parser | `internal/config/spec.go`, `schema.go` (708 lines: `decodePorts`, `decodeServices`, `portMap`, `decodeCompose`, `decodeData`, `decodeSecrets`, `decodeEnvFile`, `decodeProfiles`), `validate.go` (cross-references, `checkTemplates` scopes), `config.go` (`topLevelKeys`, `LoadOptions`, `checkLocal`), `positions.go` (multi-file side table for `include`) | New decoder, merge, diagnostics table |
| Engine start order | `internal/engine/up.go` (`startStage`, `stopOrder` at the end of the file, `runHooks`, `renderHooks` with `h.In`/`h.Cwd`/`h.Env`) | One graph (FR-14) |
| Engine environment | `internal/engine/context.go` (`newWorldContext`, `buildInside`: env-file vars are injected into containers today; `resolveSecrets` reads `Refs`/`Generate`/`Provider`), `internal/engine/container.go` (`inHookExec`, `svc.PortMap`, ownership through `d.Service`/`svc.Data`) | Scoping (FR-16), lists (FR-17), `post_start`/`pre_stop` (FR-15) |
| Volumes | `internal/engine/data.go` (`ownedEntry`, `owners`), `fork.go`, `snapshot.go` (`buildSpec` default services by `StageInfra`), `down.go` (`DataView`), `internal/data/data.go` (snapshot id hashes `entry/kind/service/mount` and provision hooks) | Rename, defaults (FR-12), id (FR-19) |
| Output | `internal/cli/env.go` (`status` lists `spec.Ports`, `st.Data`), `internal/agentctx/agentctx.go` (`DataURLs`, "## Data"), `internal/mcp/mcp.go` (tool descriptions) | "volumes" wording |
| Untouched | `internal/drivers/*`, `internal/hooks`, `internal/registry`, `internal/proxy`, `internal/doctor`, `internal/ports`, `internal/template` | consume rendered values, not the schema |
| Fixtures | `testdata/bench-world/spwn.toml`; `internal/config/testdata/*`; inline TOML in `internal/config/config_test.go` (about 60 `TestDiagnostics` cases), `internal/engine/{engine,container,data,supervise,limits,lock}_test.go` and the `_integration_test.go` files, `internal/daemon/{daemon,lock}_test.go`, `internal/mcp/daemon_test.go`, `cmd/spwn/{e2e,crash_e2e,daemon_e2e,lock_e2e}_test.go` | Rewrite (FR-21) |
| Docs | `design/001-architecture.md`; PRDs below | FR-22 |

### Which PRDs change

Done PRDs are history; their functional requirements are not rewritten. Each gets one line under its "Open
questions / decisions" ("2026-11-12: schema moved to the Compose shape by PRD 014; keys below are the earlier
names") and its file examples are rewritten.

| PRD | What is in the earlier shape |
| --- | --- |
| 001 | FR-2, FR-5, FR-6, FR-8 to FR-10, FR-13 describe the old keys (`[ports]`, `[compose]`, `[data]`, `[profiles]`, `extends`, `stage`, `in`, `secrets = true`, `include_secrets`); the note points here |
| 002 | FR-7 (`cwd`, `[env_file].vars`, `env`), FR-8 (stages), FR-11 (`stop_timeout`), FR-12 (`cwd`), FR-14 (`[env_file].vars` to every service), FR-16 (`[secrets] provider`, `refs`, `secrets = true`), FR-22 (`[data]`, hook `in`), acceptance item "stage and depends_on order" |
| 003 | FR-2 (`{{ data.<name>.* }}`), FR-10 (`services.<name>.data` / `data.<name>.service`), the interface example (`stage`, `data`, `ready`, `[data.pgdata]`) |
| 004 | FR-1 (id covers `data`, provision hooks), FR-3 (default services "the infra services") |
| 005 | FR-9 ("before infra services"), open question on `[data.<name>]` `checkpoint` |
| 006 | FR-3 (`mount`, `volumes` warning), FR-4 (env-file vars reach containers: reversed by decision 2), FR-5 (`secrets = true`), FR-9 (`{{ data.<name>.path }}`), FR-10 (`ready.cmd`), FR-11 (`in` hooks), the interface example, decisions mentioning `in` |
| 008 | FR-2 (`[ports.<name>].proxy`), open question on `[ports.<name>] proxy_host` |
| 007, 009, 013 | no old keys; nothing to change |
| 010, 011 | Draft; rewritten against the new shape after this PRD, not by it |
| 012 | Deferred; left as is |

## Acceptance criteria

Verified by `go test -race ./...` (names below are the tests to add or change) or by the named manual check.

- [x] The spec's minimal and full examples and the migrated `testdata/bench-world/spwn.yaml` pass `spwn check` with
      zero errors and zero warnings. (`config.TestExamplesPass`, extended with bench-world)
- [x] `internal/config/testdata/legacy_full.yaml` (the 2026-11-12 `full.toml`, in YAML since PRD 017) reports one diagnostic per earlier-shape key,
      each naming the replacement, none of them the generic "unknown key", matching a golden file.
      (`config.TestLegacyShapeDiagnostics`)
- [x] Short-form ports decode: `"pg:5432/tcp"`, `"api:80"`, `"web"`, `{ name: web, env: PORT }`,
      a block-style `ports` list entry; `"pg:x"`, `"pg:5432/udp"`, a duplicate name across two services, a `target` on a
      `run` service and a missing `target` on a container service are errors at the element's line.
      (`config.TestDiagnostics` cases, `config.TestPortsResolved`)
- [x] Volumes decode: a named volume with and without a `volumes.<name>` mapping, `:ro`, a bind mount passed through, a
      `run` service's `["store"]`; two owners, an unmounted `volumes.x`, a path on a `run` service's named volume
      are errors. (`config.TestDiagnostics`, `config.TestVolumesResolved`)
- [x] `post_start` on a `run` service, `in` on a hook, `depends_on` on a `create` hook, a service depending on a
      hook that is not a `provision` hook, and a service → hook → service cycle are errors with the specified
      messages. (`config.TestDiagnostics`)
- [x] `secrets.X` with two sources, an unknown `ref` scheme, `secrets: [Y]` naming an undeclared secret, and
      `{{ secrets.X }}` in a service whose list lacks `X` are errors; `{{ secrets.X }}` in a listed target passes.
      (`config.TestDiagnostics`, `config.TestSecretsAllowed`)
- [x] `include: [spwn.base.yaml]` merges mappings, appends hook lists, honours `services.x: false`, and a diagnostic
      about a value set in the base reports the base's file and line; a nested include cycle and a `.toml` include (a `.yml` include until PRD 010, see decision 9)
      are errors. (`config.TestIncludeMerge`, `config.TestIncludeDiagnosticsNameTheLayer`)
- [x] Every default in FR-12 is asserted on the typed spec of the minimal and full examples.
      (`config.TestMinimalDefaults`, `config.TestFullExampleResolved`)
- [x] Start order (FR-14): with a `provision` hook that `depends_on` `db`, `db` starts and its `post_start` runs
      before the hook; `api` (no `depends_on`) and `worker` (`depends_on: [api]`) start after the hook, `api`
      first; with no `provision` hooks, `depends_on` alone orders the start; `down` stops in reverse.
      (`engine.TestProvisionOrder`, replacing `TestStageAndDependsOnOrder`)
- [x] A container service receives its `environment`, its own ports' variables, the automatic variables and its
      listed secrets, and nothing from `env_file`; a `run` service and a host hook receive `env_file` too.
      Checked against the fake runtime's recorded `docker run` environment. (`engine.TestContainerEnvironmentScoped`,
      `engine.TestHostEnvironmentIncludesEnvFile`)
- [ ] A target receives exactly the secrets its list names; a secret not listed anywhere is resolved but reaches no
      process; `env_file.secrets: [X]` writes `X` into `.spwn/env` and nothing else does.
      (`engine.TestSecretsPerTarget` verifies the lists and that `X` reaches host processes through the env file's
      variables; `.spwn/env` itself is not written yet (R10, see decision 8), so that part stays open.)
- [x] `post_start` runs through the driver's exec after the health check and before a dependent starts, skips when
      its `inputs` hash is unchanged, and its hash travels with a fork; `pre_stop` runs before the container stops on
      `down`. (`engine.TestPostStartAndPreStop`, replacing `TestContainerInHook`)
- [x] `spwn up --profile full` starts a `profiles: [full]` service; without it the service is absent from
      `status`, its volume is not materialized, and an always-on service that `depends_on` it fails `spwn check`.
      (`engine.TestProfiles`, `config.TestDiagnostics`)
- [x] The golden snapshot id changes when a `post_start` entry of a captured volume's owner changes and when a
      `provision` hook's `depends_on` changes, and is stable across a re-`up`. (`engine.TestGoldenHashInputs`)
- [x] `status`, `status --json`, `.spwn/AGENT.md` and MCP `env_status` say "volumes"; an env recorded by the
      previous binary (registry fixture with `"data"`) is read, adopted and torn down. (`cli.TestStatusVolumes`,
      `engine.TestAdoptLegacyRecord`)
- [x] The migrated bench-world comes up, forks and resets against real Docker.
      (manual, 2026-11-12, Docker 29.9.2, branch `claude/prd-014-compose-schema-ad3581` at `f4811e0`:
      `go test -tags integration_docker ./internal/engine -run 'TestDockerPostgresRedis|TestDockerForkConsistency' -count=1`
      passed both (3.85 s and 18.31 s, fork pause 167 ms); `BENCH_SCALE=5 testdata/bench-world/bench.sh 1` built the
      golden snapshot and completed one fork with `pause_ms` 283 in 5.56 s, and `spwn down --remove-worktree` left no
      containers; on a scratch bench-world repo `spwn up` ran the `post_start` entries during the golden build, a
      probe table was created in the bench database, `spwn reset --json` restored `pgdata` and `uploads` to
      `seeded@237526` and `redisdata` to empty with all three `post_start` entries skipped as "inputs unchanged" and
      the probe table gone, and `spwn down` freed the port block with no containers left.)
- [x] No fixture or PRD outside 012 and this PRD's diagnostics table still uses the earlier shape. (manual:
      `grep -rnE '^\[(ports|data|profiles|compose)[.\]]|^(stage|ready|cwd|stop_timeout|in|include_secrets|vars) *=|secrets *= *true' testdata internal cmd product_requirements/features/00*.md design` prints nothing
      besides the diagnostics table's own fixtures: `internal/config/testdata/legacy_full.toml` and the two FR-13
      cases in `internal/config/config_test.go` whose source text is the earlier shape by design.)
- [x] `gofmt -l .` prints nothing; `go vet ./...` and `go test -race ./...` pass without Docker.
- [x] `spwn check` on the full example runs in well under 100 ms (NFR-1; measured with the built binary on
      2026-11-12: the process completes in a few milliseconds).

## Out of scope

- Compose files in `include`, the Compose driver and `.spwn/compose.override.yml` (PRD 010, R4). `compose-go` is
  not added here.
- `spwn init` (PRD 011, R13).
- Resolving `file` and `ref` secrets; the providers behind `op://`, `doppler://`, `infisical://`, `vault://` and
  `cmd:` (R20, R25). Only the schema is implemented.
- Merging `spwn.local.yaml` (R22). It keeps today's "known top-level keys, not applied" check unless open question 1
  decides otherwise.
- Compose long syntax for `ports` (`published`, `host_ip`) and `volumes` (`type`, `source`, `target` mappings),
  `environment` as a list of `KEY=value` strings, `profiles` on hooks, and `networks`, `configs`, `build`, `develop`.
- Rewriting a file from the earlier shape automatically (`spwn migrate`). Diagnostics only; a converter can follow
  if real files turn up in the old shape.
- Any change to the runtime behaviour of `fork`, `snapshot`, `reset`, the proxy, the daemon, the env lock or MCP
  tools beyond the renames in FR-18.

## Edge cases and failure modes

- A `provision` hook with no `depends_on` and services with no `depends_on`: every service waits for every
  `provision` hook, which is the safe default the proposal chose; `spwn check` warns when a `provision` hook has no
  `depends_on` and the file has services, since the hook most likely needs one of them.
- A service that a `provision` hook depends on which itself depends on a later hook: a cycle, reported by
  `spwn check` naming the chain.
- Two `provision` hooks with the same derived `name` and a `depends_on` that names it: error "ambiguous hook name;
  set `name`". Hook names need not be unique otherwise.
- `depends_on` on a `ready`, `teardown`, `pre_fork`, `post_fork`, `pre_snapshot` or `post_reset` hook: accepted
  and validated (names exist), ignored for ordering because those points run when all services are up or down
  anyway. See open question 2.
- A service with `profiles` that another always-on service depends on: `spwn check` error, as in Compose. A
  profiled service that owns a volume listed in `snapshots.*.volumes`: the golden build selects the profile
  implicitly, since the snapshot's default `services` already includes the owner.
- `required: false` and the secret does not resolve: it is absent from every target; `status` lists it as
  unresolved. `required: true` fails `up` before allocation, as today.
- A bare `secrets.X` key with no `X` in the caller's environment: same as above, by name.
- A port with `proxy: name` on a `tcp` port, duplicate `env` names, an `offset` outside the block: unchanged
  from PRD 001, now reported at the service's port element.
- `healthcheck.http: /healthz` on a service with no `http` port: error (the spec's rule changed from "an http
  port named like the service" to "the service's first http port").
- A bind mount whose host path does not exist: passed through; Docker creates a directory, as it does for Compose.
  `spwn check` does not stat paths.
- An include path outside the repository: allowed (monorepo bases may live above the worktree root) but
  `spwn check` warns, since the file is then not reviewed with the repo.
- An env on disk whose `spwn.yaml` has not been migrated: `up` and `status` fail with the FR-13 diagnostics;
  `down` and `doctor` still work from the registry record, so nothing is stranded.
- A fork of an env whose spec changed shape between parent `up` and `fork`: the fork loads the parent's current
  file; if it no longer passes `spwn check`, `fork` fails with the diagnostics and the parent is untouched.
- Concurrent `up`s with different `--profile` selections on the same worktree: the second finds the env already up
  with another selection and fails with a message naming both; `down` then `up` changes the selection.

## Open questions / decisions

Decisions carried in from the proposal (2026-11-12, user): `depends_on` plus the provision default replaces `stage`;
the env file reaches host processes only; profiles are additive per service and the overlay table is gone; the
secret provider comes from the `ref` scheme; `include` replaces `[compose]`; the default port protocol stays `http`.

1. **Decided (2026-11-12, user, via build request): merge `spwn.local.toml` in this PRD.** FR-8 builds the
   raw-map merge with per-layer positions that design §9 describes for `spwn.local.toml` too; applying it to the
   local file is one more layer once `include` works, so the "not applied yet" warning goes and R22's layering
   lands here rather than leaving the machinery half-wired.
2. **Decided (2026-11-12, user, via build request): `depends_on` is honoured on `provision` hooks only and is an
   error on every other hook point**, instead of being accepted and ignored, so a file never lies about what waits
   for what. A `create` hook gets the FR-11 message (no service runs yet); the other points say they run when every
   service is up or down anyway.
3. **Decided (2026-11-12, user, via build request): user-facing "data" becomes "volumes" now** in `status`,
   `status --json`, AGENT.md and MCP output; the registry's on-disk `data` and `data_root` keys stay (NFR-3).
4. **Decided (2026-11-12, user, via build request): `file` secrets stay parsed but refused by `up`** with "arrives
   with R20", like `ref`, so this PRD stays a migration and R20 keeps its scope.
5. **Decided (2026-11-12, user, via build request): a container gets variables for its own ports only** (FR-16),
   as in Compose. Templates such as `{{ ports.pg }}` still render everywhere, so a container that needs another
   service's port writes it into `environment`.
6. **Decided while building (2026-11-12):**
   - **`.spwn/env` is not written yet** (R10; PRD 013 notes it), so FR-16's "as today" means no file. `[env_file]
     environment` and `[env_file] secrets` reach host processes and host hooks as variables, which is what the file
     will carry once R10 writes it. The `.spwn/env` half of the per-target secrets criterion stays open until then.
   - **Profiles are applied after the whole file is validated.** `spwn check` reads every service as written; the
     unselected ones are then dropped with the ports, volumes and `post_start` entries they own, the defaults that
     listed them (`snapshots.*.volumes`, `snapshots.*.services`, `agent.exec_services`) are recomputed, and anything
     explicit that still names them is an error. A snapshot that explicitly lists a volume owned by an unselected
     service is therefore an error until the profile is selected, instead of the implicit selection the edge case
     above sketched: `spwn check` and `spwn up` then agree on what the file means under a given selection.
   - **`--profile` flags replace `SPWN_PROFILE`** rather than add to it; with neither, `up` reuses the env's recorded
     selection, as do fork, reset, snapshot, down and resume. A live env refuses an `up` with another selection and
     names both; a stopped env accepts the new one.
   - **A `provision` hook with no `depends_on` warns** when the file has services (edge case above); the warning is
     silenced by naming the services the hook needs.
   - **`down` resolves secrets like `up`** when the spec has `teardown` hooks or `pre_stop` entries, since those run
     with the env's environment; a missing required secret then fails `down` before anything stops (`--force` skips
     them).
   - **Start order is a scheduler, not stages.** Every node of the start graph starts as soon as its dependencies
     are done; the registry shows `starting` → `provisioning` (first to last provision hook) → `starting` → `running`.
   - **`post_start` hashes live in the data root** with the provision hashes, under the phase name `post_start`,
     so a re-up skips them and a fork's copy skips them too; `pre_stop` hashes live in the state directory.
   - **Legacy diagnostics keep templates quiet.** A file in the earlier shape does not also get "unknown template
     name" for the ports its `[ports.*]` table declared.
7. **Recommendation: suggested commit order**, each small and green on `go test ./...`: (a) `config` types,
   decoder, validation and the FR-13 table with the new fixtures; (b) engine start order (FR-14) and stop order;
   (c) environment scoping and per-target secrets (FR-16, FR-17); (d) `post_start`/`pre_stop` (FR-15, FR-19);
   (e) `include` merge (FR-8); (f) profiles (FR-9, FR-20); (g) bench-world, test fixtures, output wording; (h) PRDs
   001 to 009 and the design doc (FR-22). Each commit message references `014`.
8. **Note:** this PRD was drafted against the spec on branch `claude/spwn-toml-structure-9f734f`; both landed on the
   build branch on 2026-11-12, so the links above resolve.
9. **2026-11-27:** PRD 010 landed on this schema. A `.yml`/`.yaml` entry in `include` now loads the Compose file
   (FR-8's "Compose includes arrive with PRD 010" error is gone; a missing file is "no such file"), and the FR-13
   message for `[compose]` dropped its "arrive with" suffix.
10. **2026-11-27:** [PRD 017](017-yaml-file-format.md) changed the file format from TOML to YAML (`spwn.yaml`,
    `spwn.local.yaml`, `spwn*.yaml` bases in `include`). The schema of this PRD is unchanged; the examples, FR-13
    messages and fixture names above are written in YAML, while the old-key column of the FR-13 table, the dated
    inventory and the decisions before this one keep the TOML-era spelling as history.
