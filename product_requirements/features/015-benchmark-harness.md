# 015: Public benchmark harness

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R15
**Related:** [005](005-data-entries-directories-and-postgres.md), [006](006-atomic-world-fork.md), [007](007-golden-snapshots-and-reset.md)

## Summary

A public repo that measures whole-world fork time and step count for spwn against Layerbase, PGX/PG18, workz and
Coasts on the reference world, at 1, 4 and 8 forks, mid-run, on a Mac and a Linux box. Raw numbers are published
whatever they show.

## Problem / motivation

The success metric says the world-fork benchmark must beat DB-only tools, published. The competitive bar in
`requirements.md`: a world fork beats stitching together a DB fork plus manual copies, on both time and steps.

## User stories

- As a **prospective user**, I want **reproducible numbers** so that **I trust the claim before adopting**.
- As the **team**, I want **the harness in CI** so that **a regression in fork time is caught before release**.

## Requirements

### Functional

- **FR-1:** Reference world: Go API, worker, 2 GB Postgres, Redis and an uploads directory, with a write-load generator.
- **FR-2:** Scenarios: 1, 4 and 8 forks taken while the load generator runs; for each tool, record wall time and number of manual steps.
- **FR-3:** Competitors: Layerbase, PGX/PG18 (DB fork plus scripted copy of the rest), workz, Coasts; each with the honest best-effort script to achieve the same end state.
- **FR-4:** Consistency check: each forked world starts and passes an integrity check (row counts, file checksums).
- **FR-5:** Output raw CSV per run plus a generated results table; a results page in the README.
- **FR-6:** Matrix: macOS APFS; Linux ext4, btrfs, ZFS.

### Non-functional

- **NFR-1:** Anyone can run it with the repo, a container runtime and spwn.
- **NFR-2:** The spwn-only part runs in this repo's CI on Linux and fails on a regression beyond a threshold.

## Interface

```bash
./bench run --tool spwn --forks 4 --fs zfs
./bench report results/*.csv
```

## Acceptance criteria

- [ ] The harness repo is public and its README states the reference world, scenarios, competitors, hardware and how to reproduce.
- [ ] Running the spwn scenario records wall time and step count for 1, 4 and 8 mid-run forks and writes CSV.
- [ ] Each competitor scenario produces the same end state (N forked worlds) or documents what it cannot do.
- [ ] Every forked world passes the integrity check after a fork taken under write load.
- [ ] Results exist for macOS APFS and for Linux on ext4, btrfs and ZFS, including the APFS pause duration.
- [ ] The results table is generated from the CSVs, not typed by hand, and is published in the README regardless of outcome.
- [ ] CI in the spwn repo runs the spwn 4-fork scenario on Linux and fails if the time exceeds the configured threshold.
- [ ] The headline target is checked: 4 forks of the world mid-run under 2 s total on ZFS or btrfs.

## Out of scope

- Benchmarking `spwn up` from cold (tracked as an NFR, not here).
- Cloud-only tools (Neon, Docker Cloud Sandboxes) in the fork matrix; note them in the README.

## Edge cases and failure modes

- A competitor changes its CLI: pin versions in the harness and record them in the CSV.
- Hardware variance: report machine specs and repeat runs; publish medians with min/max.

## Open questions / decisions

- Coasts has been quiet since April 2026; keep in the matrix as decided in `overview.md`, but don't block publication on it.
- Repo name and whether it lives under the same org as spwn.
