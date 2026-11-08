// Package template renders the {{ ns.key }} placeholders used in spwn.toml.
//
// Responsibility: substitute dotted lookups such as {{ ports.api }} or
// {{ env.slug }} from a Context, and statically validate a string against the
// namespaces and keys the spec defines so spwn check can report unknown
// references before anything runs.
//
// Invariants:
//   - Only dotted lookups are supported: no functions, pipelines, conditionals
//     or text/template syntax.
//   - Rendering is total: every placeholder must resolve or Render fails;
//     nothing is left half-substituted.
//   - Values are opaque strings; the package does not know which are secrets
//     and must never log a rendered result.
package template
