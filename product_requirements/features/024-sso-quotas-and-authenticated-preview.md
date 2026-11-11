# 024: SSO, quotas and authenticated preview URLs

**Status:** Draft
**Priority:** P2
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R24
**Related:** [014](014-minimal-preview.md), [021](021-reaper-and-limits.md), [023](023-team-server.md)

## Summary

Team-server additions built only when a pilot requires them: single sign-on for the server, per-user and per-team
quotas on envs and forks, and preview URLs that require authentication.

## Problem / motivation

Coder already gives regulated buyers SSO and quotas, so spwn adds them only when a pilot asks. Authenticated preview
URLs matter once envs live on shared machines rather than a laptop's loopback.

## User stories

- As a **security lead**, I want **server access through our IdP** so that **spwn fits our access policy**.
- As a **platform engineer**, I want **quotas per team** so that **one team's agents can't starve another's**.
- As a **developer**, I want **preview URLs that require sign-in** so that **an agent's running work isn't open to the whole network**.

## Requirements

### Functional

- **FR-1:** OIDC login for CLI and MCP against the team server; tokens stored in the OS keychain or a protected file.
- **FR-2:** Quotas: `max_envs` and `max_forks` per user and per team, enforced server-side, with the same error shape as local limits.
- **FR-3:** Preview URLs on the server require an authenticated session; unauthenticated requests redirect to login.

### Non-functional

- **NFR-1:** Works with the IdPs the pilot uses; no vendor-specific code paths beyond standard OIDC.
- **NFR-2:** Audit log (R23) records the authenticated identity.

## Interface

```bash
spwn login          # OIDC device or browser flow
```

## Acceptance criteria

- [ ] `spwn login` completes an OIDC flow against a test IdP and subsequent commands carry the identity to the server.
- [ ] A user at their `max_envs` or `max_forks` quota receives the same error shape as local limits, naming the quota and owner.
- [ ] A preview URL on the server returns a login redirect without a session and the env's page with one.
- [ ] Audit log entries show the OIDC identity for each operation.
- [ ] Tokens are never written to the worktree or `.spwn/`.

## Out of scope

- Fine-grained RBAC over envs.
- Anything here before a pilot explicitly asks for it.

## Edge cases and failure modes

- IdP down: cached token keeps working until expiry; clear error after.
- Preview URL shared with someone without access: 403 with the env owner's name hidden.

## Open questions / decisions

- Build only on pilot request; confirm Coder's SSO doesn't already cover the need.
