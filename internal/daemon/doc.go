// Package daemon is the per-user process that owns the engine, registry and
// proxy.
//
// Responsibility: serve the api over JSON-on-HTTP on a Unix socket, start
// lazily on the first mutating verb and exit after 10 minutes with no live
// envs, serialize mutations per env, supervise run services (restart on
// failure up to 3 times, then degraded), re-adopt services it finds in the
// registry after a restart by pid plus start time, run the idle and ttl
// reaper, and host the proxy.
//
// Invariants:
//   - It is the only writer of the registry and port table; it holds the
//     singleton lock for its whole life.
//   - Hooks and services run with the environment carried on each request,
//     never the daemon's own.
//   - Services are spawned to outlive it: own process group, logs as open
//     files; the daemon never sits in a log's write path.
//   - A client with a different binary version may ask it to re-exec; it then
//     adopts the running services rather than restarting them.
//   - The socket is mode 0600 under the user's runtime dir.
//
// It must never listen on a TCP port other than the proxy's 127.0.0.1 address,
// write secrets to disk, or act on an env without a request naming it.
package daemon
