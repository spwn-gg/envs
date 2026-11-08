// Package scaffold drafts a spwn.toml for an existing project (R13).
//
// Responsibility: read a Compose file through package compose and propose a
// spec: one service per Compose service with ports, a data entry per named
// volume (Postgres and Redis images recognised), and TODO comments where the
// user must decide.
//
// Invariants:
//   - Draft returns bytes; the CLI decides whether to write them and never
//     overwrites an existing spwn.toml without --force.
//   - On macOS the draft steers Postgres to a process service, because
//     Docker Desktop bind mounts are slow and named volumes cannot be forked.
//
// It must never modify the Compose file it reads.
package scaffold
