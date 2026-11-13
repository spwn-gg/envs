# 008: Preview proxy

**Status:** Done
**Priority:** P0
**Owner:** Mark
**Last updated:** 2026-11-08
**Requirements:** R14 (minimal preview: port map plus one `*.localhost` URL per env)
**Related:** [spec](../spec/spwn-toml-v1.md) "Ports and preview URLs", `[proxy]`; [design §1, §9 `proxy`](../../design/001-architecture.md);
hosted by [007](007-daemon.md)

## Summary

The daemon serves one reverse proxy per machine on 127.0.0.1, so every env's `http` ports open in a browser at
`http://<route>.<slug>.localhost:8642` with no DNS, hosts-file or port lookup. Routes follow envs as they come up,
fork and go down.

## Problem / motivation

Overview workflow 4: "every environment opens in a browser with no DNS, hosts-file or port lookup." Today spwn
prints those URLs (002 FR-15) but nothing answers them. Agents doing browser testing (a Playwright run in env A)
need a stable name that can never reach env B by mistake (spec `[proxy]`).

## User stories

- As a **developer**, I want to click the URL `spwn up` prints and see my app, for each of my four envs.
- As an **agent**, I want a Playwright run in my env to hit my env's frontend and API, never another env's.
- As a **developer**, I want `http://<slug>.localhost:8642` to open the env's main app without remembering routes.

## Requirements

### Functional

- **FR-1: Listen.** The proxy listens on `127.0.0.1:<proxy_listen>` from user config (default 8642), never on any
  other interface. It runs inside the daemon (007) whenever the daemon runs.
- **FR-2: Routes.** Each env in `running` or `degraded` state contributes one route per `http` port with a route
  name (spec `[ports.<name>].proxy`): the host its spec renders (`[proxy].host`, default
  `{{ route }}.{{ env.slug }}.{{ domain }}`) maps to `127.0.0.1:<host port>`. Envs owned by `--foreground`
  processes are routed too, from the registry.
- **FR-3: Env default.** `http://<slug>.<domain>:<listen>/` routes to the env's first `http` port with a route, so
  each env has one short URL (R14).
- **FR-4: Matching.** The `Host` header decides the route, case-insensitively, ignoring the port. Requests for
  unknown hosts get `404` with a plain page listing the live routes; requests for a known route whose upstream does
  not answer get `502` naming the env, the service and the port.
- **FR-5: Protocols.** HTTP/1.1 and HTTP/2 cleartext from clients, websockets (`Upgrade`), and streaming responses
  (server-sent events, chunked) pass through without buffering.
- **FR-6: Headers.** The upstream sees the original `Host` header, plus `X-Forwarded-Host`, `X-Forwarded-Proto`
  and `X-Forwarded-For`.
- **FR-7: Freshness.** Routes update within 1 s of an env changing state (up, fork, reset, down, degraded), without
  restarting the listener or dropping open connections to other envs.
- **FR-8: Port in use.** If the listen port is taken, the daemon runs without the proxy, logs why, and `spwn status`
  and `spwn daemon status` say "proxy unavailable: 127.0.0.1:8642 in use". URLs are still rendered.
- **FR-9: Disabled.** `[proxy] enabled = false` in a spec removes that env's routes. A spec `[proxy] listen` that
  differs from the machine's `proxy_listen` is a warning at `spwn check`: the proxy is shared, so the user config
  decides.
- **FR-10: Status.** `spwn status` marks each URL as served or not; `spwn proxy routes [--json]` lists the route
  table.

### Non-functional

- **NFR-1:** The proxy adds under 1 ms of latency at the median for a local upstream.
- **NFR-2:** It never binds beyond 127.0.0.1 (spec NFR security), verified by a test that dials the machine's
  non-loopback addresses.
- **NFR-3:** Standard library only (`net/http/httputil.ReverseProxy`).

## Interface

```text
$ spwn status
k7mq 01JC4Z... running  owner daemon
  port     web   41230   http://web.k7mq.localhost:8642   (served)
$ spwn proxy routes
web.k7mq.localhost      -> 127.0.0.1:41230   k7mq  web
k7mq.localhost          -> 127.0.0.1:41230   k7mq  web (default)
api.p2xd.localhost      -> 127.0.0.1:41240   p2xd  api
```

## Acceptance criteria

- [x] Two envs from the same spec, both with route `web`, answer at `web.<slug1>.localhost:8642` and
      `web.<slug2>.localhost:8642` with their own content; `<slug>.localhost:8642` reaches each env's first route.
- [x] A fork's routes appear within 1 s of the fork finishing and disappear within 1 s of its `down`, while a
      websocket to the parent stays open.
- [x] A websocket echo and a server-sent-events stream pass through with no buffering (events arrive one by one).
- [x] An unknown host gets 404 listing live routes; a stopped upstream gets 502 naming env, service and port.
- [x] The upstream sees the original `Host` and the `X-Forwarded-*` headers.
- [x] Nothing listens on a non-loopback address.
- [x] With 8642 taken by another process, `up` still succeeds and `status` reports the proxy as unavailable.
- [x] A real browser opens `http://<route>.<slug>.localhost:8642` with no DNS or hosts-file change (manual check in
      Chromium on this Mac).

## Out of scope

- Port 80 (`spwn proxy install` with a privileged helper, P1); TLS; authentication of preview URLs (R24).
- Making `*.localhost` resolve for non-browser clients on macOS (spec decision: those use `127.0.0.1:<port>`).
- Routing `tcp` ports.
- Team-server wildcard domains (R23).

## Edge cases and failure modes

- Two specs render the same host (a custom `[proxy].host` without the slug): the first env keeps the route, the
  second gets none, and both `status` outputs say so.
- An upstream that takes long to respond: no proxy timeout beyond the client's; slow dev servers keep working.
- A route for an env in `stopped` state: removed, so the 404 page shows what is live instead of a misleading 502.
- Request bodies and responses of any size stream through; the proxy holds nothing in memory beyond buffers.

## Open questions / decisions

- **2026-11-12:** the schema moved to the Compose shape with [PRD 014](014-compose-shaped-schema.md); `[ports.<name>]`
  is now an entry of the owning service's `ports` array, with the same `proxy` key.

- **Decision (proposed):** keep the original `Host` header (FR-6). Redirects, cookies and absolute URLs the app
  builds then point back at the preview URL. Some dev servers check the host (Vite's `server.allowedHosts`, webpack
  `allowedHosts`); `spwn init` and the docs will tell users to allow `.localhost`.
- **Open:** should the proxy instead rewrite `Host` to `127.0.0.1:<port>` per route (an opt-in
  `[ports.<name>] proxy_host = "upstream"`), for apps that cannot be configured?
- **Decision:** `spwn status` asks a running daemon (never starting one) and prints
  "proxy unavailable: <addr> in use" under the env when the proxy is down (FR-8).
- **Verified (2026-11-08):** in the desktop app's Chromium browser pane, `http://<slug>.localhost:8642`,
  `http://admin.<slug>.localhost:8642` and a fork's `http://web.<fork>.localhost:8642` (opened right after `spwn fork`
  returned) showed each env's own page, with the original Host and X-Forwarded-Host. A server-sent-events stream
  ticked through the proxy, and an unknown host got the 404 route list. No DNS or hosts-file change was needed.
  `lsof` showed the daemon listening on 127.0.0.1:8642 only.
- **Decision (2026-11-10, resource review):** the route table is rebuilt after every job and, on the 500 ms ticker,
  only when the registry's `envs` directory changed (every record write renames a file into it). An idle daemon
  does one `stat` per tick instead of reading every record. The ticker stays because envs started with
  `--foreground` write the registry without the daemon. Test: `TestRoutesRebuildOnlyOnChange`.
