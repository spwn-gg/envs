// Package compose is the Driver for services of an included Compose file (R4, PRD 010).
//
// Responsibility: run `docker compose -p <project> --project-directory <worktree> -f <files…> -f
// .spwn/compose.override.yml up -d --no-deps <service>` with a per-env project name, the user's files and the
// override package internal/compose generated, then hand the container Compose created (found by Compose's own
// labels) to drivers/container for everything else: stop, pause, unpause, exec, wait, logs and state. Down removes
// the whole project with `docker compose down --volumes --remove-orphans`.
//
// Invariants:
//   - The user's Compose files are passed to docker compose exactly as written; all per-env changes live in the
//     override file under .spwn/.
//   - Project names are unique per env so two envs of one repo never share containers, networks or volumes.
//   - Secret values reach the compose CLI only through its process environment, never a file or argv.
//
// It must never edit, reformat or copy the user's Compose files.
package compose
