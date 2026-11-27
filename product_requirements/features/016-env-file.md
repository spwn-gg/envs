# 016: The env file, `.spwn/env`

**Status:** Done
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-27
**Requirements:** R10 (`.spwn/AGENT.md` and `.spwn/env` written at `ready`); the file half, left open by
[002](002-foreground-env-lifecycle.md) ("writing `.spwn/env` and `.spwn/AGENT.md`: milestone 5")
**Related:** [spec](../spec/spwn-toml-v1.md) "`[env_file]`", "Environment of a service"; [002](002-foreground-env-lifecycle.md)
(the `[env_file].environment` injection into host processes and hooks), [013](013-env-lock.md) and
[015](015-mcp-env-tools.md) (AGENT.md), [005](005-world-fork.md) FR-7 (shared-worktree forks keep state under
`.spwn/forks/<slug>/`); design [§9 `agentctx`](../../design/001-architecture.md)

## Summary

At `ready`, spwn writes the env's identity, ports and `[env_file].environment` values to a dotenv (or JSON) file in
the worktree, `.spwn/env` by default, so the developer's shell, test runners, frameworks that auto-load `.env.local`
and the agent all see the same per-env values that spwn already gives host processes and hooks. The file never
holds a secret unless `[env_file].secrets` names it, and `down` removes it.

## Problem / motivation

R10 asks for two files at `ready`. `AGENT.md` is written (PRD 013, 015). The env file is not: `[env_file]` parses,
its `environment` entries reach `run` services and hooks through their process environment (PRD 002), and the
spec promises the same values in a file ("the shell, tests, the agent, host hooks and `run` services receive it"),
but no file appears. In a manual walk of `main` on 2026-11-27, `.spwn/` held `AGENT.md`, `context.json`, logs and
data and no `env`. `path`, `format` and `secrets` under `[env_file]` are parsed and ignored.

What that costs: a developer running the test suite from their shell has to copy ports out of `spwn status`; a
framework that auto-loads `.env.local` cannot be pointed at spwn's values, which is the adoption path the spec
describes for workflow 1 of [overview.md](../overview.md) ("existing files unchanged"); and an agent reads ports
out of `AGENT.md` prose instead of a file it can `source`. `context.json` is not a substitute: it is private
(0600), JSON only, carries every template variable, and exists for hooks.

## User stories

- As a **developer**, I want to `source .spwn/env` (or have my framework load `.env.local`) so that my shell, my
  test runner and my app use this worktree's ports and database URL without my looking them up.
- As an **agent**, I want `SPWN_PORT_<NAME>` and `DATABASE_URL` in a file at a path I know so that I read the
  values with one command instead of parsing `AGENT.md`.
- As a **tech lead**, I want a committed `[env_file]` table that names the variables my app expects (`PORT`,
  `DATABASE_URL`, `REDIS_URL`) so that every env, on every machine, starts with a correct env file and nobody
  edits one by hand.
- As a **security-minded developer**, I want secrets kept out of the file unless I list them, and never written
  to a path git would commit, so that a per-env convenience cannot leak a key.

## Requirements

### Functional

- **FR-1 Written at `ready`.** After the `ready` hooks and together with `AGENT.md`, before the env is marked
  `running`, `up` writes the env file. A re-`up`, a resume of a parked env, a reset and a fork's child each write
  it again for their env, so it always matches the current ports. Unchanged content is not rewritten.
- **FR-2 Path.** `[env_file].path`, default `.spwn/env`, relative to the worktree root. `spwn check` rejects an
  absolute path or one that escapes the worktree. A shared-worktree child (PRD 005 FR-7) writes
  `.spwn/forks/<slug>/env` whatever `path` says, and leaves the primary env's file alone, as it does for
  `AGENT.md`.
- **FR-3 Content.** The variables a `run` service receives from spwn (spec "Environment of a service"), in this
  order: `SPWN_ENV_ID`, `SPWN_ENV_SLUG`, `SPWN_PARENT_ID`, `SPWN_WORKTREE`; for each declared port, both
  `SPWN_PORT_<NAME>` and the port's `env` name (`<NAME>_PORT` by default, `PGPORT` when set); one
  `SPWN_URL_<ROUTE>` per preview URL (http ports with a route, when the proxy is on), which services, hooks and
  containers receive as an automatic variable too; then `[env_file].environment` rendered with the same templates
  and precedence as PRD 002 (later wins, sorted by key); then the secrets of FR-4. Not written: the caller's
  environment, a service's own `environment`, and `SPWN_CONTEXT` (hooks only; the file is for apps and shells).
- **FR-4 Secrets.** Only the names in `[env_file].secrets` are written, with their resolved values. A template in
  `[env_file].environment` may reference only those secrets (already enforced by `spwn check`). When the list is
  non-empty, `up` fails before writing if the path is not ignored by git in that worktree (`git check-ignore`),
  with an error that names the path and says to gitignore it or drop the secrets. The default path is covered by
  `.spwn/.gitignore`, which `up` already writes.
- **FR-5 Format.** `format = "dotenv"` (default): one `KEY=value` per line; a value containing whitespace, `#`, a
  quote, a backslash, `$` or a backtick is double-quoted, with `"`, `\`, `$` and the backtick escaped by a
  backslash and a newline kept literal, so `. ./env` in sh and dotenv libraries read the same value.
  `format = "json"`: one flat object of string values, keys sorted, trailing newline. Both open with a marker: the
  dotenv comment `# spwn env <id>: written by spwn up; do not edit`, or the JSON key `"_spwn": "<id>"`.
- **FR-6 Never clobber a user's file.** If the target exists without the FR-5 marker, `up` fails with an error
  that names the file and says to choose another `path` or remove it. A file with a marker, from this env or an
  earlier one in the same worktree, is overwritten.
- **FR-7 Removed on `down`.** `down` removes the file when it carries the marker (any env id), alongside
  `context.json`. A shared child's `down` removes only its own `.spwn/forks/<slug>/env`. `down --remove-worktree`
  needs nothing extra.
- **FR-8 Mode.** The file is created 0600 when `[env_file].secrets` is non-empty and 0644 otherwise, and the mode
  is reapplied on every write.
- **FR-9 AGENT.md names it.** The Ports section of `AGENT.md` gains one line: the file's path, its format, and
  that `source`-ing it (or pointing a framework at it) gives the shell the same ports and URLs. The line is
  omitted for a shared child's primary-file path and names `.spwn/forks/<slug>/env` instead.
- **FR-10 `status` shows it.** `spwn status` prints the env file's path on its own line, and `--json` carries
  `env_file: {path, format}` with the path relative to the worktree, so hosts (R11, R12) can find it without
  parsing `spwn.toml`.

### Non-functional

- **NFR-1** No secret value is ever written outside the FR-4 opt-in, and never to a path git would track; the
  `secrets` list, not the template, is the only gate (design §9: `agentctx` must not "include secrets unless
  `[env_file] secrets` lists them").
- **NFR-2** Writing the file is atomic (write a temp file in the same directory, then rename), so a reader never
  sees a half-written file during a re-`up` or fork.
- **NFR-3** The file is derived state: deleting it is harmless and the next `up` or resume restores it. `doctor`
  reports nothing about it.
- **NFR-4** Unit tests need no Docker, daemon or Postgres: rendering is tested with golden files in
  `internal/agentctx/testdata`; the engine's lifecycle is tested with the fake runtime and a `t.TempDir()`
  worktree, including a real `git init` for the check-ignore rule.

## Interface

```toml
[env_file]                                  # all keys optional; the table itself is optional
path = ".env.local"                         # default ".spwn/env"; relative to the worktree, inside it
format = "dotenv"                           # or "json"
environment = { DATABASE_URL = "{{ volumes.pgdata.url }}", PORT = "{{ ports.api }}" }
secrets = ["STRIPE_KEY"]                    # written only when listed; path must be gitignored
```

`.spwn/env` for the spec's full example, lock off, two ports:

```dotenv
# spwn env 01M8F4VVCJNDDGE2P67YAR7YE4: written by spwn up; do not edit
SPWN_ENV_ID=01M8F4VVCJNDDGE2P67YAR7YE4
SPWN_ENV_SLUG=sij3
SPWN_PARENT_ID=
SPWN_WORKTREE=/Users/mark/code/orders
SPWN_PORT_API=48280
PORT=48280
SPWN_PORT_PG=48281
PGPORT=48281
SPWN_URL_API=http://api.sij3.localhost:8642
DATABASE_URL="postgres://postgres:dev@127.0.0.1:48281/orders?sslmode=disable"
```

```bash
source .spwn/env && go test ./...          # tests hit this env's Postgres
spwn status                                # ... env file .spwn/env (dotenv)
spwn status --json | jq .env_file          # {"path": ".spwn/env", "format": "dotenv"}
```

`AGENT.md`, Ports section, added line:

```text
The same ports and URLs are in `.spwn/env` (dotenv): `source` it, or point your framework at it.
```

## Acceptance criteria

- [x] `spwn up` on a process-service world writes `.spwn/env` at `ready` with the FR-3 variables in order, before
      the env is `running`; `spwn status` shows `running` and the file exists. (unit, fake runtime)
- [x] `[env_file].environment` templates render with ports and volume URLs; a key set in both the automatic set and
      `environment` takes the `environment` value. (unit, golden file)
- [x] `format = "json"` writes a flat object with sorted keys and the `_spwn` marker. (unit, golden file)
- [x] Dotenv quoting: values with a space, a `#`, quotes, a backslash, a `$`, a backtick, a newline and an empty
      value round-trip through `sh -c '. ./env && printf %s "$X"'`. (unit; dotenv libraries are not exercised)
- [x] A secret is written only when listed in `secrets`; with `secrets` empty, a template that names a secret is
      rejected by `spwn check` (existing rule) and the file has no secret value. (unit: the no-secret-on-disk check
      of the lifecycle test now includes the env file)
- [x] With `secrets` non-empty and `path = ".env.local"` not gitignored, `up` fails before writing and the error
      names the path; adding `.env.local` to `.gitignore` makes the same `up` succeed and the file is 0600. (unit,
      real `git init` in `t.TempDir()`)
- [x] An existing `.env.local` without the marker makes `up` fail naming the file; one with a marker is overwritten.
      (unit)
- [x] A re-`up` after `spwn down` of the same worktree writes the new env's id and ports; the previous file is gone
      after `down`. (unit)
- [x] A fork with `worktree = "clone"` writes the child's file in the child's worktree with the child's ports; the
      parent's file is unchanged. (unit)
- [x] A fork with `worktree = "shared"` writes `.spwn/forks/<slug>/env` and leaves `.spwn/env` alone; the child's
      `down` removes only its own. (unit)
- [x] A parked env keeps its file; resuming rewrites it (same content when ports were kept). (unit, lock world)
- [x] `spwn check` rejects `path = "/tmp/env"` and `path = "../env"` with file:line errors. (unit)
- [x] `AGENT.md` carries the FR-9 line with the configured path; golden files updated. (unit)
- [x] `spwn status` and `spwn status --json` report the path and format. (unit, CLI)
- [x] Manual walk with the built binary: `source .spwn/env` in the worktree, then `curl http://127.0.0.1:$WEB_PORT/`
      answers; after `spwn down` the file is gone and `.spwn/.gitignore` still ignores the directory.
- [x] `gofmt -l .`, `go vet ./...`, `go test ./...` and `go test -race ./...` pass.

## Out of scope

- **Containers reading the file.** A container gets its `environment`, its secrets and the automatic variables, and
  nothing else (spec "Environment of a service", PRD 014 FR-16). The file is for the worktree side.
- **`spwn mcp` resolving its env from `.spwn/env`** (design §7 lists it as the second step). The registry's
  worktree index already answers for every env that has a distinct worktree, and a shared child has none, so the
  file would not help it either. Revisit if a host runs `spwn mcp` outside the worktree.
- **Writing into a file the user already maintains**, such as appending spwn's lines to an existing `.env`. FR-6
  refuses instead; `include_in` does that job for context files, not env files.
- **Volume URLs and per-service hosts as automatic variables.** Repos that want them add them under
  `[env_file].environment` with templates (`{{ volumes.pgdata.url }}`, `{{ services.postgres.host }}`).
- **`doctor` checks** for stale env files in worktrees whose env is gone (NFR-3 makes them harmless).
- Windows paths and permissions (outside WSL is a v1 non-goal).

## Edge cases and failure modes

- **`up` fails after `ready` hooks but before the file is written:** the env is `failed` with no file; the next `up`
  writes it. Nothing reads the file before `running`.
- **Crash or `kill -9` mid-write:** the temp-file-and-rename of NFR-2 leaves either the old file or the new one.
  `doctor` has nothing to reconcile.
- **Ports change on resume** (a parked env lost its block to another holder, PRD 013): the resume's `ready` rewrites
  the file; an app started from the old values is the same situation as today with `AGENT.md`, and `status` tells
  the truth.
- **Two envs, one worktree** (`shared` forks): the primary owns `path`; children write under their own state
  directory (FR-2). A `source .spwn/env` in a shared worktree always means the primary.
- **`path` inside `.spwn/` but not `env`** (say `.spwn/app.env`): allowed; `.spwn/.gitignore` covers it, and
  `down`'s existing cleanup of `.spwn/` for clone forks removes it with the directory.
- **Marker present but from another project** (the worktree was re-pointed at a different `spwn.toml`): overwritten,
  since the marker is spwn's and the content is derived state.
- **A secret fails to resolve** at `up`: `up` already fails for a required secret (PRD 002); an optional one that is
  unset is omitted from the file, not written empty.
- **Value with a newline in dotenv:** quoted and escaped per FR-5; readers that cannot parse escapes see one
  quoted token, never a second variable.
- **`git` missing on the host** with `secrets` non-empty: the check-ignore rule cannot run, so `up` fails with an
  error that says so (git is a declared host dependency, design §0).

## Open questions / decisions

- **Decision (2026-11-27, user):** PRD approved as drafted, then amended the same day: preview URLs are automatic
  variables after all (`SPWN_URL_<ROUTE>`, one per http port with a route, proxy on), added to the same list every
  service, hook and container receives so the file stays equal to a host process's view. `format` stays explicit
  (a `.json` path does not imply JSON).
- **Decision (2026-11-27):** dotenv values escape `$` and the backtick as well, and keep a newline literal inside
  the quotes instead of writing `\n`: sh does not expand `\n` in double quotes but does expand `$`, and dotenv
  libraries accept a quoted multi-line value. Docker `--env-file` was dropped from the rationale, since it reads
  quotes literally and containers never read this file (Out of scope).
- **Decision (2026-11-27):** the written path and format are recorded on the env record, so `down` and `status`
  find the file without the spec; `status` shows the path relative to the worktree.
- **Decision (2026-11-27):** the engine builds the variable list from the same code that feeds host processes
  (`envFileVars` in `internal/engine`) and `internal/agentctx` only renders, writes and removes, keeping the
  package table of design §9.
- **Decision (2026-11-27, drafted):** `SPWN_CONTEXT` stays out of the file. It points at a 0600 hooks-only file and
  has no meaning to an app or a shell.
- **Decision (2026-11-27, drafted):** refuse to overwrite an unmarked file rather than merge into it (FR-6). Merging
  would make spwn edit a user's file, which the project avoids everywhere else (Compose files, `.gitignore`).
- **Decision (2026-11-27, drafted):** the check-ignore rule applies only when secrets are listed (FR-4). Ports and
  ids in a committed file are a nuisance, not a leak, and a warning for that case can come later.
