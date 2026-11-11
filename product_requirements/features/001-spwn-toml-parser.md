# 001: `spwn.toml` parser and `spwn check`

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R1
**Related:** [002](002-port-blocks-and-registry.md), [003](003-process-driver.md), [008](008-lifecycle-hooks.md)

## Summary

Parse `spwn.toml` v1 into a validated, typed configuration, and give users `spwn check`, which reports every
problem with the file name and line so a broken config never reaches `spwn up`.

## Problem / motivation

Every other feature reads the same file. If parsing is lenient or errors are vague, users debug the engine instead
of their config, and agents cannot self-correct a bad file. Workflow 1 in `overview.md` (adopt in 15 minutes)
depends on fast, precise feedback.

## User stories

- As a **tech lead**, I want to **run `spwn check` in CI** so that **a bad `spwn.toml` fails the build with a line number**.
- As an **agent**, I want **errors that name the key and line** so that **I can fix the file without guessing**.
- As a **developer**, I want **unknown keys and typos rejected** so that **a misspelled option doesn't silently do nothing**.

## Requirements

### Functional

- **FR-1:** Parse `spwn.toml` v1 (the Environment Spec v1 draft) into a typed Go config.
- **FR-2:** Validate structure (required fields, types, enums) and references (`depends_on` targets, named ports, hook `inputs` paths, data entries referenced by services).
- **FR-3:** `spwn check` prints every error found, not just the first, each with file path, line and key.
- **FR-4:** Reject unknown keys and unsupported spec versions with a clear message.
- **FR-5:** Expose the parsed config to the rest of the engine through one package (`internal/config`).

### Non-functional

- **NFR-1:** `spwn check` is pure: no network, no processes started, no files written.
- **NFR-2:** Checking a typical file completes in well under a second.

## Interface

```bash
spwn check                 # validates ./spwn.toml, exit 0 if valid
spwn check path/to/spwn.toml
# example failure output
spwn.toml:14:3: service "api": depends_on "database" is not a declared service
spwn.toml:22:1: unknown key "port" (did you mean "ports"?)
```

## Acceptance criteria

- [ ] A valid v1 `spwn.toml` fixture parses with no errors and `spwn check` exits 0.
- [ ] An invalid file makes `spwn check` exit non-zero, and every reported error includes the file path and line number.
- [ ] A file with several independent errors reports all of them in one run.
- [ ] Unknown keys are reported with their line; a close match to a known key is suggested.
- [ ] Missing required fields are reported with the enclosing table's line.
- [ ] Reference errors are reported at the referencing line: `depends_on` to an undeclared service, an undeclared named port, a hook `inputs` path outside the repo, a `depends_on` cycle.
- [ ] An unsupported spec version is rejected with a message naming the supported version.
- [ ] `spwn check` makes no network calls, starts no processes and writes no files (verified by test).
- [ ] Table-driven tests in `testdata/` cover each error class above plus the reference example repo's config.

## Out of scope

- Reading `spwn.local.toml` overrides and profiles (R22).
- Semantic checks that need a running system (port availability, image presence); those belong to `spwn up` and `spwn doctor`.

## Edge cases and failure modes

- File missing: say where it looked and point to `spwn init`.
- Non-UTF-8 or malformed TOML: report the TOML parser's position.
- Very large files or deeply nested tables: no stack overflow; bounded recursion.

## Open questions / decisions

- Which TOML library: standard-library has none; `BurntSushi/toml` or `pelletier/go-toml/v2`. Both report positions; pick on line-number fidelity.
- Is the Environment Spec v1 draft (listed under Sources in `strategy.md`) the frozen schema, or does this PRD define the schema?
