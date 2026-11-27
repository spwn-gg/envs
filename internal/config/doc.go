// Package config loads and validates spwn.yaml (R1, feature PRD 001; Compose-shaped since PRD 014; YAML since
// PRD 017).
//
// Responsibility: read spwn.yaml into yaml.v4's node tree, index the line and
// column of every key from the nodes, decode strictly into Spec with every spec
// default applied, and run the cross-reference, graph and template checks. All
// problems come back as Diagnostics with the file, line and column that caused
// them, collected in one pass. Keys of the earlier shape (ports.*, data.*,
// stage, ready, in, one secrets table) get a diagnostic that names their
// replacement (PRD 014 FR-13).
//
// Shape: anything a service uses is declared on the service (ports, volume
// mounts, environment, secrets, profiles, post_start and pre_stop); top-level
// keys are shared or env-wide things. Spec keeps flat Ports and Volumes with
// their owning service so the engine and drivers read one place.
//
// Layering (merge.go): the spwn bases a file's include lists (spwn*.yaml) merge
// before it, depth first; spwn.local.yaml merges last when
// LoadOptions.LocalOverrides is set. Mappings merge key by key, the lists of
// hooks, ports, post_start and pre_stop append, other values are replaced, and
// services.<name>: false disables a service. Every key keeps the file and line
// of the layer that set it, so diagnostics name that layer. Any other YAML file
// in include is a Compose file, read through package compose exactly as docker
// compose reads it (PRD 010); its services join the Spec by their Compose
// names, a services.<name> mapping adds spwn's common keys to one, and
// volumes.<name> adds fork settings to a Compose named volume.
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
// package template), or edit a user's Compose file.
package config
