# 007: Per-user daemon and detached verbs

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08
**Requirements:** NFR reliability ("`up` is idempotent; after a crash or `kill -9`, `spwn doctor` reconciles"), NFR
footprint ("no daemon beyond the shared proxy and registry"); hosts R14 (008) and enables R9 (milestone 6)
**Related:** [design §1, §1.1, §1.2, §2, §11 milestone 4](../../design/001-architecture.md); changes
[002](002-foreground-env-lifecycle.md) FR-17, [004](004-golden-snapshots-and-reset.md) FR-11,
[005](005-world-fork.md) FR-4 and FR-10; [008](008-preview-proxy.md), [009](009-doctor.md)

## Summary

One long-lived process per user, `spwn daemon`, takes over what the attached `spwn up` does today: it supervises
every env's services, writes the registry, and runs long verbs as jobs. `spwn up`, `fork`, `reset` and `down` then
return as soon as their job finishes, instead of holding a terminal open. `--foreground` keeps today's attached
behaviour for CI, devcontainers and anything that cannot leave a process behind.

## Problem / motivation

Today every env needs a terminal: `spwn up` and `spwn fork` stay attached as the env's owner, `reset` has to take an
env over by stopping its owner, and `quiesce = "stop"` is refused because a stopped service's owner would restart
it. A Claude Code hook cannot leave `spwn up` running (milestone 7), and an agent calling `env_fork` over MCP
(milestone 6) cannot either. The design always meant the attached owner to be a stop-gap (002 decision).

## User stories

- As a **Claude Code hook**, I want `spwn up` to return once the env is ready, so that the session can start.
- As an **agent**, I want `spwn fork` to return the new world's ports and URL and leave it running.
- As a **developer**, I want my envs to keep running when I close the terminal that started them, and to come back
  under supervision if the daemon crashes.
- As a **CI job**, I want `spwn up --foreground` to keep everything inside my process, as today.

## Requirements

### Functional

**The daemon**

- **FR-1: Lazy start.** The first verb that mutates an env (`up`, `down`, `fork`, `reset`, `snapshot`) starts
  `spwn daemon` if none answers: the same binary, re-executed in its own session with stdio on
  `$XDG_STATE_HOME/spwn/daemon.log`, and the verb waits up to 10 s for its socket.
- **FR-2: One per user.** The daemon holds an exclusive lock on `$XDG_STATE_HOME/spwn/daemon.lock`; a second one
  exits at once. Its socket is `$XDG_RUNTIME_DIR/spwn/daemon.sock` (fallback `$XDG_STATE_HOME/spwn/daemon.sock`),
  in a directory with mode 0700, and the socket itself is 0600.
- **FR-3: Exit when idle.** With no live env and no job for 10 minutes, the daemon exits. `spwn daemon stop` asks it
  to exit now: services keep running (FR-9) and are adopted by the next daemon.
- **FR-4: Only writer.** While a daemon runs, it is the only process that writes the registry. Read-only verbs
  (`status`, `list`, `logs`, `check`, `snapshot --list`) read files directly and never start a daemon.
- **FR-5: Caller environment.** Every request carries the caller's environment and working directory; hooks,
  services and the container CLI run with them, never with the daemon's own (design §1.1). Secrets therefore
  resolve from the caller's environment at the time of the verb, as today.
- **FR-6: Versions.** The socket reports the daemon's build version. A client of another version asks the daemon
  to re-exec itself as the client's binary; the new process adopts every env (FR-10). A daemon never runs two
  versions of the engine at once.

**Jobs**

- **FR-7: Long verbs are jobs.** `up`, `fork`, `reset`, `snapshot` and `down` start a job and stream its progress
  (the same lines as today) to the client, which exits with the job's result: 0 and the same stdout as today, or
  the same error and exit code. Mutations of one env are serialized; jobs for different envs run concurrently.
- **FR-8: Detach and cancel.** `--detach` prints the job id and returns at once; `spwn job attach <id>` resumes the
  stream. Ctrl-C in the client cancels the job (the env is left as an interrupted `up` leaves it today:
  `stopped`, nothing torn down), and `--detach` jobs can be cancelled with `spwn job cancel <id>`.

**Supervision and adoption**

- **FR-9: Services outlive the daemon.** Services keep running when the daemon exits or crashes: process services
  are in their own process groups with output in their log files (already so), containers are detached.
- **FR-10: Adoption.** On start, the daemon adopts every env whose owner is gone: process services whose pid and
  start time still match, and containers that are running, are supervised again; services that died are restarted
  per their policy. An adopted process is watched by polling (it is not the daemon's child); once it exits and is
  restarted, the daemon is its parent again. Adoption never touches an env owned by a live `--foreground` process.
- **FR-11: Restart policy** works as today (002 FR-10, 006 FR-14) for every env the daemon owns.

**Verbs in daemon mode**

- **FR-12: `up`** returns once the env is `running` (or failed), printing the same summary as today; the env keeps
  running under the daemon. `up --foreground` is today's behaviour, unchanged, and records the CLI as owner.
- **FR-13: `fork`** returns once the child is running, printing the same summary or `ForkResult` JSON as today; the
  child stays running. `quiesce = "stop"` is now accepted: the daemon stops the owning services, copies, and starts
  them again without its supervisor treating the stop as a failure (it was refused until the daemon existed,
  PRD 005 FR-4).
- **FR-14: `reset`** happens in place: the daemon stops the services, restores the data, and brings them back.
  The takeover of 004 FR-11 remains only for envs owned by a `--foreground` process.
- **FR-15: `down`** brings an env and its descendants down through the daemon, as today.
- **FR-16: Foreground owners.** An env owned by a live `--foreground` process stays that process's: the daemon
  does not adopt it, and `down`, `reset` and `fork` act on it exactly as today.

### Non-functional

- **NFR-1:** The daemon's resident memory stays under 50 MB with 8 envs and the proxy (spec NFR footprint).
- **NFR-2:** `kill -9` of the daemon leaves every service running; the next verb starts a daemon that adopts them,
  and nothing restarts that was healthy.
- **NFR-3:** A request round trip for a read verb served by the daemon, and the job start for a mutating verb,
  each take under 20 ms.
- **NFR-4:** No new dependencies: `net/http` over a Unix socket, JSON bodies, chunked responses for job streams.

## Interface

```bash
spwn up [--foreground] [--detach]     # returns when ready (daemon mode) or stays attached (--foreground)
spwn fork [--detach] ...              # returns when the child is running
spwn reset [--detach] ...             # in place
spwn job attach <id> | cancel <id> | list
spwn daemon [stop | status]           # status: pid, version, uptime, envs, jobs
```

## Acceptance criteria

- [x] `spwn up` with no daemon running starts one, streams progress, prints the ready summary and exits 0 while the
      env keeps running; `spwn status` shows the daemon as owner.
- [x] A second `spwn up` in another worktree reuses the daemon (no second daemon process).
- [x] Two concurrent mutating verbs on one env run one after the other; on two envs they overlap.
- [x] `kill -9` of the daemon leaves services running; the next `spwn status` still shows them alive; the next
      mutating verb starts a daemon that adopts them; a service killed while no daemon ran is restarted on adoption.
- [x] A service the daemon adopted (not its child) that exits non-zero is restarted 3 times, then the env is
      `degraded`.
- [x] The daemon exits after its idle timeout with no live envs (tested with a short timeout); `spwn daemon stop`
      leaves services running.
- [x] Hooks and services started through the daemon see the caller's environment, not the daemon's (a variable set
      only in the client's environment reaches a hook).
- [x] A client built with a different version makes the daemon re-exec and adopt, with no service restarted.
- [x] `fork` with `quiesce = "stop"` stops and restarts the owning services, counts no restarts, and gives a
      consistent copy.
- [x] `reset` of a daemon-owned env happens in place, with no takeover message, and the env keeps its id and ports.
- [x] `up --foreground` behaves exactly as milestones 1 to 3 (their tests pass unchanged with `--foreground`).
- [x] Ctrl-C during a streaming `up` cancels the job and leaves the env `stopped`; `--detach` plus
      `spwn job attach` shows the same stream.
- [x] The socket directory is 0700 and the socket 0600.
- [x] The failure-injection teardown table runs through the daemon too and leaves nothing behind.

## Out of scope

- The idle and TTL reaper and `max_envs` / `max_forks` limits (R21, P1); the daemon only needs the hooks for them.
- MCP (milestone 6), Claude Code install (milestone 7).
- Running the daemon as a system service (launchd, systemd); it is started on demand.
- Remote placement and the team server (R23).

## Edge cases and failure modes

- The socket path exceeds the OS limit (about 104 bytes on macOS): the daemon uses the shorter fallback and says so.
- A stale socket file with no daemon behind it: the client removes it under the lock and starts a daemon.
- The daemon crashes mid-job: the client sees the stream end without a result, reports it, and the env is left in
  its last recorded state for the next daemon to adopt or `doctor` to reconcile.
- Two clients race to start a daemon: the lock lets one win; the other connects to it.
- The caller's environment contains secrets: they live only in the daemon's memory for the job's duration and are
  never written to `daemon.log`.

## Open questions / decisions

- **Decision (proposed):** the daemon exits after 10 idle minutes rather than staying resident, to keep "no daemon
  beyond the shared proxy and registry" literal: while envs run, the proxy needs it anyway.
- **Decision (proposed):** supervision of adopted processes polls every 500 ms (pid plus start time); a process
  the daemon itself spawned is waited on directly.
- **Decision (proposed):** `--foreground` stays a first-class mode, not a debug flag, for CI, devcontainers and
  Coder workspaces that cannot leave a process behind (design §1).
- **Decision:** `spwn up` in daemon mode ends its summary with "(the env keeps running; `spwn down` destroys it)",
  for users coming from the attached behaviour.
- **Decision:** `SPWN_FOREGROUND=1` is the same as `--foreground` on every verb, so CI and devcontainers set it once.
  The milestone 1 to 3 end-to-end tests run with it set and pass unchanged.
- **Decision:** `up` of an env the daemon already supervises and that is running returns its status without
  touching it (idempotent), instead of starting the services a second time.
- **Decision:** re-exec uses `exec(2)`, so the daemon keeps its pid. On start it therefore adopts every env it
  owns on record but does not supervise in memory, not only envs whose owner is dead.
- **Decision:** the daemon rebuilds the proxy route table when every job ends, as well as every 500 ms, so the URLs
  `up` and `fork` print answer at once.
- **Verified (2026-11-08):** every criterion above has a test (`cmd/spwn/daemon_e2e_test.go` runs the real binary;
  `internal/daemon`, `internal/engine/supervise_test.go`, `internal/job`). The kill -9 adoption and re-exec were also
  checked by hand on macOS. The whole suite, with `-race` and the Postgres and btrfs tags, also passes in the Linux
  test runner image (`testdata/ci/run.sh`).
