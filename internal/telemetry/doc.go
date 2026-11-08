// Package telemetry counts the events the validation release measures.
//
// Responsibility: anonymous counters for up, fork, reset and MCP tool calls,
// delivered through a Sink. Noop is the default and the only Sink used until
// the user opts in through config.toml.
//
// Invariants:
//   - Opt-in only: no network call is made unless telemetry is enabled in the
//     user's config, so spwn works air-gapped by default.
//   - Events carry a counter name and nothing else: no env ids, paths,
//     hostnames, spec contents or secrets.
//   - A failing sink never fails the verb that reported to it.
//
// It must never block a verb, retry across runs, or persist a queue on disk.
package telemetry
