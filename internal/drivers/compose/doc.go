// Package compose is the Driver for services backed by a Compose project (R4).
//
// Responsibility: run docker compose with a per-env project name, the user's
// files, and the generated .spwn/compose.override.yml (port remap, volume
// swap) produced by package internal/compose; stop, pause, unpause, status
// and exec map onto the matching compose subcommands.
//
// Invariants:
//   - The user's Compose files are passed to docker compose exactly as
//     written; all per-env changes live in the override file under .spwn/.
//   - Project names are unique per env so two envs of one repo never share
//     networks or volumes.
//
// It must never edit, reformat or copy the user's Compose files.
package compose
