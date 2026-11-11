// Package agentctx writes what an agent needs to know about its env (R10).
//
// Responsibility: at ready, write .spwn/AGENT.md (how to reach services, when
// to fork or reset, and first the env lock rule when [limits].active >= 1, PRD
// 013 FR-14), and the import lines that include_in adds to the host's own
// context files. .spwn/env (ids, ports, URLs as KEY=value) is still to come
// with R10's env file step.
//
// Invariants:
//   - Writes are idempotent: the same env produces byte-identical files.
//   - include_in edits are confined to a marked block, so repeated runs and
//     removals leave the user's text untouched.
//   - Files contain ports, URLs, paths and guidance only; never a secret
//     value.
//
// It must never write outside the worktree's .spwn/ directory and the files
// include_in names.
package agentctx
