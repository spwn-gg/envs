// Package data materializes, forks and resets the [data.*] entries of an env
// (R5, R6, R7).
//
// Responsibility: place each entry under the env's data root, build one
// quiesce Plan per fork so the parent is interrupted once for all entries,
// clone entries through a fs.Backend or the pg template strategy, and manage
// golden snapshots named <name>@<hash> with input hashing and retention.
//
// Invariants:
//   - One plan per fork: on an atomic backend nothing stops; on a per-file
//     backend every owning service is paused together, synced, cloned and
//     resumed, and the pause duration is reported.
//   - Clones are crash-consistent images; stale lock files (postmaster.pid)
//     are removed in the clone before the child starts.
//   - Snapshot ids are content-addressed by their inputs, so an unchanged
//     input reuses the golden instead of rebuilding.
//   - Data roots live on one filesystem; materializing across volumes is
//     refused.
//
// It must never signal services directly (it asks a Quiescer), write the
// registry, or delete a data root that a record still references.
package data
