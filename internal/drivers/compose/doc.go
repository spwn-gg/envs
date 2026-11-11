// Package compose is the Driver for services backed by a Compose project (R4, PRD 010).
//
// Responsibility: run docker compose with a per-env project name, the user's files as written and the generated
// .spwn/compose.override.yml (port remap, volume swap, labels) produced by package internal/compose; everything
// that acts on the running container (stop, pause, unpause, exec, wait, logs, state) is delegated to the container
// driver, so a compose service behaves like a container service everywhere else in spwn.
//
// Invariants:
//   - The user's Compose files are passed to docker compose exactly as written; all per-env changes live in the
//     override file under .spwn/.
//   - Project names are unique per env so two envs of one repo never share containers, networks or volumes.
//   - Secret values reach the compose CLI only through its process environment, never argv or a file.
//
// It must never edit, reformat or copy the user's Compose files.
package compose
