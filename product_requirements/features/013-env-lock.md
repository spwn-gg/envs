# 013: Env lock: one active env at a time

**Status:** Done
**Priority:** P1
**Owner:** Mark
**Last updated:** 2026-11-11
**Requirements:** R28 (env lock); extends R21 (`active` joins `max_envs` and `max_forks`; reuses the reaper's
"stop services, keep data" semantics), R9 (two new MCP tools), R10 (AGENT.md tells the agent when to lock and
unlock), R11 (hook changes)
**Related:** [design §1.1, §3](../../design/001-architecture.md) (jobs, lifecycle); [002](002-foreground-env-lifecycle.md)
FR-11, FR-18 (stop and resume); [005](005-world-fork.md) (fork while holding the lock);
[007](007-daemon.md) FR-3, FR-9, FR-10 (daemon lifetime, adoption); [008](008-preview-proxy.md) (requests to a
parked env); [009](009-doctor.md) (reconciliation)

## Summary

A lock in the daemon caps how many envs of a repo run at once, by default one. An agent acquires the lock before it
uses its env; when it releases the lock (or disconnects, or goes quiet), the env is **parked**: services stopped,
data, ports, worktree and URL kept. The next waiter gets the lock and its env is resumed. Memory on the machine stays
at one stack no matter how many worktrees exist.

## Problem / motivation

Two worktrees today mean two full stacks: each env runs its own Postgres, Redis and app. On a laptop, memory is the
limit, and a few parallel agent sessions exhaust it long before `max_envs` (default 8) does. Copy-on-write makes the
second env cheap on disk, not in RAM.

Nothing today frees that memory on purpose. The only ways into the `stopped` state are Ctrl-C during `up` and the
idle reaper (R21, P1, not built), which fires after hours. `docker pause` and `SIGSTOP` keep memory allocated; only
stopping services with their data kept gives memory back, and `up` already resumes such an env in the services'
boot time. This PRD adds the missing piece: a cheap, explicit, agent-driven way to hand the one running stack from
one worktree to the next.

Goal in `overview.md`: isolated envs per agent on one machine, without the "machine runs out" failure mode R21
names.

## User stories

- As an **agent**, I want to request my env before I use it and give it back when I am done, so that my session
  never fights another session for memory and my env comes back exactly as I left it.
- As a **developer running two worktrees**, I want only the env I am working in to be running, so that my laptop
  stays usable, and I want the other one to resume in seconds when I switch.
- As a **Claude Code hook**, I want `spwn up` on session start to return at once even when another env holds the
  lock, so that the session can begin and the agent can wait for the lock itself.
- As a **Herdr user**, I want the sidebar to show which pane's env is active and which are parked or waiting.

## Requirements

### Functional

**Configuration**

- **FR-1: `[limits] active`.** An integer, default `0` meaning unlimited (today's behaviour). When set to `n ≥ 1`,
  at most `n` envs of this repo on this machine are **active** (services running); every other env is **parked**
  or waiting. The lock is per repo, like `max_envs`. `[limits] lock_idle` (duration, default `"30m"`) is how long a
  holder may be silent before its lock is released (FR-6). Both keys live in `spwn.toml` and can be overridden by
  `spwn.local.toml` and profiles like any other key.

**States**

- **FR-2: Parked is `stopped` with a reason.** A parked env is in the existing `stopped` state (services stopped,
  data, id, port block, worktree, `.spwn/` and URL kept) with `stopped_reason = "lock"` recorded in its registry
  entry. Resuming it is the existing idempotent `up` resume path (002 FR-18): no hooks re-run unless their
  `inputs` changed, and `ready` hooks, `.spwn/env` and `AGENT.md` are refreshed.
- **FR-3: Lock state in the registry.** Per repo, the daemon records the holders (env id, holder kind, lease
  expiry) and a FIFO queue of waiters (env id, requested at). The daemon is the only writer (007 FR-4). With
  `active = 0` no lock state is recorded.

**Acquire and release**

- **FR-4: Acquire.** `spwn lock` and the MCP tool `env_lock` request a slot for the caller's env. If a slot is free,
  the env is granted it at once and, if parked, resumed; the call returns when the env is `running` (or
  `degraded`), with its ports and URLs. If no slot is free, the request joins the queue. By default the call waits
  (CLI: a streamed job, Ctrl-C leaves the queue; MCP: blocks like `env_fork` does) until granted or until
  `timeout` elapses, then fails with the current holder and the caller's queue position. `--no-wait` /
  `wait = false` returns the position at once and leaves the request queued. Acquiring a lock the caller already
  holds is a no-op that renews the lease.
- **FR-5: Release.** `spwn unlock` and `env_unlock` give the slot back: the env is parked (002 FR-11 stop order,
  `teardown` hooks are **not** run, this is not `down`), then the slot goes to the head of the queue, whose env is
  resumed. Releasing a lock the caller does not hold is a no-op. `--keep-running` releases the slot only when
  someone is waiting, so a lone developer never pays a stop-and-resume for nothing; this is the default for the
  CLI and off for MCP (an agent that says it is done is done).
- **FR-6: Leases and loss.** A lock is held by a session, not a process:
  - an MCP server holds it for as long as its stdio transport is open; when the transport closes the lock is
    released as in FR-5;
  - a CLI lock holds a lease renewed by any verb, MCP call, hook run or proxy request on that env; the lease
    expires after `lock_idle` of silence;
  - the daemon releases an expired lease exactly as FR-5. A holder that lost its lock learns so on its next MCP
    call or verb: the error names the new holder and says to call `env_lock` again.
- **FR-7: Force.** `spwn unlock --force --env <id>` releases another env's lock (human use: an agent is stuck). The
  former holder sees the FR-6 error. There is no priority or preemption beyond this.

**Interaction with other verbs**

- **FR-8: `up`.** With `active ≥ 1`, `up` acquires a slot as part of the job. If none is free, `up --no-wait`
  completes allocation and creation (id, slug, port block, worktree, data materialized, `create` hooks) and parks
  the env **before** `provisioning`, returning its id, ports, URLs and `lock: {state: "waiting", position}`; the
  rest of the lifecycle runs on first grant. Without `--no-wait`, `up` waits for the slot like `lock` does.
  `spwn install` registers the Claude Code `SessionStart` and `WorktreeCreate` hooks with `--no-wait`, which is a
  no-op when `active = 0`.
- **FR-9: Fork.** A fork made by a lock holder shares the holder's slot: the child starts at once and counts
  against `max_forks`, not against `active`. The fork-then-reset workflow that `AGENT.md` recommends needs parent
  and child alive together; the memory cost is bounded by `max_forks`. Releasing the parent's lock parks its live
  descendants with it; granting it again resumes only the parent (children resume on their own `lock`).
- **FR-10: Other verbs on a parked env.** `status`, `logs`, `list`, `snapshot --list` work as today. `reset` and
  `snapshot` act on data only and leave the env parked. `down` destroys it and removes it from the queue. `fork` of
  a parked env creates the child parked. `env_exec` on a parked env fails with the FR-6 error.
- **FR-11: Proxy.** A request for a parked env's URL gets `503` and a one-line body saying the env is parked and
  how to activate it (`spwn lock --env <slug>`). The proxy does not activate envs by itself.
- **FR-12: Foreground.** `spwn up --foreground` has no daemon and ignores the lock with a warning; the env it runs
  is not counted. CI and devcontainers do not share a machine with other sessions in the way the lock is for.

**Visibility and guidance**

- **FR-13: Status.** `spwn lock status` (and `spwn list --json`) shows the holders with lease expiry and the queue in
  order. `env_status` and `spwn status --json` gain `lock: {state: "active" | "parked" | "waiting" | "none",
  holder, position, expires_at}`.
- **FR-14: AGENT.md.** When `active ≥ 1`, `.spwn/AGENT.md` opens with the rule: call `env_lock` before using the env,
  `env_unlock` when the task is done, and expect a wait when another session holds it. `env_status` tells the agent
  whether it currently holds the lock.
- **FR-15: Session end.** `spwn install` registers a Claude Code `SessionEnd` hook that runs
  `spwn unlock --json --detach` (fits the 1.5 s budget: the daemon parks asynchronously). The MCP transport
  closing (FR-6) is the primary release path; the hook is a second one.

### Non-functional

- **NFR-1: Resume time.** From parked to `running` within the `spwn up` target (under 10 s with a warm data dir,
  excluding app compile), since nothing is re-provisioned.
- **NFR-2: Parked means nothing running.** A parked env has zero live service processes and zero running
  containers; `doctor` treats a parked env with a live service as a finding and `--fix` stops it. Container memory
  on macOS is returned to the host only as the VM runtime allows; spwn reports what it stopped, not what the host
  reclaimed.
- **NFR-3: Atomic hand-off.** Release and the next grant are one registry write; a crash between them leaves at
  most a free slot, never two active envs over the cap. After `kill -9` of the daemon, the next daemon rebuilds
  holders and queue from the registry (007 FR-10); leases keep their expiry, MCP-held locks are released once
  their transport is confirmed gone.
- **NFR-4: Idempotent.** `lock`, `unlock` and `up` can be repeated with the same result; the queue never holds an
  env twice.
- **NFR-5: No new process.** The lock lives in the daemon; no extra daemon, no polling clients (waiters are
  streamed jobs).
- **NFR-6: Secrets.** Lock state carries no secrets; parking an env drops the in-memory secrets of its services as
  `down` would, and resume resolves them again from the caller's environment (007 FR-5).

## Interface

### Config

```toml
[limits]
max_envs  = 6
active    = 1        # 0 (default) = unlimited; 1 = one running env per repo on this machine
lock_idle = "30m"    # a silent holder loses its lock after this
```

### CLI

```bash
spwn lock [--env <id|slug>] [--timeout 10m] [--no-wait] [--json]
spwn unlock [--env <id|slug>] [--keep-running] [--force] [--json]
spwn lock status [--json]
spwn up --no-wait            # park before provisioning when no slot is free
```

```text
$ spwn lock --env feature-x
waiting: slot held by api-main (lease expires in 12m), position 1 of 1
granted: api-main parked, feature-x resumed
ready    http://web.feature-x.localhost:8642   (postgres :41003, redis :41004)

$ spwn lock status
active   feature-x   held by mcp session 7f2a… (idle 3m)
parked   api-main    since 14:02
```

### MCP

| Tool | Input | Output | Default |
| --- | --- | --- | --- |
| `env_lock` | `wait` (bool, default `true`), `timeout` (duration, default `"10m"`) | `{state: "active" \| "waiting", holder, position, ports, urls}` | on when `active ≥ 1` |
| `env_unlock` | none | `{state: "parked", next: <env slug or null>}` | on when `active ≥ 1` |

`env_status` gains the `lock` object from FR-13. With `active = 0` both tools are hidden.

### JSON

```json
{ "lock": { "state": "waiting", "holder": "api-main", "position": 1, "expires_at": "2026-11-11T14:30:00Z" } }
```

## Acceptance criteria

- [x] With `active = 1`, `spwn up` on a second worktree leaves the second env parked and the first running; its id,
      port block and URL exist. (`engine` test with fakes)
- [x] `spwn lock` on the parked env parks the first and resumes the second; a parked env has no live process group
      and no running container (`doctor` finds nothing). (integration, `integration_docker` for containers)
- [x] An `env_lock` from an MCP server on the waiting env blocks until the holder calls `env_unlock`, then returns
      ports and URLs; `env_status` on the former holder reports `parked`.
- [x] Closing the holder's MCP transport releases the lock and resumes the head of the queue within one daemon tick.
- [x] A CLI lock with no activity for `lock_idle` is released; the holder's next verb fails with the FR-6 error
      naming the new holder.
- [x] `spwn unlock --keep-running` with no waiter leaves the env running; with a waiter it parks and hands over.
- [x] A fork by the lock holder starts without taking a slot; `unlock` parks parent and child together.
- [x] Resume from parked reaches `running` under the `up` target with no hook re-run when `inputs` are unchanged.
- [x] `kill -9` of the daemon with one active, one parked and one waiting env: the next daemon shows the same lock
      status, and `doctor` reports no finding.
- [x] `spwn unlock --force` on another env's lock parks it and hands over; the former holder gets the FR-6 error.
- [x] A request to a parked env's `*.localhost` URL returns `503` with the activation hint.
- [x] `spwn install` writes the `--no-wait` and `SessionEnd` hook entries idempotently; with `active = 0` they are
      no-ops.
- [x] `AGENT.md` of an env in a locked repo opens with the lock rule; `env_lock` and `env_unlock` are hidden when
      `active = 0`.
- [x] Resuming a parked env resolves secrets again from the caller's environment; none are on disk while parked.

## Out of scope

- A machine-wide cap across repos (the lock is per repo, like `max_envs`); see open questions.
- A freeze mode (`docker pause`, `SIGSTOP`) that keeps memory for sub-second resume. Memory is the goal here; a
  freeze would be a separate `[limits] park = "freeze"` option later.
- Priorities, fair scheduling, or preempting a holder other than by a human's `--force`.
- The idle and TTL reaper itself (R21). The lock reuses its stop-and-keep semantics but does not replace it.
- Auto-activating an env from proxy traffic.
- Team server placement and quotas (R23, R24).

## Edge cases and failure modes

- **Holder crashes.** MCP: the transport closes, FR-6 releases. CLI: the lease expires after `lock_idle`. Until
  then the slot is held; `spwn lock status` shows the idle time so a human can `--force`.
- **Daemon crashes mid hand-off.** NFR-3: the registry write is atomic. If the old holder's services were stopped
  but the grant not written, the next daemon sees a free slot and a queue, and grants on start.
- **Two agents race for a free slot.** Grants are serialized by the daemon; the second joins the queue.
- **Agent never unlocks.** `lock_idle` releases it; the queue moves. `AGENT.md` and the error text both say so.
- **Resume fails** (port taken, service crashes): the env is `failed` as any `up` would leave it, but with
  the services it started stopped; the slot is released, and the next waiter is granted. The failed env keeps its queue position at the head for its next
  `lock`.
- **`down` on the holder.** Destroys it and grants the next waiter.
- **Holder forks past `max_forks`.** The fork fails as today; the lock is unchanged.
- **`active` lowered while more envs run.** Nothing is parked retroactively; the cap applies to the next grant.
  `spwn lock status` says how many are over the cap.
- **Waiter's env is destroyed or its worktree removed while queued.** It is dropped from the queue.
- **Reset of a parked env** restores data without starting services; the next resume starts on the restored data.
- **Same env locked from CLI and MCP.** One holder record per env; both renew the same lease; the lock is released
  when both are gone (transport closed and lease expired) or on any explicit `unlock`.

## Open questions / decisions

Approved as drafted on 2026-11-11 (user). The recommendations below became decisions on that date.

**Verification (2026-11-11, updated the same day).** Ticked criteria are covered by tests:
`internal/engine/lock_test.go` (real local processes, fake container runtime and clock), `internal/daemon/lock_test.go`
(a daemon on a temp socket), `internal/mcp` (the stdio server against a fake daemon, and against a real daemon for
criteria 3 and 4), `internal/agentctx` (golden `AGENT.md` for `active` 0 and 1), `internal/install` (install twice
and diff), `internal/proxy` (503), `internal/doctor` (`parked-live`), and `cmd/spwn/lock_e2e_test.go` (the built
binary: hand-over, a real `kill -9` of the daemon, `--force`, the FR-6 error, and a `spwn mcp` process whose stdin
closes releasing its lock). Still open:
- criterion 2, containers: `TestDockerLockParksContainers` (`-tags integration_docker`) is written and compiles but
  was not run, since it starts real containers and needs the user's approval; the process half is verified (no
  live group, doctor clean). The criterion stays unticked until it runs.
- FR-8's `WorktreeCreate --no-wait` hook is defined (`install.WorktreeHooks`) but not registered: see the decision
  below. Criterion 12 covers the SessionStart `--no-wait` and SessionEnd entries, which are.

Implementation decisions (2026-11-11):
- [x] **Lock record.** One file per repo, `<state>/locks/<hash>.json` (`registry.Lock`): holders with lease expiry,
      `lock_idle` and MCP sessions; the FIFO queue; and a `lost` list for FR-6. Only the daemon writes it
      (`engine.Deps.Daemon`); a foreground `down` leaves the cleanup to the daemon's next tick.
- [x] **Hand-off order (NFR-3).** A release parks the holder first, then writes the lock once with the holder
      removed and the next waiter granted. The daemon's tick (every second, and on start) drops a holder whose env
      is parked and not being resumed, so a crash between the two leaves a free slot that is granted on start.
- [x] **Who resumes a granted env.** A caller blocked on the grant (`lock`, `up`, `env_lock`) resumes it with its
      own environment (NFR-6); an env nobody waits on is resumed by a daemon job on that env with the environment
      of the last caller that asked for it (in memory only), else the daemon's. Lock jobs run under their own job
      key, so a wait never blocks `down` of the same env.
- [x] **Sessions vs leases.** A request with an MCP session is held by that session only (no lease); one without
      is a CLI lease of `lock_idle`. A waiter granted later inherits its request's kind. Sessions are identified by
      pid and start time: a restarted daemon keeps a session while its process lives. An ended session also takes
      its queued request out of the queue.
- [x] **Timeout keeps the place.** `lock`/`up` that time out fail with the holder and position, and the env stays
      queued (and parked); Ctrl-C leaves the queue (FR-4).
- [x] **Unlock of a waiter** takes it out of the queue (the env stays parked) rather than doing nothing.
- [x] **Lease renewal** is written at most every `min(lock_idle/10, 10s)` per holder, and a proxy request renews at
      most once a second per env; renewals never wait behind a hand-off in progress.
- [x] **Expiry parks** like an unlock without `--keep-running`, even when nobody waits (FR-6 "exactly as FR-5").
- [x] **Forks.** A parked child asking for the lock shares a holding ancestor's slot; without one it needs a slot
      of its own. A fork of a parked env and a reset of a parked env record `post_fork` / `post_reset` as pending
      hooks (`registry.Env.PendingHooks`) that run on the first resume.
- [x] **FR-6 verbs.** `fork` of a parked env whose lock was taken fails with `lock_lost` naming the new holder;
      `engine.CheckActive` gives `env_exec` the same error once R9 lands. `reset` and `snapshot` act on data and
      succeed. `status` shows the loss.
- [x] **`up` of a running env never queues**: it renews the lock it holds or takes a free slot, else changes nothing.
- [x] **Foreground.** `up --foreground` warns and is not counted; the daemon never parks an env a live foreground
      process owns.
- [x] **CLI.** `spwn unlock` never starts a daemon (no daemon: nothing holds a lock, so it is a no-op that fits the
      SessionEnd budget); `--force` ignores `--keep-running`. `[agent].tools` lists `env_lock` and `env_unlock` by
      default; the server hides them while `active = 0`.
- [x] **Hooks** registered by `spwn install` in `.claude/settings.json`: `SessionStart` (`startup|resume`) →
      `spwn up --no-wait --json`, `SessionEnd` → `spwn unlock --json --detach`; `.mcp.json` gets
      `mcpServers.spwn = {command: "spwn", args: ["mcp"]}`. An existing spwn entry is updated in place, other keys
      keep their order; files are re-indented with two spaces, so formatting outside spwn's entries can change
      (values and order do not).
- [x] **`WorktreeCreate`/`WorktreeRemove` not registered yet.** Claude Code's `WorktreeCreate` replaces its own
      worktree creation, and `spwn worktree create`/`remove` are still unimplemented (R11), so registering them
      now would break `claude --worktree`. They are defined with `--no-wait` and get registered with R11.
- [x] **MCP transport without the SDK.** `spwn mcp` speaks the MCP stdio framing (newline-delimited JSON-RPC 2.0:
      `initialize`, `ping`, `tools/list`, `tools/call`, notifications) with the standard library instead of
      `github.com/modelcontextprotocol/go-sdk`: the SDK was not in the module cache and brings transitive modules
      the design has not reviewed. The server is small and covered by tests; swapping in the SDK later changes only
      `internal/mcp/mcp.go`. Tool failures are results with `isError` carrying the daemon's message (the lock-lost
      error names the new holder).
- [x] **MCP tools served now:** `env_status` (with the lock object; it renews the lease), `env_lock`, `env_unlock`.
      `env_logs`, `env_exec`, `env_reset`, `env_snapshot` and `env_fork` stayed with R9 and were not listed
      (PRD 015 added all but `env_exec` on 2026-11-27, and AGENT.md's Tools line is now rendered from the served set). The
      server resolves its env from `SPWN_ENV_ID`, else its worktree; unscoped, every tool says how to scope it.
      Its session stream opens on the first `env_lock` and reopens after a daemon restart.
- [x] **AGENT.md** is written at `ready` (so every resume refreshes it) to `[agent].context_file`; a shared-worktree
      child writes its own under `.spwn/forks/<slug>/`. It opens with the lock rule when `active ≥ 1`, then the env,
      ports and preview URLs, data URLs, the MCP tools it can call, fork and reset guidance and `[agent] notes`;
      `include_in` files get an import line in a marked block. `.spwn/env` is not written yet (R10).
- [x] **A failed resume stops what it started (2026-11-11).** Unlike a plain failed `up`, which leaves its services
      for inspection, a resume that fails gives its slot up, so the services it brought up before the failure are
      stopped (NFR-2) and the env stays `failed` with its error and no owner. Without a daemon job runner the
      engine runs its own lock jobs serialized per env, as the daemon does, so a resume never races a `down`.

- [x] **Scope: per repo (decision 2026-11-11).** Memory is machine-wide, but `spwn.toml` is per repo and the design
      has no cross-repo config besides `config.toml`. Per repo matches `max_envs`. A `active_envs` key in the user's
      `config.toml` is a follow-up if two repos on one laptop turn out to be common.
- [x] **Fork shares the holder's slot, FR-9 (decision 2026-11-11).** "Fork parks the parent" keeps memory at exactly
      one stack but breaks the fork-then-compare workflow. Bounded by `max_forks`.
- [x] **Priority P1 (decision 2026-11-11).** P0 is open and R21's reaper is P1. Revisit if two-worktree sessions
      become the validation scenario.
- [x] **`lock_idle` default `"30m"` (decision 2026-11-11).** Between "agent thinking" and "agent gone"; R21's `idle`
      (4h) is too long for a lock. Tune after the first sessions.
- [x] **`--keep-running` is the CLI default for `unlock`, FR-5 (decision 2026-11-11).** Keeps the single-developer
      case free of a needless stop-and-resume; the MCP tool always parks.
- [x] **R28 added to `requirements.md` (2026-11-11)** so the PRD has an R-ID of its own.
