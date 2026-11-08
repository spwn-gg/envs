// Package config loads and validates spwn.toml (R1, feature PRD 001).
//
// Responsibility: decode spwn.toml with go-toml/v2, index the position of every
// key with go-toml's AST parser, decode strictly into Spec with every spec
// default applied, and run the cross-reference, graph and template checks. All
// problems come back as Diagnostics with the file, line and column that caused
// them, collected in one pass.
//
// Layering: [profiles.X] tables and spwn.local.toml are parsed and checked for
// known top-level keys only; merging them arrives with R22. extends is
// reported as unsupported.
//
// Invariants:
//   - Unknown keys are errors, not warnings.
//   - Load is pure with respect to the machine: it reads only the files it is
//     pointed at and never consults the registry or the daemon. Find runs
//     git rev-parse to locate the worktree root.
//   - Secrets referenced by the spec are resolved elsewhere; Spec holds names,
//     never values.
//
// It must never write any file, render templates with runtime values (see
// package template), or read a user's Compose file.
package config
