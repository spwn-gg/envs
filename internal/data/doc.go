// Package data materializes, forks and resets the [volumes.*] entries of an env
// (R5, R6, R7).
//
// Responsibility: the snapshot store (golden <name>@<hash>, saves <name>@<n>,
// fork points fork@<id>), golden-snapshot content hashing, build locks,
// crash-safe publishing and retention. The engine materializes, forks and
// resets entries with these and a data/fs backend.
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
// It must never signal services, write the registry, or delete a snapshot
// that a live env uses as its base.
package data
