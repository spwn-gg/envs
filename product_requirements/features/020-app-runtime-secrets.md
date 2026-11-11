# 020: App runtime secrets

**Status:** Draft
**Priority:** P1
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R20
**Related:** [009](009-env-scoped-mcp-server.md), [010](010-agent-context-files.md), [025](025-more-secrets-providers.md)

## Summary

Let services receive secrets at runtime from one provider plus environment variables, referenced by name in
`spwn.toml`, without the values ever being written to disk or returned over MCP.

## Problem / motivation

Apps need API keys and passwords to run. Secrets masking is table stakes rather than a headline, but a compliance
item for regulated buyers: values must not land in snapshots, logs, context files or agent tool results.

## User stories

- As a **developer**, I want **`secret = "STRIPE_KEY"` in `spwn.toml`** so that **the API gets its key without a `.env` file in the worktree**.
- As a **security lead**, I want **proof the value never hits disk** so that **a forked snapshot can be shared without leaking credentials**.

## Requirements

### Functional

- **FR-1:** `[secrets]` section declaring names and their source: `env` (host environment variable) or the one supported provider.
- **FR-2:** Values are resolved at service start and injected into the service process or container environment only.
- **FR-3:** `env_status`, `env_logs`, `.spwn/env`, AGENT.md and spwn's own logs redact secret values.
- **FR-4:** A missing secret fails `up` naming the secret, never its value.

### Non-functional

- **NFR-1:** No secret value is written under the data root, snapshots, registry or `.spwn/`.
- **NFR-2:** The provider interface allows more providers later (R25) without changing `spwn.toml` semantics.

## Interface

```toml
[secrets]
provider = "1password"      # or omitted to use env only
STRIPE_KEY = { from = "op://dev/stripe/key" }
DB_PASSWORD = { from = "env:LOCAL_DB_PASSWORD" }

[services.api]
secrets = ["STRIPE_KEY", "DB_PASSWORD"]
```

## Acceptance criteria

- [ ] A service declaring a secret receives its value in its environment at start, from the host env or the provider.
- [ ] After `up`, `fork`, `reset` and `down`, a search of the data root, snapshot store, registry, `.spwn/` and spwn log files finds no occurrence of a test secret value.
- [ ] `env_status` and `env_logs` responses redact the test value even when the service prints it to its logs.
- [ ] A missing secret fails `up` with the secret name and source, and the message contains no value.
- [ ] The provider is invoked only at service start, never by `spwn check`.
- [ ] A secret is never passed on a command line (verified via process listing during start).

## Out of scope

- Doppler, Infisical, Vault (R25).
- Brokering secrets to the agent itself; spwn never launches agents.

## Edge cases and failure modes

- Service logs the secret: redaction covers known values; document that it is best-effort.
- Provider CLI missing: error names the provider and how to install it.
- Secret rotated while env runs: takes effect on next service restart; document.

## Open questions / decisions

- Which single provider ships first (1Password CLI, a file-based provider, or the host's keychain)?
- Open decision in `overview.md`: is "values never reach the agent" right when end-to-end tests need sandbox keys? This PRD keeps values out of MCP and context files; the agent's own process is the host's concern.
