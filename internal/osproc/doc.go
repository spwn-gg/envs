// Package osproc is the thin OS layer for processes spwn spawns.
//
// Responsibility: start a process in its own process group with stdout and
// stderr already opened on log files, freeze and thaw a whole group
// (SIGSTOP/SIGCONT to -pgid), and derive an Identity (pid plus start time)
// that survives pid reuse so a restarted daemon can re-adopt what it finds.
// Per-OS details live in _darwin and _linux files.
//
// Invariants:
//   - Every spawn sets Setpgid so signals can reach grandchildren (go run
//     exec'ing the real binary, for instance).
//   - Signals always go to the group (-pgid), never to a single pid.
//   - The caller supplies the environment and working directory; this package
//     never reads os.Environ itself.
//   - Log files are passed as open files so no spwn process sits in the
//     write path and services outlive the daemon.
//
// It must never use sudo, run shells, or interpret the command it is given.
package osproc
