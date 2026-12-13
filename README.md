# spwn

**Per-worktree environments that fork and reset.**

spwn gives every coding agent its own running copy of your stack: services, databases, files, ports and a
browser URL. The world is described once in a committed `spwn.yaml`, shaped like Docker Compose. Any
environment can be forked in seconds while it runs, and reset to a known state when the agent breaks it.

- Website and docs: <https://envs.spwn.gg>
- `spwn.yaml` reference: <https://envs.spwn.gg/docs/spwn-yaml.html>
- What we are building: [`product_requirements/`](product_requirements/README.md)
- How it is built: [`design/001-architecture.md`](design/001-architecture.md)

spwn is under active development toward its first release. The feature index in
[`product_requirements/README.md`](product_requirements/README.md) says what is done and what is still in
progress.

## The problem

Git worktrees isolate code, not runtime. Five agents on five branches still share one machine's ports, one
local database, one Docker daemon and one set of secrets. They collide, and each agent blames its own code.

Existing fixes cover pieces: per-worktree port tools, Compose project isolation, database branching for one
engine at a time, or cloud sandboxes. spwn isolates everything else and forks it as one unit.

## What spwn does

- **Every worktree gets its own world.** `spwn up` allocates a contiguous block of host ports, starts the
  declared services, and gives each HTTP port a URL under `*.localhost` with no DNS or hosts-file changes.
- **Forks happen mid-task.** `spwn fork` copies every stateful service, the working tree, and the ports and
  URL bound to them as one operation while the parent keeps running. On ZFS or btrfs the fork is an atomic
  snapshot; on APFS the services pause together for the length of the clone.
- **Reset is cheap.** `spwn reset` returns the environment's volumes to the snapshot they started from and
  leaves everything else running.
- **Seeding happens once.** The first `spwn up` builds a golden snapshot keyed by the hash of your migrations
  and seeds. Every later environment, on any branch, clones that snapshot instead of seeding again.
- **Agents drive their own environment.** The same binary serves an MCP server scoped to the agent's own
  environment, with tools such as `env_fork`, `env_reset`, `env_snapshot`, `env_status` and `env_logs`, and
  writes a context file that tells the agent when to fork or reset.
- **Your Compose file stays yours.** `include` reads an existing `compose.yml` exactly as `docker compose`
  does and never edits it. `spwn.yaml` only adds what Compose cannot say: where a fresh database comes from
  and how it forks.
- **Nothing leaks.** `spwn down` frees the ports and removes the volumes. After a crash, `spwn doctor`
  reconciles the registry so no ports, containers or data directories are left behind.

## A look at it

```console
$ spwn status
abcd
  orders  running
  api       :41000   http://api.abcd.localhost:8642
  postgres  :41001   redis  :41002

$ spwn fork --name try-migration
forked k7mq from abcd
  worktree  ../orders-k7mq   spwn/k7mq
  pgdata    copy-on-write    pause 140 ms
  api       :41010   http://api.k7mq.localhost:8642
  postgres  :41011   redis  :41012

$ cd ../orders-k7mq && go run ./cmd/migrate up
0042 drop column orders.legacy_ref

$ spwn reset
reset k7mq to seeded@3f9a1c
```

Sample output for an imagined repo; the pause is measured and printed on every fork. Measured on 2026-12-08 on an
M3 Pro MacBook with Docker Desktop, where the clone is `clonefile` on APFS: four forks of `testdata/bench-world`
(a 3 GB Postgres under pgbench load, Redis and 1,000 uploaded files) paused the parent 270 to 276 ms each and took
27 s in total including each child's start; a Compose-defined Postgres forked with a 140 ms pause. On ZFS or btrfs
the fork is a snapshot and nothing pauses. `testdata/bench-world/bench.sh` prints the numbers for your own machine.

## One file

A Go API with Postgres and Redis. New environments fork a seeded Postgres, Redis starts cold, and the agent
gets fork and reset tools.

```yaml
version: 1

services:
  api:
    run: go run ./cmd/api          # listens on $HTTP_PORT
    ports: ["http"]
    environment: { DATABASE_URL: "{{ volumes.pgdata.url }}" }
    depends_on: [postgres, redis]
    healthcheck: { http: "http://127.0.0.1:{{ ports.http }}/healthz" }

  postgres:
    image: postgres:17
    ports: ["pg:5432/tcp"]
    volumes: ["pgdata:/var/lib/postgresql/data"]
    healthcheck: { cmd: "pg_isready -q -h 127.0.0.1 -p {{ ports.pg }}" }
    post_start:
      - name: migrate and seed
        command: go run ./cmd/migrate up && go run ./cmd/seed
        inputs: ["db/**"]

  redis:
    image: redis:7
    ports: ["redis:6379/tcp"]

volumes:
  pgdata:
    source: snapshot:seeded
    url: "postgres://postgres@127.0.0.1:{{ ports.pg }}/app?sslmode=disable"

snapshots:
  seeded:
    volumes: [pgdata]
    inputs: ["db/**"]
```

Services use the same keys Compose does: `services`, `image`, `ports`, `volumes`, `environment`,
`healthcheck`, `depends_on`, `profiles`. The driver is inferred from the keys: `run` is a host process,
`image` a container, and a service from an included Compose file is a Compose service. Named ports get a
fixed offset in the environment's port block and are exported as environment variables, so nothing listens
on 3000 or 5432 by accident.

## Install

```sh
go install github.com/spwn-gg/envs/cmd/spwn@latest
```

Or take a prebuilt binary for macOS or Linux from the [releases page](https://github.com/spwn-gg/envs/releases)
and put it on your `PATH`. `spwn version` says which build you have.

The host needs spwn, git and a container runtime. Databases, caches and their client tools come from
container images; nothing else is installed on the machine.

```sh
spwn check          # validate spwn.yaml, errors with file:line
spwn up             # create or resume the env for this worktree
spwn fork           # fork the running world into a child env
spwn reset          # return the env's data to its base snapshot
spwn down           # stop the env, free the ports, remove the volumes
spwn install        # wire spwn into Claude Code, Herdr or Cursor
spwn version        # print the version, Go toolchain and platform
spwn --help         # every verb
```

## How it fits in

spwn is an engine, not a platform. It does not run or supervise agents, manage sessions, or host cloud
sandboxes. Hosts such as Claude Code, Herdr and Cursor call the CLI when a worktree is created; the agent
inside that worktree talks to the MCP server. Both drive the same engine from the same file.

One static binary for macOS (APFS) and Linux (ext4, XFS, btrfs, ZFS). Containers go through the `docker`
CLI. No VM, no Docker-in-Docker, and no network calls you did not configure; it works air-gapped.

## Contributing

The source of truth for *what* to build is [`product_requirements/`](product_requirements/README.md); the
technical design is [`design/001-architecture.md`](design/001-architecture.md); conventions for working in
the repo are in [`CLAUDE.md`](CLAUDE.md).

```sh
go build ./...        # build everything
go test ./...         # unit tests; no Docker, ZFS or Postgres needed
go vet ./... && gofmt -l .
```

Integration suites run against real Docker, ZFS, btrfs and Postgres behind build tags; see the design doc.

## License

spwn, the engine in this repository, is open source under the [Apache License 2.0](LICENSE). Use it, modify it
and ship it, commercially or not, under the terms of that license. The team server that the `remote` mapping
in `spwn.yaml` points to is a separate, commercial product and is not in this repository.
