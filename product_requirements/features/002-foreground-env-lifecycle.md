# 002: Foreground env lifecycle: ports, process services, hooks

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08 (implemented)
**Requirements:** R2, R3, R8
**Related:** [spec](../spec/spwn-toml-v1.md) "Lifecycle and hooks", "Ports and preview URLs", "Services";
[design §1, §2, §3, §5, §11 milestone 1](../../design/001-architecture.md); depends on [001](001-spwn-toml-parser.md)

## Summary

`spwn up` in a worktree allocates the env an id, a slug and its own block of ports, runs the `create`,
`provision` and `ready` hooks, starts `run` services in stage and dependency order, waits for their readiness
checks, and keeps them running. `spwn down` tears it all back down. This is milestone 1 of the design: the
smallest end-to-end env, with no data forking, containers or daemon yet.

## Problem / motivation

Overview workflow 2: four agents on one laptop, each running the full app, with no port collisions and no manual
setup. Today every dev server wants 3000. This feature is the base every later one stands on: forks (R6) need a
running env to fork, and the benchmark (R15) needs `up` to be fast and repeatable.

## User stories

- As a **power user**, I want `spwn up` in each of four worktrees to give each one its own ports, so that four
  copies of my app run at once.
- As an **agent**, I want every service and hook to receive its ports as environment variables, so that I never
  guess a port.
- As a **developer**, I want `npm ci` to be skipped on re-`up` when `package-lock.json` has not changed, so that
  re-running `up` is cheap.
- As a **developer**, I want `spwn down` to leave no process or port behind, even after `spwn up` was killed.

## Requirements

### Functional

**Env identity and registry**

- **FR-1:** `up` resolves the worktree as the git root of the cwd and loads its spec with `config.Load` (001).
  Diagnostics with errors abort `up` with exit 1 and the same output as `spwn check`.
- **FR-2:** A new env gets a ULID id and a 4-character lowercase base32 slug, unique among registered envs. Its
  record is written to `$XDG_STATE_HOME/spwn/envs/<id>.json` (tmp + rename) and indexed by worktree path. A
  re-`up` in the same worktree reuses the id, slug and, if still free, the port block (spec "Allocation").
- **FR-3:** Allocation (id, slug, port block) runs under the machine-wide lock `$XDG_STATE_HOME/spwn/lock`, so two
  concurrent `up`s never take the same block.

**Ports (R2)**

- **FR-4:** The machine-wide range comes from `$XDG_CONFIG_HOME/spwn/config.toml` `port_range`, default
  `41000-49999`. Block size is the number of named ports rounded up to 10.
- **FR-5:** The allocator starts at `hash(env.id) mod blocks` and takes the first block that no registered env
  holds and where every port passes a bind test on 127.0.0.1. Each named port's host port is
  `block base + offset`.
- **FR-6:** Each named port is exported to every service and hook as its `env` name (default `<NAME>_PORT`) and as
  `SPWN_PORT_<NAME>`.

**Services (R3)**

- **FR-7:** `run` services start with `sh -c` (or `[shell]`) in `cwd` (default the worktree), in their own process
  group, with stdout and stderr appended to `.spwn/logs/<service>.log`. Their environment is the caller's
  environment, plus `[env_file].vars`, plus the service's `env`, plus the spwn variables (FR-14), each rendered
  with templates.
- **FR-8:** Order: `infra` services start before `provision` hooks, `app` services after. Within a stage, a
  service starts only after everything in its `depends_on` is ready. Independent services start concurrently.
- **FR-9:** Readiness per spec (`http`, `tcp`, `cmd`, `log`): all given checks must pass within `timeout`
  (default 60 s), polled every `interval` (default 500 ms). A service with no `ready` is ready once started. A
  `log` check matches lines written after this start, not lines from an earlier run.
- **FR-10:** `restart = "on-failure"` (default): a service that exits non-zero is restarted up to 3 times, after
  which the env is `degraded` and the others keep running. `restart = "no"`: the env is `degraded` on exit.
- **FR-11:** Stop sends `stop_signal` (default `SIGTERM`) to the process group, waits `stop_timeout` (default
  10 s), then sends `SIGKILL` to the group. Services stop in reverse dependency order.

**Hooks (R8)**

- **FR-12:** Hook points in this feature: `create` (after allocation), `provision` (after infra is ready), `ready`
  (after app is ready) and `teardown` (before services stop on `down`). Hooks in one point run in file order,
  each with `sh -c` in `cwd`, with `timeout` (default 10 m) and `on_fail` (`abort` fails the env, `warn` logs and
  continues). Output goes to `.spwn/logs/hooks.log` and, in the foreground, to stderr.
- **FR-13:** `inputs`: before running, spwn hashes the hook's `run` string and the sorted paths and contents of
  every file matching its globs (`**` supported). If the hash equals the last successful run's, stored in
  `.spwn/hooks/<point>.<name>.hash`, the hook is skipped and logged as skipped. The hash is written only after
  success.
- **FR-14:** Every hook and service receives `SPWN_ENV_ID`, `SPWN_ENV_SLUG`, `SPWN_PARENT_ID` (empty here),
  `SPWN_PHASE` (hooks only), `SPWN_WORKTREE`, `SPWN_PORT_<NAME>`, `SPWN_URL_<ROUTE>` (one per preview URL,
  since PRD 016), every `[env_file].vars` value, and
  `SPWN_CONTEXT`: the path of `.spwn/context.json`, the resolved template context minus secrets.

**Templates and secrets**

- **FR-15:** Runtime rendering fills `env.*`, `worktree.path`, `git.branch`, `git.sha`, `ports.*`,
  `services.*.host` (`127.0.0.1`), `state.dir`, and `proxy.<route>.url` (rendered as
  `http://<route>.<slug>.localhost:8642` even though the proxy ships in milestone 3).
- **FR-16:** `[secrets] provider = "env"` resolves each `refs` value as a variable name in the caller's
  environment; `generate` names get a fresh random value on each `up`. Secrets are injected only where a service
  or hook asks for them, are never written to disk (including `context.json` and logs), and an unresolved ref fails
  `up` when `required = true`.

**Verbs**

- **FR-17:** `spwn up` runs in the foreground until the daemon exists (milestone 3): it prints progress to stderr,
  prints a ready summary (id, slug, state, ports, URLs) to stdout (`--json`: the env record), then stays attached
  and supervises its services. `SIGINT` or `SIGTERM` to it stops the services (FR-11) and leaves the env
  `stopped` with its id and block kept. The registry records the foreground process's pid and start time as the
  env's owner.
- **FR-18:** `up` is idempotent and resumes: running it against a `stopped` or `failed` env reuses the id and
  block, skips hooks whose inputs are unchanged, and starts what is not running. Running it while another live
  owner holds the env exits 1 with "env <slug> is already up (pid N)".
- **FR-19:** A failing step sets the env `failed`, keeps logs, stops nothing that is running, prints which step
  failed and the last 20 lines of its log, and exits 1 (spec "What `spwn up` does").
- **FR-20:** `spwn down`: if a live owner exists, sends it `SIGTERM` and waits for it to exit; otherwise stops the
  recorded process groups directly, after checking pid and start time still match. Then runs `teardown` hooks,
  removes the registry record, the worktree index entry and `context.json`, and frees the block. Logs and hook
  hashes stay in `.spwn/`. `down` on a worktree with no env exits 0.
- **FR-21:** `spwn status [--json]`: state, each service's pid, liveness and readiness, ports and URLs. `spwn
  list [--json]`: every registered env. `spwn logs [service] [-n 200] [-f]`: tail the log files. All three read
  the registry and files directly.
- **FR-22:** `up` refuses, before allocating anything, a spec that uses a feature not yet built: `image` or
  `compose` services, `[data]` entries, hook `in`, a secrets provider other than `env`. The error names the
  feature and its requirement (e.g. "container services arrive with R16").

### Non-functional

- **NFR-1:** `up` of the spec's minimal example with a trivial server reaches `running` in under 1 s, excluding
  hook and service start-up time.
- **NFR-2:** spwn's own overhead while supervising four services stays under 50 MB RSS.
- **NFR-3:** After `kill -9` of the foreground `up`, `spwn down` leaves no process from the env's groups and its
  ports bindable.
- **NFR-4:** No new third-party dependencies; `**` globbing is implemented on `io/fs.WalkDir`.
- **NFR-5:** Every process spawn goes through `osproc`, every signal targets `-pgid`, and every registry write is
  atomic.

## Interface

```bash
spwn up [--json] [--profile <name>]   # --profile is accepted and rejected with "arrives with R22"
spwn down [--json]
spwn status [--json]
spwn list [--json]
spwn logs [service] [-n 200] [-f]
```

```text
$ spwn up
spwn: env 01JC4Z... (k7mq) allocating ports 41230-41239
spwn: create   go deps ............ skipped (inputs unchanged)
spwn: start    api ................ ready in 1.4s
spwn: ready    k7mq running
  api      http://127.0.0.1:41230   http://api.k7mq.localhost:8642
  metrics  http://127.0.0.1:41231
```

## Acceptance criteria

Verified by the named tests (`go test -race ./...`, repeated with `-count=5` for the engine) and a manual run of
the built binary on 2026-11-08.

- [x] Four `up`s of the same fixture repo in four worktrees, run concurrently, get four disjoint port blocks and
      four running services that each answer on their own port. (`engine.TestFourConcurrentEnvsGetDisjointBlocks`)
- [x] A port held by a foreign listener inside the first candidate block makes the allocator take the next block.
      (`ports.TestAllocate`, `ports.TestAllocateRealListener`)
- [x] Re-`up` after Ctrl-C reuses the id and block; `up` after `down` creates a new env, because `down` destroys
      it. (`engine.TestReUpReusesIDAndBlock`; criterion corrected, see decisions)
- [x] Services start in stage and `depends_on` order, verified by a fixture whose services log start timestamps.
      (`engine.TestStageAndDependsOnOrder`)
- [x] Each readiness check type passes and times out in a table-driven test. (`probe.TestWaitPassesAndTimesOut`,
      `TestWaitLogAppearsLater`, `TestWaitTCPAppearsLater`)
- [x] A service that exits 1 is restarted 3 times, then the env is `degraded` and its siblings keep running.
      (`engine.TestRestartThenDegraded`)
- [x] A service that ignores `SIGTERM` is killed after `stop_timeout`; a service that spawns a grandchild leaves
      no process behind after `down`. (`process.TestStop`, `osproc.TestStopGroup`, `cmd/spwn TestKill9ThenDown`)
- [x] A `create` hook with `inputs` runs on the first `up`, is skipped on the second, and runs again after an input
      file changes or its `run` string changes. (`engine.TestHookInputsSkipAndRerun`, `hooks.TestRunSkipsUnchangedInputs`)
- [x] A failing hook with `on_fail = "abort"` leaves the env `failed` and exits 1; with `"warn"`, `up` continues.
      (`engine.TestHookOnFail`, `hooks.TestRunOnFail`)
- [x] Every variable in FR-14 is present in a hook's and a service's environment; no secret value appears in
      `.spwn/context.json`, `.spwn/logs/*` or `status --json`. (`engine.TestUpServeStatusDown`)
- [x] `kill -9` of the foreground `up`, then `spwn down`, leaves no live process from the env and all its ports
      bindable. (`cmd/spwn TestKill9ThenDown`, against the built binary)
- [x] A spec with an `image` service is refused before any port is allocated, naming R16.
      (`engine.TestUnsupportedRefusedBeforeAllocation`, which also covers compose, data, hook `in`, other secrets
      providers and `--profile`; manual run of `spwn up` on the spec's full example)
- [x] Teardown is tested as heavily as start-up: a failure-injection table fails each `up` step in turn, then runs
      `down`, and asserts no registry record, no live pgid and no held port remain.
      (`engine.TestFailureAtEachStepThenDown`)
- [x] `go test -race ./...` passes with no Docker or network access.

Non-functional targets measured manually on macOS (Apple silicon), 2026-11-08:

| Target | Measured |
| --- | --- |
| NFR-1: `up` to `running` under 1 s, excluding hook and service start-up | 179 ms for four services, including their start-up |
| NFR-2: overhead under 50 MB RSS supervising four services | 12 MB |
| NFR-3: nothing left after `kill -9` of `up`, then `down` | verified by `TestKill9ThenDown` |

## Out of scope

- The daemon, detached `up`, the proxy, the idle and TTL reaper, `doctor` (milestone 3).
- Data entries, snapshots, fork, reset and their hooks (`pre_fork`, `post_fork`, `pre_snapshot`, `post_reset`)
  (milestone 2: R5, R6, R7).
- Container and Compose services, hook `in` (milestone 4: R4, R16).
- Writing `.spwn/env` and `.spwn/AGENT.md` (R10, milestone 5). `[env_file].vars` are injected into processes here
  but not written to a file.
- Profiles and `spwn.local.toml` (R22), secrets providers beyond `env` (R20), `[limits]` enforcement (R21).

## Edge cases and failure modes

- Port range exhausted: `up` exits 1 naming the range and the config key to widen it.
- The worktree index points at an env whose record is missing: treated as a new env; the stale index entry is
  replaced.
- Owner pid reused by an unrelated process after a reboot: the start-time check fails, so the env is treated as
  ownerless and `down` stops its groups directly (after the same check on each group).
- Two `up`s in the same worktree at once: the second waits on the lock, then sees a live owner and exits 1.
- `SIGINT` during `create` hooks: the running hook's group is killed, the env is left `stopped`, and no service
  starts.
- A hook or service writes so much output that the log grows without bound: out of scope here; log rotation is a
  follow-up for the daemon milestone.
- `git` missing or the cwd is not in a repository: exit 2 with a clear message.
- Clock skew between runs does not affect `inputs` skipping, since hashing is content-based.

## Open questions / decisions

- **2026-11-12:** the schema moved to the Compose shape with [PRD 014](014-compose-shaped-schema.md); keys below are the
  earlier names (`stage` → `depends_on` plus the provision default, `ready` → `healthcheck`, `cwd` → `working_dir`,
  `stop_timeout` → `stop_grace_period`, `env` → `environment`, `[env_file] vars` → `environment`). Since 014 the
  env file reaches host processes only, and services start from one dependency graph instead of two stages.

- **Decision (2026-11-08):** until the daemon exists, `up` runs attached and supervises its own services
  (FR-17). When milestone 3 lands, plain `up` becomes detached through the daemon and `--foreground` keeps this
  behaviour, which is what the design already specifies for CI, devcontainers and Coder.
- **Decision (2026-11-08):** the machine-wide lock guards allocation in this milestone. The design drops
  per-write locking once the daemon is the only writer; the lock file and its path stay the same.
- **Decision (2026-11-08):** `on_fail` values are `abort` and `warn`, per spec. The skeleton's
  `hooks.OnFailContinue` is renamed to `OnFailWarn`, and `hooks.Hook` gains `Env` and `Secrets` fields. Done.
- **Open:** should `up` in the foreground also print each service's log lines, prefixed with the service name, as
  `docker compose up` does? Proposed: yes, with `--quiet` to suppress.
- **Open:** `generate` secrets change on every `up` because they can't be persisted. Acceptable for session
  secrets; a stable per-env value would need the secrets provider work in R20.
- **Decision (2026-11-08, implementation):** `down` destroys the env, so a later `up` creates a new id. The
  original acceptance criterion ("re-`up` after `down` reuses the id") contradicted FR-20 and the spec's
  "Allocation" paragraph, which only promises reuse while the env exists; it was corrected.
- **Decision (2026-11-08):** a path-only `ready.http` (e.g. `"/healthz"`) targets the `http` port named like the
  service, else the first `http` port in declaration order. Process services do not declare which ports they own.
- **Decision (2026-11-08):** readiness polling starts at 25 ms and doubles up to `interval`, so a service that is
  ready at once is seen at once; `interval` stays the steady-state rate. Without it every service paid one full
  interval (500 ms).
- **Decision (2026-11-08):** `up` writes `.spwn/.gitignore` containing `*`, so the state directory never shows up
  as untracked files in the user's repo.
- **Decision (2026-11-08):** a `teardown` hook that fails with `on_fail = "abort"` stops `down` and leaves the env
  running; `spwn down --force` skips teardown hooks.
- **Decision (2026-11-08):** interrupting `up` (`SIGINT`) during start-up stops what started and leaves the env
  `stopped`, not `failed`.
- **Decision (2026-11-08):** with `--json`, env verbs report errors as an `api.Response` on stdout, the same shape
  `spwn check` uses; human-readable errors always go to stderr.
- **Decision (2026-11-08):** a hook's process group is stopped when the hook exits, so `daemon &` inside a hook
  does not outlive it. Long-running processes belong in `[services]`.
- **Decision (2026-11-08):** the worktree index canonicalises paths (absolute, cleaned, symlinks resolved), so
  `/var/...` and `/private/var/...` on macOS are the same worktree.
- **Decision (2026-11-10, resource review):** `.spwn/logs/*.log` (services and hooks) and the daemon's `daemon.log`
  are rotated at 10 MB: copied to `<file>.1` and truncated in place, checked every 30 s by the env's supervision and
  by the daemon. spwn is not in the write path (services write to files opened in append mode), so a few lines
  written during the copy can be lost; each log takes at most about 20 MB. `spwn logs --follow` already handles the
  truncation. Package `internal/logrotate`.
