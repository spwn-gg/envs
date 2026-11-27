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
- Every service is an image (`postgres:17`, `redis:7`, `nginx:1.27-alpine`), so the host needs only spwn, git and a
  container runtime (design §0). Seeding runs as `post_start` entries inside the containers.
- The Compose-shaped counterpart used by the compose driver and `spwn init` tests is `testdata/compose-world/`.

The benchmark harness lives in its own repository and consumes `spwn ... --json`; this directory is the
only fixture both sides agree on. On macOS the volumes are bind mounts into Docker Desktop's VM; the
file-sharing cost is measured and published rather than avoided (design §10, decision 9).
