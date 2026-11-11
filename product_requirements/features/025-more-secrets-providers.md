# 025: More secrets providers (Doppler, Infisical, Vault)

**Status:** Draft
**Priority:** P2
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R25
**Related:** [020](020-app-runtime-secrets.md)

## Summary

Add Doppler, Infisical and HashiCorp Vault as providers behind the secrets interface from R20, with the same
guarantees: values resolved at service start, never on disk, never over MCP.

## Problem / motivation

Teams keep secrets in a manager already; spwn should read from it rather than ask for a second copy. Moved down to
P2 because one provider plus env vars covers the validation release.

## User stories

- As a **platform engineer**, I want **Vault as the provider** so that **spwn fits our existing secrets policy**.

## Requirements

### Functional

- **FR-1:** `provider = "doppler" | "infisical" | "vault"` with provider-specific `from` references.
- **FR-2:** Each provider implements the R20 interface; no changes to how services declare secrets.
- **FR-3:** Provider auth comes from the provider's own CLI or environment, never from `spwn.toml`.

### Non-functional

- **NFR-1:** Each provider is tested against its official local/dev mode or a fake under an integration tag.

## Interface

```toml
[secrets]
provider = "vault"
STRIPE_KEY = { from = "secret/data/dev/stripe#key" }
```

## Acceptance criteria

- [ ] Each of Doppler, Infisical and Vault resolves a declared secret into a service's environment at start.
- [ ] The R20 acceptance criteria (no value on disk, redaction in MCP and logs, missing secret named not valued) pass with each provider.
- [ ] Provider credentials are read from the provider's standard locations and never appear in `spwn.toml` or spwn output.
- [ ] An unreachable provider fails `up` with the provider name and the secret names it could not resolve.

## Out of scope

- Writing secrets back to providers.
- Secrets for the agent process itself.

## Edge cases and failure modes

- Provider rate limits: resolve all secrets in one batch call where the API allows.

## Open questions / decisions

- Order of implementation; pick the one the first paying pilot uses.
