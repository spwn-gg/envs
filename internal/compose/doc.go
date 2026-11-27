// Package compose reads Compose projects and generates spwn's per-env override
// (R4, PRD 010).
//
// Responsibility: load the user's Compose files through compose-go v2 so they
// are interpreted exactly as docker compose interprets them, expose the view
// of them the config package needs (services, published ports, mounts, health
// checks, profiles, named volumes), and produce .spwn/compose.override.yml,
// which remaps published ports into the env's block, binds spwn's volumes over
// the paths they back, labels every resource and turns Compose's restart
// policy off.
//
// Invariants:
//   - Pure: Load reads files, Override returns bytes; nothing here runs docker
//     or writes to disk. Output is golden-tested without Docker.
//   - The user's files are inputs only; every per-env change goes in the
//     override.
//   - Ports are published on 127.0.0.1 only.
//   - It does not import package config: config loads Compose includes through
//     it, and validation against spwn.yaml happens there.
//
// It must never edit or rewrite a user's Compose file.
package compose
