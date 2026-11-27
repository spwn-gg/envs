# 004: Golden snapshots and reset

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08 (implemented; Postgres consistency unverified)
**Requirements:** R7
**Related:** [spec](../spec/spwn-yaml-v1.md) "Golden snapshots", "Hook points"; [design §6](../../design/001-architecture.md);
depends on [003](003-data-entries.md); used by [005](005-world-fork.md)

## Summary

Build a seeded starting point once per change to migrations and seeds, and start every new env from a cheap clone
of it. Let an env, or the agent in it, save its current state as a snapshot and reset back to where it started.

## Problem / motivation

Overview workflow 5: "after a schema or seed change, only the first new environment waits for seeding." Seeding a
realistic database takes minutes; cloning a snapshot takes seconds or less. Reset is the agent's undo: workflow 3
and the launch demo ("one breaks its database and resets it itself") depend on it.

## User stories

- As a **developer**, I want the first `up` after a migration change to build the seeded snapshot and every later
  `up` to clone it, so that new envs are ready in seconds.
- As an **agent**, I want to reset my env's data to where it started after I break it, without losing my code.
- As an **agent**, I want to save my env's state before a risky step and return to that save point later.
- As a **developer**, I want old snapshot versions cleaned up automatically.

## Requirements

### Functional

**Golden snapshots**

- **FR-1: Identity.** A golden snapshot's id is `<name>@<hash>`, where the hash (first 6 hex characters of a
  sha256) covers: the contents of every file matching its `inputs` globs, the snapshot's own definition (`data`,
  `services`, `steps`, `from`), the definitions of the data entries it captures, every `provision` hook, and the
  id of its `from` snapshot. Changing any of them yields a new id.
- **FR-2: Storage.** A snapshot lives at `<data_root>/snapshots/<project>/<name>@<hash>/`, holding one clone of
  each captured entry, the provision hook hashes (003 decision), and `snapshot.json` (id, created time, entries,
  backend, `from`, input hash, size). On ZFS and btrfs it is a native snapshot of a build root; elsewhere a clone.
- **FR-3: Build.** When `up` needs `snapshot:<name>` and no snapshot exists for the current hash, spwn builds it
  in a throwaway build env: allocate a port block and a data root, materialize every data entry (seeded from
  `from` if set, else empty), start the snapshot's `services` (default: the infra services), run `provision` hooks
  and then each of `steps`, run `pre_snapshot` hooks while the services are still up, stop the services
  gracefully, keep only the captured entries, and publish the snapshot. Build logs go to
  `.spwn/snapshot-<name>/logs/` and progress to stderr.
- **FR-4: Layers.** `from = "<other>"` builds the other snapshot first if needed, so `base` → `fixtures` stacks.
  A cycle is rejected by `spwn check` (001).
- **FR-5: Concurrency.** Two `up`s that need the same missing snapshot build it once: the second waits on a
  per-snapshot lock and then clones the result.
- **FR-6: Stale.** With `stale = "rebuild"` (default) a changed hash builds a new snapshot before `up` continues.
  With `stale = "use"`, `up` clones the newest existing version of that name and warns that its inputs changed;
  if none exists it builds.
- **FR-7: Retention.** After a successful build, versions of that name beyond `keep` (default 3) are deleted,
  oldest first, except any that a live env records as its base.
- **FR-8: Base record.** An env records the snapshot each entry came from as its base (registry `BaseSnapshot`).

**On-demand snapshots and reset**

- **FR-9: `spwn snapshot [name]`.** Runs `pre_snapshot` hooks, pauses the env's data-owning services together
  (the same quiesce as a fork, 005 FR-4), clones every data entry into `<data_root>/snapshots/<project>/<name>@<n>`
  where `<n>` increments per name (default name `save`), resumes, and prints the id. The env keeps running.
- **FR-10: `spwn reset [--to <id>]`.** Restores every data entry to the env's base (or to `<id>`, which must be a
  snapshot of this project), then runs `post_reset` hooks. Ports, id, slug and worktree are unchanged. An entry
  whose base is `empty` is reset to an empty directory, and its provision hashes go with it, so the next start
  re-runs migrations.
- **FR-11: Reset with a live owner.** Data cannot be swapped under a running database, and in this milestone the
  attached `spwn up` process supervises the services. So `spwn reset` takes the env over: it sends the owner
  `SIGTERM` (which stops the services and leaves the env `stopped`), restores the data, resumes the env exactly as
  `up` does (create hooks skipped by their hashes, provision hooks skipped by the restored hashes), runs
  `post_reset` hooks, and stays attached as the new owner. The previous `spwn up` exits with
  "env <slug> was taken over by reset (pid N)". When the daemon lands (milestone 3) reset happens in place.
- **FR-12: Fork children.** A forked env's base is its fork point (005 FR-8), so a child resets to the moment it
  was forked, not to the golden snapshot.
- **FR-13: `spwn snapshot --list`** lists the project's snapshots with id, kind (golden, save, fork point), size,
  created time, and which live envs use each as a base.

### Non-functional

- **NFR-1:** With a built snapshot, `up` of the spec's full example (minus containers) spends under 1 s in
  materialization on APFS. (Spec NFR: under 10 s to `ready`.)
- **NFR-2:** Snapshot builds and retention are crash-safe: a build writes to a temporary id and renames into
  place only when complete, so an interrupted build never leaves a snapshot that looks valid.
- **NFR-3:** Reset of a 2 GB entry completes in under 3 s on APFS, excluding service restart.

## Interface

```bash
spwn snapshot [name] [--json]   # save the running env's data; prints e.g. save@3
spwn snapshot --list [--json]
spwn reset [--to <id>] [--json] # restore the base (or <id>), then post_reset hooks
```

## Acceptance criteria

Verified on macOS on 2026-11-08 by the named tests (`go test -race ./...`, run repeatedly) and a manual run of the
built binary. The Postgres item needs Postgres installed and stays open, so this PRD stays In progress.

- [x] The first `up` of a fixture with `source = "snapshot:seeded"` builds `seeded@<hash>` (its `steps` run once);
      a second `up` in another worktree clones it without running `steps`.
      (`engine.TestGoldenSnapshotBuiltOnceAndCloned`; manual run: 190.7 MB built in 700 ms, cloned by the second
      worktree with no build)
- [x] Changing a file matched by `inputs`, the snapshot definition, or a provision hook's `run` produces a new id
      and a rebuild; changing an unrelated file does not. (`engine.TestGoldenHashInputs`,
      `engine.TestGoldenRebuildStaleAndRetention`)
- [x] `stale = "use"` starts from the old version with a warning. (`engine.TestGoldenRebuildStaleAndRetention`)
- [x] `from` layers build in order and the child snapshot contains the parent's data plus its own steps' changes.
      (`engine.TestGoldenLayers`)
- [x] Two concurrent `up`s needing the same missing snapshot run its `steps` exactly once.
      (`engine.TestGoldenConcurrentBuildRunsOnce`)
- [x] An interrupted build (SIGKILL mid-`steps`) leaves no usable snapshot, and the next `up` rebuilds.
      (`cmd/spwn TestKilledSnapshotBuild`, which also checks that the next `up` removes the dead build's env and
      processes; `engine.TestGoldenInterruptedBuildLeavesNothing` for a cancelled build)
- [x] Retention keeps `keep` versions and never deletes one a live env uses as its base.
      (`engine.TestGoldenRebuildStaleAndRetention`, `data.TestPrune`)
- [x] `spwn snapshot` while services run produces a snapshot whose data matches the env at that moment.
      (`engine.TestSaveWhileWriting`: a writer updates two entries every 2 ms, and each save holds a consistent cut)
- [x] `spwn reset` after writing to the data restores the base contents and runs `post_reset` hooks; ports and
      id are unchanged. (`engine.TestSaveAndReset`)
- [x] `spwn reset` while another `spwn up` owns the env takes it over: the old owner exits with the takeover
      message, and the services come back with the restored data. (`cmd/spwn TestResetTakesOverRunningUp`; manual)
- [x] `spwn reset --to save@1` restores that save point. (`engine.TestSaveAndReset`)
- [x] Reset of an entry with `source = "empty"` re-runs provision hooks on the next start.
      (`engine.TestResetEmptyEntryRerunsProvision`)
- [x] Postgres consistency (`-tags integration_pg`, needs `initdb`): a snapshot taken while a writer runs starts,
      recovers, and passes `amcheck`. (`engine.TestPostgresForkConsistency` in the test runner container, and
      `engine.TestDockerForkConsistency` against containerized Postgres on this Mac. Both take the copy through
      the capture path that `spwn snapshot` uses, and check recovery, `amcheck` and a gap-free prefix.)

Manual run on APFS: `spwn snapshot` of a 190.7 MB entry paused its owners for 66 ms.

## Out of scope

- Shared snapshot registry and pulling snapshots from a team server (R23, P2).
- `env_snapshot` and `env_reset` over MCP (milestone 5); this PRD supplies the engine verbs they call.
- Snapshots of containers' named volumes (milestone 4).

## Edge cases and failure modes

- A build step fails: the build env is torn down, no snapshot is written, `up` fails with the step's last output.
- `--to` names a snapshot of another project or one that does not exist: refused, nothing changes.
- Disk fills during a build: the temporary snapshot is removed; the error reports the space needed.
- The base snapshot an env started from was deleted by hand: `reset` fails, naming it, and suggests `--to`.
- Two resets at once: the second waits on the registry lock, then sees the first as live owner and refuses.

## Open questions / decisions

- **2026-11-12:** the schema moved to the Compose shape with [PRD 014](014-compose-shaped-schema.md): the snapshot id also
  covers the `post_start` entries of the snapshot's services and each provision hook's `depends_on` (FR-1), and the
  default services are the owners of the captured volumes and what they depend on, not "the infra services" (FR-3).

- **Decision (approved 2026-11-08):** reset takes over ownership from the attached `spwn up` (FR-11) until the daemon exists.
  The alternative, refusing `reset` while an owner is live, would make reset unusable from a second terminal or
  from an agent's shell, which is exactly where it is needed.
- **Decision (approved 2026-11-08):** golden snapshots are built with services stopped gracefully (clean shutdown), not
  paused, because the build env is spwn's own and no one is waiting on it.
- **Open:** should `spwn snapshot` without a name overwrite a single rolling save point instead of numbering
  saves? Numbering is proposed, since agents may want several.
- **Decision (2026-11-08, implementation):** `pre_snapshot` hooks run before the build's services stop, not after
  as FR-3 first said, because their typical use (`VACUUM`, truncating logs) needs the database running.
- **Decision (2026-11-08):** every data entry exists in a build env, not only the captured ones, because build
  services may reference any of them; only the captured entries are kept. A manual run found this: a service
  writing to two entries failed to start in a build that captured one.
- **Decision (2026-11-08):** a build env whose owner died (for example, `kill -9` of `spwn up`) is removed by the
  next build of the same snapshot, under that snapshot's build lock. `spwn doctor` (milestone 3) will also find it.
- **Decision (2026-11-08):** retention only considers versions older than the newest `keep`; a first
  implementation could delete the version it had just built when older ones were in use.
- **Decision (2026-11-08):** an entry with no recorded base (its env failed before the data existed) resets to its
  `source`: the golden snapshot, built if needed, or empty.
- **Fix (2026-11-11, found running the listmonk world):** a golden build with container services left its env
  network behind (`spwn doctor` reported `spwn-<slug>` as orphaned after every build): the build's stop removed the
  containers but, unlike `down`, never the network. The build now removes its containers and network the way
  `down` does, after the clean stop and on every failure path (`engine.TestGoldenBuildRemovesItsNetwork`).
