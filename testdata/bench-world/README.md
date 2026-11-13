# bench-world

The reference world that the public benchmark harness and the integration tests share: Postgres, Redis and
an uploads directory, with a load generator writing to Postgres so every fork is taken mid-run (spec NFR:
"4 forks of a world (2 GB Postgres, Redis and an uploads directory), mid-run").

| Service    | Driver    | Volume                                                  |
| ---------- | --------- | ------------------------------------------------------- |
| `postgres` | container | `[volumes.pgdata]`, cloned from the `seeded` golden snapshot (about 2 GB); seeded by its `post_start` entries |
| `redis`    | container | `[volumes.redisdata]`, starts empty                     |
| `api`      | container | `[volumes.uploads]`, 1,000 files from the `seeded` snapshot |
| `load`     | container | none; runs pgbench against Postgres so forks are taken mid-run |

- `spwn.toml` is the world. `spwn check testdata/bench-world/spwn.toml` must pass.
- `bench.sh [forks]` brings the world up in a scratch git repository, forks it `forks` times (default 4) while the
  load runs, and prints each fork's `pause_ms` and the total time. Set `BENCH_SCALE` for a smaller database.
- Today it needs Postgres 16+ (`initdb`, `postgres`, `pg_isready`, `pgbench`, `psql`), `redis-server`, `python3`
  and `jq` on the host. That breaks the "nothing on the host" principle (design §0): with the container driver
  (PRD 006) every service moves to an image and `bench.sh` needs only spwn and a container runtime.
- Still to come: `compose.yml`, the Compose variant for the compose driver and `spwn init` tests (milestone 4).

The benchmark harness lives in its own repository and consumes `spwn ... --json`; this directory is the
only fixture both sides agree on. On macOS the world runs Postgres as a process service (Docker Desktop
bind mounts over virtiofs are slow and named volumes cannot be forked). That advice is superseded by design §0:
the world moves to images, and the file-sharing cost is measured and published instead.
