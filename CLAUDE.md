# CLAUDE.md

Guidance for Claude Code when working in this repository.

## Project

**spwn** (repo: spwn_env) is an environment engine for coding agents. It lets an agent fork its whole running
world (services, databases, files, and the ports and URL bound to them) in seconds, mid-task, and reset it when it
breaks something. The world is defined in a committed `spwn.toml` and driven by the agent over MCP. v1 is one Go
binary with two front doors, a CLI that hosts (Claude Code, Herdr, Cursor) call and an MCP server the agent calls,
both driving the same engine.

spwn does **not** run or supervise agents, manage sessions, or host cloud sandboxes (see Non-goals in
`product_requirements/overview.md`). This repo is separate from the older spwn session-manager code, and nothing
carries over from it.

The source of truth for *what* to build is [`product_requirements/`](product_requirements/README.md).
This file covers *how* to build it.

## Spec-first workflow

Every non-trivial change traces back to a PRD in `product_requirements/`.

1. **Before coding**, read `product_requirements/overview.md`, `product_requirements/requirements.md`, and the
   feature PRD in `product_requirements/features/` you're working on. If no feature PRD covers the request, say so
   and offer to draft one from `product_requirements/features/_template.md`, pulling its R-IDs from
   `requirements.md`, before writing code. Small fixes, refactors, and tooling changes don't need a PRD.
   `strategy.md` is business context; you don't need it to implement features.
2. **Stay in scope.** Build what the PRD's requirements and acceptance criteria describe. If something is
   ambiguous, missing, or seems wrong, ask instead of guessing. Never quietly expand scope; anything under
   "Out of scope" stays out unless the user says otherwise.
3. **While building**, record decisions or deviations in the PRD's "Open questions / decisions" section.
4. **When done**, tick the acceptance-criteria checkboxes that are actually verified (by a test or a manual check
   you ran), update the PRD's `Status`, and update the feature index in `product_requirements/README.md`.
   Don't tick boxes you haven't verified.

PRD statuses: `Draft` → `Approved` → `In progress` → `Done` (or `Deferred`).
Only implement PRDs marked `Approved` or `In progress`. A `Draft` needs the user's sign-off first.

Requirement priorities: **P0** = 4-week validation release, **P1** = completes v1.0, **P2** = team server and later.
Don't build P1/P2 work while P0 is open unless asked. Items under "Open decisions" in `overview.md` are
unresolved: if work depends on one, ask instead of picking an answer.

## Tech stack

- **Language:** Go (latest stable; pin the version in `go.mod`). The PRD still lists language as an open decision
  with Go recommended; this repo assumes Go.
- **Modules:** single module at the repo root
- **Output:** one static binary for macOS (APFS) and Linux (ext4, XFS, btrfs, ZFS)
- **Dependencies:** prefer the standard library; add a third-party dependency only when it clearly earns its place,
  and mention it when you do. `compose-go` is expected (R4: read Compose files exactly as Docker does).

## Repository layout

Planned layout (create directories as they're needed, not ahead of time):

```
cmd/spwn/            # the single binary (CLI + MCP server); keep main.go thin
internal/            # application code, not importable by other modules
  config/            # spwn.toml parsing and validation (R1)
  ...                # one package per domain concept (ports, drivers, data, snapshots, mcp, ...)
pkg/                 # only for code intended for external import (avoid until needed)
testdata/            # fixtures for tests
product_requirements/  # PRDs (what to build); see its README.md
```

## Commands

> Update this section once the module is initialized.

```bash
go build ./...                 # build everything
go test ./...                  # run all tests
go test -race ./...            # run tests with the race detector
go test ./internal/foo -run TestName   # run a single test
go vet ./...                   # static checks
gofmt -l .                     # list unformatted files (should print nothing)
golangci-lint run              # lint (if installed)
```

Run `gofmt`, `go vet`, and `go test ./...` before calling a change done.

## Go conventions

- Format with `gofmt`; no unformatted code.
- Return errors; don't panic outside `main` or truly unrecoverable init. Wrap with context:
  `fmt.Errorf("creating env %q: %w", name, err)`.
- Pass `context.Context` as the first argument to anything that does I/O, shells out, or can block,
  and respect cancellation.
- Accept interfaces, return concrete types. Define interfaces where they're consumed, keep them small.
- No package-level mutable state; inject dependencies through constructors.
- Use `log/slog` for structured logging.
- Table-driven tests with `t.Run` subtests. Use `t.TempDir()` for filesystem tests.
- Keep exported identifiers documented with doc comments.

## Infra-specific rules

This project creates and tears down environments, so mistakes can be costly.

- **Never run commands that create, modify, or destroy real infrastructure** (cloud resources, containers,
  VMs, DNS, credentials) without asking first. Prefer dry-run modes and fakes.
- Every operation that mutates external state should be **idempotent** and support a **dry-run** path.
- Tests must not touch real infrastructure. Put external systems behind interfaces and use fakes in unit tests;
  gate any integration tests behind a build tag (`//go:build integration`) or env var.
- Never hard-code or log secrets. Read them from the environment or a secrets manager, and redact them in output.
- Teardown and cleanup paths deserve the same test coverage as creation paths.

Hard constraints from the non-functional requirements (full list in `product_requirements/requirements.md`):

- `spwn up` is idempotent. After a crash or `kill -9`, `spwn doctor` must be able to reconcile the registry
  with no leaked ports, containers, or data dirs.
- No VM or Docker-in-Docker, and no per-env processes beyond the declared services.
- Never edit a user's Compose files; read them exactly as `docker compose` does.
- The MCP server acts only on its own env and that env's children. The proxy binds 127.0.0.1 only.
- App runtime secrets are never written to disk or returned over MCP.
- No network calls the user didn't configure (must work air-gapped). Telemetry is opt-in only.

## Git

- Small, focused commits. Reference the PRD number in the message when relevant, e.g. `feat(001): ...`.
- Don't commit generated binaries, `.env` files, or credentials.
