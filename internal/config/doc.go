// Package config loads and validates spwn.toml (R1).
//
// Responsibility: read the layer chain spwn.toml → extends → [profiles.X] →
// spwn.local.toml as raw maps, merge them (tables merge, hook arrays append,
// false disables), carry a keypath → {file, line} side table through the
// merge, decode strictly into Spec, and run cross-reference validation. Every
// Diagnostic names the file and line of the layer that set the offending
// value.
//
// Invariants:
//   - Unknown keys are errors, not warnings.
//   - Load is pure with respect to the machine: it reads only the files it is
//     pointed at and never consults the registry or the daemon.
//   - Secrets referenced by the spec are resolved elsewhere; Spec holds names,
//     never values.
//
// It must never write any file, render templates (see package template), or
// rewrite a user's Compose file.
package config
