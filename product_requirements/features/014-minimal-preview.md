# 014: Minimal preview: port map and `*.localhost` URL

**Status:** Draft
**Priority:** P0
**Owner:**
**Last updated:** 2026-11-10
**Requirements:** R14
**Related:** [002](002-port-blocks-and-registry.md), [009](009-env-scoped-mcp-server.md), [024](024-sso-quotas-and-authenticated-preview.md)

## Summary

Every env gets a printed port map and one URL of the form `http://<env>.localhost` served by a shared proxy bound to
127.0.0.1, so a developer can open an agent's running work in a browser with no DNS, hosts-file or port lookup.

## Problem / motivation

Workflow 4: review what the agent built, with the agent's data, before merging. Browsers resolve `*.localhost` to
loopback by spec, which makes this possible with zero host configuration.

## User stories

- As a **developer**, I want **a stable URL per env** so that **I click through the agent's work without hunting for a port**.
- As an **agent**, I want **the URL in `env_fork`'s result** so that **I can report it in my summary**.

## Requirements

### Functional

- **FR-1:** `spwn status` prints the port map (name to host port) and the env URL.
- **FR-2:** A single shared proxy on 127.0.0.1 routes `<env>.localhost` to the env's primary port, as declared in `spwn.toml`.
- **FR-3:** The proxy reads routes from the registry; envs appearing and disappearing need no proxy restart.
- **FR-4:** The proxy starts on demand from `spwn up` and is reconciled by `spwn doctor`.

### Non-functional

- **NFR-1:** Binds 127.0.0.1 only; never a non-loopback interface.
- **NFR-2:** One proxy process per machine, not per env.
- **NFR-3:** Adds negligible latency for local use.

## Interface

```bash
spwn status
# api      -> 127.0.0.1:41002
# db       -> 127.0.0.1:41001
# url      -> http://feat-login.localhost:7777
```

## Acceptance criteria

- [ ] `spwn status` prints every named port with its host port and the env's URL, matching `.spwn/env`.
- [ ] Opening the env URL in a browser on a clean machine (no hosts-file or DNS changes) reaches the env's primary service.
- [ ] Two envs have distinct URLs that reach their own services.
- [ ] The proxy listens on 127.0.0.1 only (verified by inspecting listening sockets).
- [ ] Exactly one proxy process exists with any number of envs running.
- [ ] After `spwn down`, the env's URL returns an error page naming the missing env rather than hanging or hitting another env.
- [ ] Killing the proxy and running `spwn up` or `spwn doctor` brings it back with all live routes.
- [ ] WebSocket upgrades pass through the proxy (common for dev servers).

## Out of scope

- HTTPS, authenticated URLs and remote access (R24).
- Per-service subdomains beyond the primary port (could follow if asked).

## Edge cases and failure modes

- Proxy port in use by something else: pick the configured fallback and print the URL that works.
- Env name not a valid DNS label: derive a safe label and print it.
- Browser without `*.localhost` loopback behavior: document the known exceptions.

## Open questions / decisions

- Proxy port: 80 needs privileges on most systems; default to a fixed high port (e.g. 7777) and document it, with an opt-in for 80.
- Does the proxy also serve a tiny index page listing envs? Useful but not required by R14.
