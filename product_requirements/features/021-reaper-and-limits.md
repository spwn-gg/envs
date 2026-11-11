# 021: `idle` and `ttl` reaper; `max_envs` and `max_forks` limits

**Status:** Draft
**Priority:** P1
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R21
**Related:** [002](002-port-blocks-and-registry.md), [006](006-atomic-world-fork.md), [014](014-minimal-preview.md)

## Summary

Clean up environments nobody is using and cap how many can exist, so a week of heavy agent use leaves no orphaned
containers, ports or data (workflow 6).

## Problem / motivation

Agents fork freely and forget. Without a reaper, forks accumulate until disk or ports run out; without limits, one
runaway agent can take the whole machine.

## User stories

- As a **developer**, I want **idle envs stopped after an hour** so that **my laptop isn't running yesterday's stacks**.
- As a **developer**, I want **a cap on forks per env** so that **a looping agent can't create fifty**.

## Requirements

### Functional

- **FR-1:** `idle = "1h"`: an env with no MCP calls, proxy requests or hook activity for that long is stopped (services down, data kept).
- **FR-2:** `ttl = "24h"`: an env older than that is torn down entirely.
- **FR-3:** `max_envs` per machine and `max_forks` per env; exceeding either fails `up` or `fork` with a message naming the limit and the live envs.
- **FR-4:** The reaper runs without a dedicated daemon: triggered from the proxy process and on every CLI invocation.
- **FR-5:** `spwn status` shows last activity and time to idle/ttl per env.

### Non-functional

- **NFR-1:** Reaping is idempotent and safe to run concurrently with `up`/`fork` (registry lock).
- **NFR-2:** A reaped env never leaves ports, processes, containers or data dirs behind.

## Interface

```toml
[limits]
idle = "1h"
ttl = "24h"
max_envs = 8
max_forks = 4
```

## Acceptance criteria

- [ ] An env with no activity for the `idle` duration has its services stopped and its data retained; `spwn up` brings it back.
- [ ] An env older than `ttl` is torn down with no registry entry, ports, processes, containers or data dirs left.
- [ ] MCP calls and proxy requests count as activity and postpone idle (fixture with a fake clock).
- [ ] With `max_envs` reached, `spwn up` for a new env fails naming the limit and listing live envs; with `max_forks` reached, `fork` and `env_fork` fail the same way.
- [ ] The reaper runs from the proxy and from CLI invocations with no additional long-lived process.
- [ ] Running the reaper concurrently with `fork` never reaps the env being forked or its new child.
- [ ] After a simulated week of creates, forks and abandons (test script), `spwn doctor` reports nothing to fix.

## Out of scope

- Per-user quotas across a team (R24).
- Reaping on remote servers (R23).

## Edge cases and failure modes

- Clock jumps (sleep, timezone): use monotonic last-activity stamps where possible; tolerate skew.
- Env being reviewed in a browser with no requests for a while: proxy requests count; document that an idle stop is reversible.

## Open questions / decisions

- Should `idle` stop or tear down? This PRD assumes stop, with `ttl` as the hard removal.
- Default values when `[limits]` is absent.
