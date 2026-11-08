// Package api holds the wire types the daemon and its clients exchange.
//
// Responsibility: JSON request and response envelopes, per-verb argument
// types, job events, and the error shape, shared by package daemon, client,
// cli and mcp. The same shapes back spwn ... --json output, so this package
// is the JSON contract the Herdr plugin and the benchmark harness consume.
//
// Invariants:
//   - Every Request carries the caller's environment and working directory
//     so hooks and services run with them; the daemon never substitutes its
//     own.
//   - Environ is transport only: it is never written to a log, a job record
//     or the registry.
//   - Wire types are plain data: no methods that do I/O, no imports of
//     packages that do.
//
// Adding a field is compatible; renaming or removing one is a protocol change
// and bumps Version.
package api
