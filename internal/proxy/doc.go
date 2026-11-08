// Package proxy serves the <route>.<slug>.localhost URLs for every env (R14, PRD 008).
//
// Responsibility: one httputil.ReverseProxy per machine on 127.0.0.1:8642 (default) that matches the request's
// Host header against a route table the daemon keeps current and forwards to the env's port. The daemon decides
// which routes exist (FR-2, FR-3, FR-7, FR-9); this package only serves them.
//
// Routing:
//   - SetRoutes swaps the whole table atomically; requests already in flight, including upgraded connections,
//     keep their upstream. When two routes claim one host, the first wins and the rest are returned as conflicts.
//   - The Host header is matched case-insensitively, with any port and a trailing dot ignored. An env's default
//     route (<slug>.localhost) is just another entry in the table.
//   - An unknown host gets 404 with a plain-text list of the live routes, one "<host> -> <upstream> (<env>
//     <port>)" line each, never a default upstream. A known host whose upstream does not answer gets 502 naming
//     the env, service, port and upstream.
//
// Forwarding:
//   - The upstream sees the client's original Host header plus X-Forwarded-Host, X-Forwarded-Proto ("http") and
//     X-Forwarded-For; client-supplied X-Forwarded-* headers are dropped first. HTTP_PROXY and friends are ignored.
//   - Responses are flushed as they are written (FlushInterval -1), so server-sent events and chunked responses
//     stream. Websockets and other Upgrade requests pass through over HTTP/1.1.
//   - Clients may speak HTTP/1.1 or HTTP/2 cleartext with prior knowledge (no h2c Upgrade dance); upstreams are
//     always spoken to over HTTP/1.1.
//   - The only server timeouts are on reading request headers and on idle keep-alive connections, so long
//     polls, event streams, websockets and slow dev servers are never cut off by the proxy.
//
// Lifecycle: ListenAndServe refuses, before binding, any address whose host is not a loopback IP literal
// (127.0.0.0/8, ::1) or "localhost" (bound as 127.0.0.1); a taken port returns an error wrapping ErrAddrInUse so
// the daemon can run without the proxy (FR-8). When its context is done it stops accepting, gives in-flight
// requests 5 s to finish, then closes everything that remains, upgraded connections included.
//
// Invariants:
//   - The listener binds loopback only; never 0.0.0.0, ::, or an interface address.
//   - The URL is browser-only: Chromium and Firefox resolve *.localhost, the OS resolver does not, so code uses
//     http://127.0.0.1:<port> instead.
//
// It must never terminate TLS, authenticate, or forward anywhere but a port in the route table.
package proxy
