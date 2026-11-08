// Package process is the Driver for services declared with run = "...".
//
// Responsibility: spawn the command through osproc in its own process group
// with logs on .spwn/logs/<svc>.log, stop it by signalling the group
// (SIGTERM, then SIGKILL after the grace period), pause and resume it with
// SIGSTOP/SIGCONT, and report liveness by pgid plus start time.
//
// Invariants:
//   - The service inherits the caller's environment from the Service value,
//     never the daemon's.
//   - Restart-on-failure (up to 3 times before degraded) is the daemon's
//     supervisor's job; this driver only starts, stops and reports.
//
// It must never run the command through a shell it was not asked for, or
// signal a single pid.
package process
