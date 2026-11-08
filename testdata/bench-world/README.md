# bench-world

The reference world that the public benchmark harness and the integration tests share. It is the
example from the spwn.toml v1 spec: a Go API, a worker, Postgres, Redis and an uploads directory.

| Service   | Driver                | Data entry                               |
| --------- | --------------------- | ---------------------------------------- |
| `api`     | process (`go run`)    | none                                     |
| `worker`  | process (`go run`)    | none                                     |
| `pg`      | process or container  | `[data.pg]` kind `dir` (about 2 GB seeded) |
| `redis`   | process or container  | `[data.redis]` kind `dir`                |
| uploads   | none                  | `[data.uploads]` kind `dir`              |

Planned contents, added as the milestones that need them land:

- `spwn.toml`: the reference spec, used as the fixture for `config` and `check` tests.
- `api/`, `worker/`: minimal Go programs that serve a health endpoint, write to Postgres and Redis
  continuously, and append to `uploads/`, so a fork mid-run has something to prove consistent.
- `seed/`: scripts that grow Postgres to the 2 GB target for the benchmark; unit tests use a tiny seed.
- `compose.yml`: the Compose variant of the same world for the compose driver and `spwn init` tests.

The benchmark harness lives in its own repository and consumes `spwn ... --json`; this directory is the
only fixture both sides agree on. On macOS the world runs Postgres as a process service (Docker Desktop
bind mounts over virtiofs are slow and named volumes cannot be forked).
