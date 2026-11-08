// Package proxy serves the <route>.<slug>.localhost URLs for every env (R14).
//
// Responsibility: an httputil.ReverseProxy on 127.0.0.1:8642 (default) that
// parses the Host header into route and env slug, looks the pair up in a
// route table the daemon keeps current, and forwards to the env's port.
//
// Invariants:
//   - The listener binds 127.0.0.1 only; never 0.0.0.0 or an interface
//     address.
//   - The URL is browser-only: Chromium and Firefox resolve *.localhost, the
//     OS resolver does not, so code uses http://127.0.0.1:<port> instead.
//   - An unknown host returns 404 with the slugs it does know, never a
//     default upstream.
//
// It must never terminate TLS, authenticate, or forward anywhere but a port
// in the route table.
package proxy
