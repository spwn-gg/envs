// Package job tracks the long-running verbs the daemon executes.
//
// Responsibility: a table of jobs keyed by id, a bounded log ring per job,
// and streaming of api.JobEvent values to any number of subscribers so a
// client can attach, disconnect and reattach by id.
//
// Invariants:
//   - A job runs to completion whether or not a client is attached.
//   - Log lines are ordered by Seq and a late subscriber first receives the
//     ring's contents, then live events.
//   - Finished jobs are kept for a bounded time, then dropped.
//
// It must never hold the caller's environment or secrets in the job record
// or its log.
package job
