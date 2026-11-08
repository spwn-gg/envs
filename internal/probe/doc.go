// Package probe implements service readiness checks (R3).
//
// Responsibility: evaluate the http, tcp, cmd and log checks a service
// declares and wait, with the service's timeout and interval, until one
// passes.
//
// Invariants:
//   - Checks run from the caller's view of the machine: http and tcp dial
//     127.0.0.1 and the env's ports; cmd runs with the caller's environment;
//     log tails the service's own .spwn/logs file.
//   - Wait respects context cancellation and never outlives its timeout.
//   - Polling starts at 25ms and doubles up to the check's interval, so a
//     service that is ready at once is seen at once.
//
// It must never start or signal services or make network calls beyond the
// loopback targets the spec names.
package probe
