# 013: `spwn init` from an existing Compose file

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R13
**Related:** [001](001-spwn-toml-parser.md), [004](004-compose-override-driver.md), [027](027-devcontainer-import-and-tilt-recipe.md)

## Summary

`spwn init` reads the repo's Compose file and drafts a `spwn.toml`: services, ports and data entries guessed from
images and volumes. The draft passes `spwn check` and is meant to be edited.

## Problem / motivation

Workflow 1: a repo that already runs locally supports parallel environments within 15 minutes with its existing files
unchanged. Writing `spwn.toml` from scratch is the main cost; `init` removes most of it.

## User stories

- As a **tech lead**, I want **`spwn init` to produce a working draft from our Compose file** so that **adoption takes minutes**.
- As a **developer**, I want **the draft to mark what it guessed** so that **I know what to review**.

## Requirements

### Functional

- **FR-1:** Detect Compose files using the same lookup as `docker compose`.
- **FR-2:** Emit a `[compose]` section pointing at them, named ports for every published port, and data entries: a `postgres` entry for services using a Postgres image, a `directory` entry for other named volumes.
- **FR-3:** Add `TODO` comments where a guess was made (readiness checks, hook commands, inputs).
- **FR-4:** Refuse to overwrite an existing `spwn.toml` without `--force`.
- **FR-5:** Without a Compose file, write a minimal commented skeleton.

### Non-functional

- **NFR-1:** Never modifies the Compose file or any other existing file.
- **NFR-2:** The output always passes `spwn check`.

## Interface

```bash
spwn init                 # writes ./spwn.toml
spwn init --force
spwn init --compose compose.dev.yaml
```

## Acceptance criteria

- [ ] In a repo with a Compose file, `spwn init` writes a `spwn.toml` that passes `spwn check`.
- [ ] Every published host port in the Compose file appears as a named port in the draft.
- [ ] A service with a `postgres` image yields a `postgres` data entry; other named volumes yield `directory` entries.
- [ ] Guessed values are marked with `TODO` comments.
- [ ] An existing `spwn.toml` is left untouched without `--force`, and `init` exits non-zero saying so.
- [ ] The Compose file is byte-identical before and after `init`.
- [ ] Without a Compose file, a commented skeleton is written that passes `spwn check`.
- [ ] On the reference repo, `spwn init` followed by `spwn up` reaches ready with at most the edits documented in the quickstart (manual check for the 15-minute target).

## Out of scope

- Importing `devcontainer.json` and the Tilt recipe (R27).
- Interactive prompts; v1 is non-interactive.

## Edge cases and failure modes

- Multiple Compose files or profiles: include all detected files and note profiles in a TODO.
- Service images spwn can't classify (MySQL, Mongo): emit a `directory` entry for the volume and a TODO noting the engine.

## Open questions / decisions

- Should `init` also add `.spwn/` to `.gitignore`? It would be the one file edit spwn makes; see [010](010-agent-context-files.md).
