# 017: `spwn.yaml`: the environment file in Compose-style YAML

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-27
**Requirements:** R1 (file format and `spwn check`), R13 (`spwn init` output); file names under every other PRD
**Related:** [014](014-compose-shaped-schema.md) (the Compose-shaped schema this keeps), [010](010-compose-driver.md) (Compose files in `include`), [011](011-spwn-init.md), [`spec/spwn-yaml-v1.md`](../spec/spwn-yaml-v1.md)

## Summary

The environment file changes syntax from TOML to YAML: `spwn.yaml` replaces `spwn.toml`, `spwn.local.yaml` replaces
`spwn.local.toml`, and the user config becomes `config.yaml`. The schema is unchanged: every key, default and rule of
PRD 014 stays, so a file reads like a Docker Compose file with spwn's extras. TOML is not read any more.

## Problem / motivation

PRD 014 reshaped the schema on Compose's structure, but the file was still TOML. TOML spreads one service over
`[services.api]`, `[[services.api.ports]]` and inline tables, so a reader has to reassemble it, and the people spwn is
for already read and write Compose YAML every day. The file is the product's contract and is written by hand; a
format the author has to think about costs on every example, doc and review. (User decision, 2026-11-27: YAML only,
no dual format.)

## User stories

- As a **developer**, I want `spwn.yaml` to look like my `compose.yaml` so that I can write it without learning a
  second syntax.
- As a **tech lead**, I want one format in the repo so that reviews and examples never mix two spellings of the same
  thing.
- As an **agent**, I want `spwn check` to point at the line of a YAML mistake so that I can fix the file I was told to
  edit.

## Requirements

### Functional

- **FR-1:** spwn reads `spwn.yaml` at the worktree root and `spwn.local.yaml` next to it as the machine-specific
  layer. The schema, defaults, merge rules (mappings merge key by key; the `hooks.<point>`, `ports`, `post_start` and
  `pre_stop` lists append; `services.<name>: false` disables a service) and validation of PRD 014 are unchanged.
- **FR-2:** Diagnostics keep their shape, `file:line:col: severity: key: message`, with the dotted key path
  (`hooks.create[0].run`) and the file of the layer that set the value. Type names in messages use YAML's words:
  "a mapping", "a list".
- **FR-3:** `include` entries: a `.yaml`/`.yml` file whose base name starts with `spwn` (for example `spwn.base.yaml`)
  is a spwn base and merges; any other `.yaml`/`.yml` file is a Compose file (PRD 010); a `.toml` entry is an error
  that says spwn files are YAML now.
- **FR-4:** Template syntax stays `{{ expr }}`. A value holding `{{` must be quoted when it starts with `{{`, as YAML reads a bare
  `{` as a flow mapping, and when it sits inside a flow-style `{ }` mapping or `[ ]` list, where a plain scalar may not
  contain braces; in block style a later `{{` stays bare. When a YAML syntax error falls on a line containing `{{`, the
  diagnostic adds the hint "a value must be quoted when it starts with {{ or holds {{ inside a { } mapping".
- **FR-5:** A key with no value (`redisdata:`, `GITHUB_TOKEN:`) counts as an empty mapping where a mapping is
  expected, so the TOML idiom of an empty table header keeps working in YAML's spelling.
- **FR-6:** The user config is `$XDG_CONFIG_HOME/spwn/config.yaml` with the same keys as before; unknown keys are
  still an error.
- **FR-7:** `spwn init` drafts `spwn.yaml`, with the same guesses and `# spwn init:` comments, and the draft passes
  `spwn check` before it is written.
- **FR-8:** When `spwn.yaml` is missing but `spwn.toml` exists, every verb fails with a message that spwn reads
  `spwn.yaml` since this PRD and the TOML file must be converted by hand (no outside repo has committed one yet).
  The old-shape diagnostics of PRD 014 FR-13 stay and phrase their replacements in YAML.
- **FR-9:** `github.com/pelletier/go-toml/v2` leaves the module; YAML is read with `go.yaml.in/yaml/v4`, already a
  dependency through compose-go.
- **FR-10:** The spec moves to `spec/spwn-yaml-v1.md`, and every example in the spec, PRDs, site, README and
  `CLAUDE.md` is in YAML. Fixtures and tests use `spwn.yaml`.

### Non-functional

- **NFR-1:** `spwn check` on the full example reports the same findings at the same keys as before the change, with
  YAML line numbers.
- **NFR-2:** No new dependency; `go test ./...` still needs no Docker.

## Interface

```yaml
# spwn.yaml
version: 1
name: orders

hooks:
  provision:
    - name: migrate
      run: go run ./cmd/migrate up
      depends_on: [postgres]
      inputs: ["db/migrations/**"]

services:
  postgres:
    image: postgres:17
    ports: ["pg:5432/tcp"]
    volumes: ["pgdata:/var/lib/postgresql/data"]
    healthcheck:
      cmd: pg_isready -h 127.0.0.1 -p {{ ports.pg }}
  api:
    run: go run ./cmd/api
    ports:
      - { name: api, env: PORT }
    healthcheck: { http: /healthz }

volumes:
  pgdata:
    source: snapshot:seeded
    url: "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"   # starts with {{: quoted
```

```
$ spwn check
spwn.yaml:12:7: error: services.postgres.healthcheck.cmd: unknown port "pgx" in template
```

## Acceptance criteria

- [x] `spwn check` passes the YAML full example, minimal example and bench world (fixtures in `internal/config/testdata`
  and `testdata/bench-world/spwn.yaml`).
- [x] Every diagnostic test of PRD 001/014 passes against YAML input with the right line, column and key.
- [x] `spwn.local.yaml` merges last; list appends and `services.<name>: false` behave as in PRD 014.
- [x] `include: [spwn.base.yaml, compose.yaml]` merges the base and loads the Compose file; `include: [x.toml]`
  is an error.
- [x] A bare `{{` at the start of a value produces a syntax error with the quoting hint.
- [x] `spwn init` writes `spwn.yaml`; its goldens are YAML and pass `spwn check`.
- [x] `config.yaml` is read; unknown keys are an error.
- [x] A worktree with only `spwn.toml` gets the conversion message from `spwn check` and `spwn up`.
- [x] `go.mod` no longer lists go-toml; `go build ./...`, `go vet ./...` and `go test ./...` pass.
- [x] Spec, PRDs, site docs, README and CLAUDE.md show YAML and name `spwn.yaml`.

## Out of scope

- Reading TOML, or a `spwn.toml` to `spwn.yaml` converter.
- Changing the template syntax (`${{ }}` was considered and rejected: `{{ }}` was confirmed for v1 and the quoting
  rule is the one Helm and GitHub Actions users already know).
- Putting spwn's keys inside a Compose file as `x-spwn` extensions.
- Any schema change.

## Edge cases and failure modes

- A YAML 1.1 boolean spelling (`yes`, `on`) is read as a string, as yaml.v4 does for untyped targets; `true`/`false`
  are the booleans. Non-string mapping keys are converted to strings.
- Duplicate keys in one mapping are a syntax error, as in TOML.
- Anchors and aliases work; a diagnostic on an aliased value points at the alias.
- A Compose file named `spwn-something.yaml` would be taken for a spwn base; name Compose files as Compose does.

## Open questions / decisions

- **2026-11-27, user:** YAML only, no dual format. One spelling per file is what makes the examples and the agent
  context unambiguous.
- **2026-11-27:** spwn bases in `include` are told apart from Compose files by name (`spwn*.yaml`), not by content:
  both have `services` and `version`, and a rule the reader can see beats a heuristic.
- **2026-11-27:** Positions come from yaml.v4's node tree (line and column per node) instead of go-toml's token
  offsets; the template-position lookup searches the raw bytes from the value's start, which covers quoted, plain
  and block scalars alike.
- **2026-11-27:** the acceptance criteria are verified by `go test ./...` (internal/config TestSyntaxErrorLines,
  TestBareKeyIsEmptyMapping, TestMergeKey, TestFind/only_spwn.toml, the include and quoting rows of TestDiagnostics;
  internal/scaffold goldens; internal/paths; internal/cli check tests) and by `spwn check` on
  `testdata/bench-world/spwn.yaml`. yaml.v4 rc.4 numbers lines from 0 in parser errors and from 1 in scanner
  errors; `syntaxDiagnostic` corrects the former and TestSyntaxErrorLines pins it.
