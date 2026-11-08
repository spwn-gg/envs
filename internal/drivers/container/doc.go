// Package container is the Driver for services declared with image = "...".
//
// Responsibility: docker run with the env's label, host port publishing on
// 127.0.0.1, bind mounts for the env's data entries, and the caller-supplied
// environment; stop, pause (docker pause) and unpause; status and exec via
// the shared Runtime.
//
// Invariants:
//   - Every container carries spwn.env=<id> and a deterministic name, so
//     Start is idempotent and doctor can reconcile.
//   - Ports publish on 127.0.0.1 only.
//
// It must never pull images without being asked, run privileged, or start a
// Docker daemon of its own.
package container
