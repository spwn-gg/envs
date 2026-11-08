// Package paths resolves where spwn keeps its state on a machine.
//
// Responsibility: turn the XDG base directories and the user's config.toml
// overrides into one Dirs value: config dir, state dir, runtime dir, data_root,
// worktree_root and the daemon socket path.
//
// Invariants:
//   - Every other package takes a Dirs value; none of them computes a path
//     under $HOME or $XDG_* on its own.
//   - The socket lives under $XDG_RUNTIME_DIR/spwn when that directory exists
//     and falls back to the state dir otherwise.
//   - data_root defaults to $XDG_STATE_HOME/spwn/data and is one filesystem;
//     copy-on-write never crosses it.
//
// It must never create directories, read spwn.toml, or touch the registry.
package paths
