// Package engine implements the spwn verbs and the env state machine.
//
// Responsibility: up, down, fork, reset, snapshot, status and logs as pure
// orchestration over injected collaborators: a Spawner for processes, a
// fs.Backend for data, a registry.Store, a drivers.Runtime for containers and
// a Clock. The daemon hosts one Engine; spwn up --foreground and the tests
// run it in-process.
//
// Invariants:
//   - up is idempotent and resumes from any state; each step is a no-op when
//     its result already exists.
//   - Mutations are serialized per env by the caller (the daemon); the engine
//     assumes one writer at a time for a given env.
//   - Every spawned process and hook runs with the caller's environment
//     carried on the request, never the host process's.
//   - Limits ([limits].max_envs, [agent].max_forks) are checked before
//     anything is allocated.
//   - Secrets are resolved through SecretSource at spawn time and handed to
//     processes as environment only; they are never written to disk, stored
//     in the registry or returned in any result.
//
// It must never bind the proxy, serve a socket, or write outside the env's
// data root, worktree .spwn/ directory and the registry.
package engine
