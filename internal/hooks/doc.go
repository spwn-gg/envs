// Package hooks runs the lifecycle hook arrays from spwn.toml (R8).
//
// Responsibility: execute the create, provision, ready, pre_fork, post_fork,
// pre_snapshot, post_reset and teardown hooks in order, each with its cwd,
// optional "in" service (docker exec), timeout and on_fail policy, and skip a
// hook whose inputs hash matches the one recorded in .spwn/hooks/<name>.hash.
//
// Invariants:
//   - Hooks run with the caller's environment and cwd as carried on the
//     request, plus the env's <NAME>_PORT and spwn variables. They never see
//     the daemon's environment.
//   - A hook's output goes to the job log, never to the daemon's stdout.
//   - inputs hashing covers file contents, not mtimes, so a fork that copies
//     the hash files makes provision a no-op in the child.
//
// It must never run with sudo, persist the environment it was given, or edit
// the files it hashes.
package hooks
