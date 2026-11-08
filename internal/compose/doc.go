// Package compose reads Compose projects and generates spwn's per-env override
// (R4).
//
// Responsibility: load the user's Compose files through compose-go v2 so they
// are interpreted exactly as docker compose interprets them, then produce
// .spwn/compose.override.yml that remaps published ports into the env's block
// and swaps named volumes for the env's data entries.
//
// Invariants:
//   - Pure: Load reads files, Override returns bytes; nothing here runs docker
//     or writes to disk. Output is golden-tested without Docker.
//   - The user's files are inputs only; every per-env change goes in the
//     override.
//   - Ports are published on 127.0.0.1 only.
//
// It must never edit or rewrite a user's Compose file.
package compose
