# 009: spwn doctor

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08
**Requirements:** NFR reliability: "After a crash or `kill -9`, `spwn doctor` reconciles the registry with no leaked
ports, containers or data dirs"; overview workflow 6 ("Nothing leaks")
**Related:** [design §2, §9 `doctor`, §12](../../design/001-architecture.md); [007](007-daemon.md) (adoption);
the leftovers named in [004](004-golden-snapshots-and-reset.md), [005](005-world-fork.md) NFR-2 and
[006](006-container-driver.md) FR-16

## Summary

`spwn doctor` compares what the registry says with what is really on the machine (processes, containers,
networks, data roots, snapshots, worktree index, daemon files) and reports every mismatch. `spwn doctor --fix`
repairs them, so that after any crash the machine holds exactly the envs the registry knows, each supervised or
stopped, and nothing else. Its structured report is also the oracle the teardown tests assert against.

## Problem / motivation

Overview workflow 6: "a week of heavy agent use leaves no orphaned containers, ports or data on the machine."
Each milestone so far has had crash paths that leave something for later: a `kill -9` mid-fork, a dead golden
build, a container paused when spwn died, a staging snapshot directory, a container that started before its id
was recorded. Several PRDs already say "`spwn doctor` (milestone 3) will find it"; this is that command.

## User stories

- As a **developer**, after my laptop crashed mid-fork, I want one command that tells me what is left over and
  cleans it up.
- As a **platform engineer**, I want a check I can run from cron or CI that exits non-zero when anything leaked.
- As a **spwn developer**, I want every teardown test to end with "doctor finds nothing".

## Requirements

### Functional

**Checks** (each finding names its kind, the env or path, what is wrong, and the fix)

- **FR-1: Orphaned envs.** A record whose owner is gone while services still run: fixed by starting the daemon,
  which adopts it (007 FR-10).
- **FR-2: Dead envs.** A record in `running`, `degraded`, `starting` or `provisioning` whose owner is gone and whose
  services are all dead: marked `stopped` (or `failed` if it never reached `running`), data kept.
- **FR-3: Frozen services.** A service process stopped by `SIGSTOP` or a container left paused (an interrupted
  fork, 005 NFR-2): continued.
- **FR-4: Unrecorded containers and networks.** Containers and networks labelled `spwn.env=<id>` with no record:
  removed.
- **FR-5: Unrecorded data.** Data roots under `data_root/envs/` and `data_root/builds/` with no record, and fork
  points `fork@<id>` whose env is gone: destroyed with the right backend (ZFS datasets and btrfs subvolumes
  included).
- **FR-6: Staging leftovers.** `.tmp-*` staging directories in the snapshot store that no build or save holds a lock
  on: removed.
- **FR-7: Dead builds.** Golden-build envs (`build <name>`) whose owner is gone: brought down (as the next build of
  that snapshot does, 004 decision).
- **FR-8: Registry links.** Worktree index entries pointing at missing records, `children` naming missing envs,
  and a `parent` that is gone: removed or cleared. A clone-mode child whose worktree no longer exists keeps its
  record but loses its worktree path in reports.
- **FR-9: Daemon files.** A socket or lock with no live daemon behind it: removed.
- **FR-10: Port overlaps.** Two records holding overlapping port blocks (a bug, never expected): reported, not
  fixed automatically.
- **FR-11: Host health** (informational, never "fixed"): container runtime reachable when any spec uses images; the
  backend `data_root` would use, with the `zfs allow` or btrfs hint when permissions are missing (003 FR-8); whether
  the proxy port is free or held by the daemon; whether `*.localhost` resolves for the system resolver (spec
  decision: browser-only on macOS, so this is information, not an error).

**Behaviour**

- **FR-12: Check is read-only.** `spwn doctor` (alias `--check`) changes nothing, takes no lock, starts no daemon,
  and exits 0 when there is nothing to fix, 1 when there are findings, 2 on usage errors. `--json` prints
  `{"ok": bool, "findings": [{kind, severity, env, path, message, fix}]}`.
- **FR-13: Fix.** `spwn doctor --fix` applies every fix, in dependency order (thaw before stop, containers before
  networks, records before data), then checks again and reports what remains. It routes through the daemon when one
  runs (it is the only registry writer, 007 FR-4) and otherwise takes the registry and daemon locks so no daemon
  starts mid-fix.
- **FR-14: Confirmation.** On a terminal, `--fix` lists destructive fixes (removing containers, data roots,
  snapshots) and asks before applying them; `--yes` skips the question, and without a terminal `--yes` is required
  for destructive fixes. Non-destructive fixes (thaw, mark stopped, drop dangling links) never ask.
- **FR-15: Scope.** `doctor` only ever touches things spwn created: records in its registry, paths under its
  `data_root` and state directory, containers and networks with its labels. It never removes a worktree that holds
  work (005 FR-13 rules apply).

### Non-functional

- **NFR-1:** `spwn doctor` on a machine with 8 envs finishes in under 2 s (container checks dominate).
- **NFR-2:** Every fix is idempotent: `--fix` twice in a row reports nothing the second time.
- **NFR-3:** The checks are a library (`internal/doctor`) the engine's tests call directly as their oracle.

## Interface

```text
$ spwn doctor
3 problems
  frozen     k7mq  service postgres (container spwn-orders-k7mq-postgres) is paused   fix: unpause
  orphan     -     container spwn-orders-p2xd-api has no env record                  fix: remove container
  data       -     data root ~/.local/state/spwn/data/envs/01JC52... has no env       fix: destroy (412 MB)
$ spwn doctor --fix --yes
fixed 3, nothing left
```

## Acceptance criteria

- [x] Each check (FR-1 to FR-10) has a test that creates the condition, sees exactly that finding, fixes it, and sees
      a clean report afterwards.
- [x] `kill -9` at each of these points, then `spwn doctor --fix --yes`, leaves no container, network, data root,
      staging directory, fork point, index entry or held port that no record accounts for: during `up` after
      allocation, during a golden build's steps, during a fork's pause, after a fork's worktree copy, during a save,
      and of the daemon with envs running.
- [x] After the daemon's `kill -9`, `doctor` reports the orphaned envs and `--fix` brings them back under a daemon
      without restarting healthy services.
- [x] `spwn doctor` changes nothing: a test snapshots the registry, data root and container list before and after.
- [x] Exit codes 0, 1 and 2; `--json` matches a golden file.
- [x] `--fix` without a terminal and without `--yes` applies only non-destructive fixes and says what it skipped.
- [x] The failure-injection teardown tables in the engine use `doctor.Check` as their oracle.
- [x] `doctor` never touches a container without spwn's labels or a path outside spwn's directories (a decoy
      container and directory survive `--fix --yes`).

## Out of scope

- Repairing a corrupted registry file (it is reported as unreadable, and `--fix` moves it aside).
- Cleaning up other users' envs; cross-machine state (R23).
- Reaping idle or expired envs (R21).

## Edge cases and failure modes

- The container runtime is down: container checks report "runtime unreachable" and are skipped, not treated as
  "no containers".
- A data root on ZFS whose dataset was destroyed by hand: the record's data is reported missing (the env cannot be
  started); `--fix` does not invent data.
- A pid reused by an unrelated process: identity checks (pid and start time) mean it is never signalled.
- `doctor --fix` interrupted: it can be run again; fixes are idempotent.

## Open questions / decisions

- **Decision (proposed):** the daemon does not run doctor's destructive fixes on its own schedule; reaping is
  R21 (P1), and destroying data needs a person's or a policy's say.
- **Open:** should `spwn up` run `doctor --check` silently and print one line when it finds leftovers, so problems
  surface without anyone remembering to run it?
- **Decision (library):** bringing down a dead golden build (FR-7) is a non-destructive fix: its data is a throwaway
  build root, which the next build of that snapshot reaps without asking anyway (004 decision).
- **Decision (library):** an unreadable record file is moved aside to `<id>.json.corrupt-<unix time>`. The ids of
  record files in place (readable or not) and of moved-aside ones still protect their containers, networks, data
  roots and fork points, which doctor never removes, so a person can recover the record. Links and index entries to
  a moved-aside record count as dangling; `Fix` checks again after moving records aside so one run repairs them.
- **Decision (library):** `Fix` applies a destructive fix only to a finding its first check reported, so a
  confirmation built from `Check` lists exactly what gets removed.
- **Decision (library):** frozen services (FR-3) are reported whatever the owner's state; a `Check` during a live
  fork may show them briefly. `Fix` runs with the registry lock held, so no fork is mid-way then.
- **Decision (library):** when container state cannot be known (no driver, or the runtime does not answer), an env
  with container services is never reported dead; one host finding says the container checks were skipped.
- **Decision (library):** FR-9 covers the daemon socket only; the singleton lock is an `flock` on `<state>/lock`,
  which a dead process cannot hold, so its file is never stale.
- **Decision (library):** the FR-11 backend check runs `fs.Detect`, which creates and removes a probe directory in
  `data_root`; nothing lasting changes. Unreadable record files and worktree index entries are found through
  `registry.FileStore` (`Scan`, `IndexEntries`, `UnindexKey`); a `Store` that is not a `FileStore` skips those two
  checks.
- **Decision:** `spwn doctor` (check only) runs in the CLI and never needs a daemon; `--fix` sends one job to the
  daemon, the only registry writer, which starts one if needed. A daemon that starts adopts orphaned envs on its
  own, so `fixed N` counts the problems found before that are gone after, not only the fixes the job applied.
- **Decision:** the confirmation prompt appears only when stdin is a real terminal (a termios check, since
  `/dev/null` is also a character device). Otherwise destructive fixes are skipped with a line saying how many.
- **Verified (2026-11-08):** on a demo world, kill -9 of the daemon and of one service, then `spwn doctor` reported
  both orphaned envs and the stale socket; `--fix` brought them under a new daemon, restarted only the dead service,
  and kept the healthy one's pid. A service frozen with SIGSTOP was reported and thawed.
- **Verified (2026-11-08):** `TestKill9ThenDoctorFix` (`cmd/spwn/crash_e2e_test.go`) kills the daemon at every
  point in the list, using hooks and build steps or a test-only failpoint to stop there. Then `doctor --fix --yes`
  exits 0, `doctor` is clean, and `down` leaves no env, data root or held port.
- **Finding:** a service frozen by a fork or save pause whose parent is the daemon is not left frozen when the
  daemon dies. Its process group becomes orphaned while stopped, so the kernel sends it SIGHUP and SIGCONT. It
  resumes, or exits on SIGHUP and is restarted on adoption. A service the daemon adopted (not its child) stays
  frozen; the table's "after adoption" cases check that doctor reports it and thaws it in place, same pid.
