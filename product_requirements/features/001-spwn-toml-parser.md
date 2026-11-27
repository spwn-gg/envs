# 001: `spwn.yaml` parser and `spwn check`

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08 (implemented)
**Requirements:** R1
**Related:** [spec](../spec/spwn-yaml-v1.md), [design §9 `config`, `template`](../../design/001-architecture.md), [002](002-foreground-env-lifecycle.md)

## Summary

Read a repo's `spwn.yaml` into a typed, fully validated spec, and give users `spwn check`, which reports every
problem with the file, line and column that caused it. Every other feature consumes the typed spec this produces.

## Problem / motivation

`spwn.yaml` is the product's contract (spec "Overview"). A tech lead adopting spwn (overview workflow 1) needs to
find mistakes before an agent hits them mid-task, and the spec promises that unknown template names "fail
validation at `spwn check`, never at runtime". Without a strict parser, every later feature re-validates its own
corner of the file and errors surface late, far from the line that caused them.

## User stories

- As a **tech lead**, I want `spwn check` to tell me exactly which line of `spwn.yaml` is wrong and why, so that I
  can commit a working file in one pass.
- As an **agent**, I want `spwn check --json` to return structured diagnostics, so that I can fix the file myself.
- As a **spwn developer**, I want one typed `config.Spec` with defaults applied, so that no other package parses
  YAML or re-checks references.

## Requirements

### Functional

- **FR-1: Discovery.** `spwn check` with no argument finds `spwn.yaml` at the git root of the current worktree
  (`git rev-parse --show-toplevel`). `spwn check <path>` checks that file. Outside a git repository, it looks in
  the current directory only.
- **FR-2: Full v1 schema.** Every mapping and key in the spec decodes into typed Go structs: top-level keys,
  `[ports]`, `[proxy]`, `[[hooks.*]]` for all eight hook points, `[services]` (all four drivers), `[compose]`,
  `[data]`, `[snapshots]`, `[fork]`, `[secrets]`, `[env_file]`, `[agent]`, `[limits]`, `[profiles]`,
  `[integrations]` and `[remote]`. `check` accepts every valid v1 file even where the runtime feature ships later.
- **FR-3: Defaults.** Every default in the spec's tables is applied in the typed spec, so consumers never test for
  zero values (e.g. `stage = "app"`, `restart = "on-failure"`, hook `timeout = 10m`, `ready.timeout = 60s`,
  `limits.max_envs = 8`, `agent.max_forks = 4`, port `env = <NAME>_PORT`, port `offset` = declaration order).
  Durations parse with Go duration syntax plus `d` for days (`"7d"`).
- **FR-4: Type and enum checks.** Wrong types, values outside an enum, and invalid durations are errors naming the
  key and the allowed values.
- **FR-5: Required keys.** `version` (must equal `1`), hook `run`, data `kind`, data `service` for `dir`
  (`pg-database` was dropped on 2026-11-10), external `url`, container `image`, and snapshot `inputs`.
- **FR-6: Driver inference.** Each service has exactly one of `run`, `image`, `compose`, `url`. None or more than
  one is an error. Driver-specific keys on the wrong driver are errors (e.g. `stop_signal` on an `image` service).
- **FR-7: Unknown keys are errors**, with a "did you mean" suggestion when a known key is within edit distance 2.
- **FR-8: Cross-references.** Each of these must name something declared in the file: `depends_on`, a container
  or compose `ports` mapping's named port, `ready.tcp`, `services.*.data`, `data.*.service`, `snapshots.*.data`,
  `snapshots.*.services`, `snapshots.*.from`, `source = "snapshot:<name>"`, hook `in`, `agent.exec_services`, and
  `[profiles.<name>]` keys that toggle services or hooks.
- **FR-9: Graph checks.** `depends_on` has no cycles, and an `infra` service does not depend on an `app` service.
  `snapshots.*.from` has no cycles. Two ports with the same explicit `offset` are an error, and so is an `offset`
  outside the block.
- **FR-10: Template validation.** Every string value's `{{ ns.key }}` expressions parse, and each name resolves
  statically against the file: `ports.<name>`, `services.<name>.host`, `data.<name>.url` (only when that entry
  sets `url`), `data.<name>.path`, `proxy.<route>.url` (only for an `http` port with a route), `env.*`,
  `worktree.path`, `git.branch|sha`, `state.dir`. `secrets.<NAME>` is allowed only inside a service or hook that
  lists it in `secrets` (earlier a boolean `secrets`; `[env_file]` had `include_secrets`), and only for a declared secret.
  Context-only names are allowed only where the spec defines them: `{{ route }}` and `{{ domain }}` in
  `proxy.host`, `{{ ref }}` in `secrets.run`, `{{ name }}` in `compose.project`.
- **FR-11: Positions.** Every diagnostic carries the file, line and column of the offending key (or of the value,
  for template errors). YAML syntax errors carry the parser's position.
- **FR-12: Disabling with `false`.** `services.<name> = false` in the base file is accepted with a warning that it
  only makes sense in a profile or `spwn.local.yaml`, and the service is dropped from the typed spec.
- **FR-13: Layers deferred.** `[profiles.<name>]` tables and `spwn.local.yaml` are parsed and checked for known
  top-level keys only; merging them is R22 (P1). `extends` is an error ("not supported in this version"), since
  silently ignoring a base file would produce a wrong spec. `[remote]` is parsed and ignored, as the spec says.
- **FR-14: Output.** Human output, one diagnostic per line, sorted by file then position:
  `spwn.yaml:41:1: error: services.worker.depends_on: unknown service "wrker" (did you mean "worker"?)`.
  `--json` prints `{"ok": bool, "diagnostics": [{severity, key, message, file, line, column}]}`.
- **FR-15: Exit codes.** 0 when there are no errors (warnings allowed), 1 when there is at least one error, 2 for
  usage errors or when no `spwn.yaml` is found.

### Non-functional

- **NFR-1:** `config.Load` does no I/O beyond reading the config files and running `git rev-parse` for discovery.
- **NFR-2:** `spwn check` on the spec's full example completes in under 100 ms.
- **NFR-3:** All diagnostics are collected in one pass; the parser never stops at the first error.
- **NFR-4:** Dependencies: `go.yaml.in/yaml/v4` only (positions from its node tree). Until PRD 017 (2026-11-27) this was `github.com/pelletier/go-toml/v2` with its `unstable` parser.

## Interface

```bash
spwn check                    # find spwn.yaml at the git root and validate it
spwn check path/to/spwn.yaml  # validate a specific file
spwn check --json             # structured diagnostics
```

```go
// internal/config
func Load(ctx context.Context, path string, opts LoadOptions) (*Spec, []Diagnostic, error)
// error is reserved for I/O failures; validation problems are Diagnostics.
```

## Acceptance criteria

Verified by the named tests (`go test -race ./...`) and a manual run of the built binary on 2026-11-08.

- [x] The spec's minimal example and full example pass `spwn check` with zero errors. (`TestExamplesPass`,
      `TestCheckExitCodes`; manual run)
- [x] Each FR-4 to FR-10 rule has at least one table-driven fixture that fails with the expected key, message and
      position. (`TestDiagnostics`, about 60 cases. The fixtures are inline YAML in the table, written to a temp
      dir, rather than files under `internal/config/testdata/`; see decisions.)
- [x] A file with five independent errors reports all five in one run. (`TestAllErrorsInOnePass`)
- [x] A misspelled key and a misspelled service name each get a "did you mean" suggestion. (`TestDiagnostics`:
      "unknown service key", "depends_on unknown")
- [x] A template `{{ secrets.STRIPE_KEY }}` in a service whose `secrets` list lacks it is an error at its line.
      (`TestDiagnostics`: "secret not in list")
- [x] `--json` output matches a golden file for a fixture with errors and warnings. (`TestCheckJSONGolden`)
- [x] Exit codes are 0, 1 and 2 for a valid file, an invalid file, and a directory with no `spwn.yaml`.
      (`TestCheckExitCodes`, `TestCheckFindsFileFromWorkingDirectory`)
- [x] Every default listed in the spec is asserted in a test against the typed `Spec` of the minimal example.
      (`TestMinimalDefaults`, `TestFullExampleResolved`)
- [x] `go test -race ./internal/config/... ./internal/template/... ./internal/cli/...` passes.

NFR-2 measured manually: ten `spwn check` runs of the full example took 0.22 s in total, about 22 ms each.

## Out of scope

- Merging profiles and `spwn.local.yaml` (R22, P1); `extends`.
- Rendering templates with runtime values (feature 002 renders; this feature only validates names).
- Reading Compose files to check that `compose = "<service>"` exists in them (feature for R4).
- Checking that images exist, ports are free, or the filesystem supports a fork strategy (that is `doctor`).

## Edge cases and failure modes

- Empty file: error "version is required".
- `version = 2`: a single error naming the supported version; nothing else is checked.
- Flow and block style for the same mapping (`healthcheck: { http: / }` vs a block `healthcheck:` mapping) decode the
  same way and report positions of whichever form was used.
- A template inside a YAML block scalar reports the line of the expression, not of the scalar's start.
- `{{` with no closing `}}` is an error; a literal `{{` is written `{{ "{{" }}`. (See open question 2.)
- Non-UTF-8 file: error at the first invalid byte.
- `spwn.yaml` that is a symlink: followed; positions report the path as given.

## Open questions / decisions

- **2026-11-27:** the file format changed from TOML to YAML with [PRD 017](017-yaml-file-format.md): the file is
  `spwn.yaml`, read with `go.yaml.in/yaml/v4`; the schema and every rule above are unchanged. TOML wording in the
  dated decisions below is history.

- **2026-11-12:** the schema moved to the Compose shape with [PRD 014](014-compose-shaped-schema.md); the key names in
  the requirements above are the earlier ones (`[ports.*]` → `services.*.ports`, `[data.*]` → `[volumes.*]`,
  `ready` → `healthcheck`, `env` → `environment`, the boolean `secrets` → a `secrets` list, `[profiles.*]` and `extends` →
  `include` and `spwn.local.yaml`). `internal/config` implements the new shape; FR-13's layering landed with 014.

- **Decision (2026-11-08):** unknown keys are errors, not warnings. `version` is pinned, so a key spwn does not
  know is a typo or a newer spec, and either deserves a stop. Revisit if v1.x adds keys.
- **Decision (2026-11-08):** `extends` is an error until a feature PRD covers it, because no R-ID owns it.
- **Note for the skeleton:** `config.Spec` is a placeholder holding only `Origin`; this feature defines its fields.
- **Decision (2026-11-08, implementation):** diagnostics fixtures live inline in the `TestDiagnostics` table
  rather than as files under `testdata/`; only the two spec examples and the JSON golden fixture are files. The
  table keeps each input next to its expected key, line and column.
- **Decision (2026-11-08):** `FormatDiagnostic` omits the `key:` part when a diagnostic has no key (TOML syntax
  errors), instead of printing `error: : message`.
- **Decision (2026-11-08):** `spwn check` also checks an existing `spwn.local.yaml` for known top-level keys and
  warns that it is not applied yet (R22). `Load` with a profile returns an error diagnostic naming R22.
- **Decision (2026-11-08):** `name` must be lowercase letters, digits and dashes, since it ends up in URLs and
  Compose project names; when unset, the directory name is normalised to that form.
- **Decision (2026-11-08):** a port `offset` must be below the port count rounded up to 10, which is how the spec
  sizes the block. `[remote]` keys are type-checked (`placement` enum, `pool` integer) though otherwise ignored.
- **Resolved:** the literal `{{` escape is `{{ "{{" }}`, as proposed.
