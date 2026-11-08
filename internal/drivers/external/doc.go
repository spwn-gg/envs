// Package external is the Driver for services spwn does not manage.
//
// Responsibility: represent a dependency that already runs elsewhere (a
// shared database, a cloud endpoint) so that the engine can run its
// readiness check, export its address, and include it in status, while
// Start, Stop, Pause and Resume are no-ops that succeed.
//
// Invariants:
//   - An external service is never started, stopped, paused or signalled.
//   - Its data is never forked; a fork of an env with external services
//     points the child at the same endpoint and says so in the fork result.
//
// It must never connect to the endpoint except through the declared probe.
package external
