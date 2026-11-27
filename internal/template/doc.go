// Package template parses and renders the {{ ns.key }} placeholders used in
// spwn.yaml.
//
// Responsibility: find the placeholders in a string (Parse), so package config
// can check every name statically at spwn check time, and substitute dotted
// lookups such as {{ ports.api }} or {{ env.slug }} from a flat map of values
// (Render).
//
// Syntax: a placeholder is "{{", optional spaces, a dotted name or a
// double-quoted string literal, optional spaces, "}}". A name is one or more
// dot-separated segments of letters, digits, "_" and "-", starting with a
// letter or "_". A literal renders as its contents, which is how a literal
// "{{" is written: {{ "{{" }}.
//
// Invariants:
//   - Only dotted lookups and string literals are supported: no functions,
//     pipelines, conditionals or text/template syntax.
//   - Rendering is total: every placeholder must resolve or Render fails;
//     nothing is left half-substituted.
//   - Values are opaque strings; the package does not know which are secrets
//     and must never log a rendered result.
package template
