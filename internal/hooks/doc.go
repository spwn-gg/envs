// Package hooks runs the lifecycle hook arrays from spwn.yaml (R8).
//
// Responsibility: execute the create, provision, ready, pre_fork, post_fork,
// pre_snapshot, post_reset and teardown hooks in order, each with its cwd,
// environment, timeout and on_fail policy, and skip a hook whose inputs hash
// matches the one recorded in .spwn/hooks/<phase>.<name>.hash. Running a hook
// inside a service's container (the spec's `in` key) arrives with the
// container driver (R16).
//
// Invariants:
//   - Hooks run with the caller's environment and cwd as carried on the
//     request, plus the env's <NAME>_PORT and spwn variables. They never see
//     the daemon's environment.
//   - A hook's output goes to the job log, never to the daemon's stdout.
//   - inputs hashing covers the run string and file contents, not mtimes, so
//     a fork that copies the hash files makes provision a no-op in the child.
//   - A hash is written only after the hook succeeds.
//   - Each hook runs in its own process group, which is stopped when the hook
//     exits, times out or is cancelled, so a hook never leaves processes
//     behind (`some-daemon &` in a hook is stopped with it).
//
// It must never run with sudo, persist the environment it was given, or edit
// the files it hashes.
package hooks
