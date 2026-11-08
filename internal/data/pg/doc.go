// Package pg implements the Postgres-specific data operations (R5).
//
// Responsibility: CHECKPOINT a running cluster before a per-file clone, and
// the pg-database template strategy: CREATE DATABASE ... TEMPLATE ...
// STRATEGY=FILE_COPY on Postgres 18 with file_copy_method = clone, after
// terminating connections to the source database.
//
// Invariants:
//   - Connection strings are built from the env's ports and the caller's
//     environment and are used only for the duration of the call.
//   - The dir-per-env clone is the primary fork path; the template strategy is
//     the secondary one and the benchmark's comparison line.
//
// It must never log a connection string or store one anywhere.
package pg
