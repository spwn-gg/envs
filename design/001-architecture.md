# 001: Architecture

**Status:** Approved
**Last updated:** 2026-11-27
**Implements:** [`product_requirements/requirements.md`](../product_requirements/requirements.md) R1–R16 (P0), with
seams for R17–R27
**Contract:** [`product_requirements/spec/spwn-yaml-v1.md`](../product_requirements/spec/spwn-yaml-v1.md)

This is the technical design for spwn: how the one binary is put together, where state lives, how a world fork
works, which Go packages exist and what each may and may not do, in what order to build them, and how they are
tested. The PRDs say *what*; this document says *how*. Feature PRDs in `product_requirements/features/` reference
sections here instead of restating them.

Decisions taken while writing this document are listed in §10 and copied into the spec's "Decisions" section.

## 0. Principle: nothing on the host that doesn't need to be

Set by the user on 2026-11-08, for customers and for the spwn team alike. Everything that can come from a container
image does: databases, caches, their client tools, and the tooling our own integration tests and benchmarks need.

What legitimately lives on the host:

- the `spwn` binary (it supervises processes and clones the host's filesystem);
- `git` (worktrees are git's);
- one container runtime (Docker Desktop, OrbStack, Podman), which replaces every database and cache install;
- `zfs` or `btrfs` tools, only where those filesystems are in use;
- the user's own toolchain for the app code they run as `run` services (`go run`, `npm run dev`);
- for the spwn team only: Go, because darwin behaviour (APFS `clonefile`, process groups) must be tested natively.

Consequences:

- Stateful services (Postgres, Redis, search) default to container services in examples, `spwn init` output and the
  bench world. The `process` driver is for the user's app code.
- spwn never shells out to a host tool to talk to a containerized service: checkpoints, `healthcheck` commands and
  `post_start` / `pre_stop` entries run inside the service's container (PRD 006, PRD 014).
- On macOS a containerized database's data still lives on the host's APFS (bind mount), so forks keep their clone
  speed; Docker Desktop's file sharing costs some database speed, which the benchmark measures and publishes
  instead of avoiding.
- Integration tests that need real databases run in a test container (`testdata/ci/`).

## 1. Shape

spwn is a single static Go binary (`cmd/spwn`, module `github.com/spwn-gg/envs`) that runs in three roles:

```
 hosts                         clients                      the one long-lived process
 ─────                         ───────                      ──────────────────────────
 Claude Code hooks ──▶ spwn up/down/worktree ─┐
 Herdr plugin ───────▶ spwn status --json ────┤  unix socket   ┌──────────────────────────┐
 human ──────────────▶ spwn fork/reset/… ─────┼──────────────▶ │ spwn daemon              │
 agent (stdio MCP) ──▶ spwn mcp ──────────────┘  JSON/HTTP     │  engine (all mutations)  │
                                                              │  job table + log streams │
 browser ──▶ http://api.<slug>.localhost:8642 ───────────────▶ │  reverse proxy 127.0.0.1 │
                                                              │  supervisor + reaper     │
                                                              └─────┬──────────┬─────────┘
                                                                    │ spawns    │ docker CLI
                                                           run services      containers / compose
                                                           (setpgid, logs to .spwn/logs)
```

1. **CLI** (`spwn <verb>`): a thin client. Every verb has `--json`. Read-only verbs (`status`, `logs`, `list`,
   `check`, `doctor --check`) read the registry files directly and work with no daemon running.
2. **MCP server** (`spwn mcp`): a stdio server, one per agent session, also a thin client. It is scoped to one
   env and that env's descendants and never sees another env.
3. **Daemon** (`spwn daemon`): one per user. The first mutating verb starts it; it exits after 10 minutes with no
   live envs. It is the **only writer** of the registry and port table and it owns the engine (mutations
   serialized per env), the `*.localhost` reverse proxy on `127.0.0.1:8642`, supervision of `run` services
   (restart on failure up to 3 times, then the env is `degraded`) and the idle/ttl reaper.

The non-functional requirements allow "no daemon beyond the shared proxy and registry". The daemon is that
process: the proxy and the registry writer are the same thing, and the engine lives with them because the engine
needs `wait4` on its children for exit codes and restarts, and because one writer removes all lock choreography.

The engine is nevertheless a **library** (`internal/engine`) with injected dependencies (`Spawner`, `fs.Backend`,
`Registry`, `Runtime`, `Clock`). Tests and `spwn up --foreground` (CI, devcontainers, Coder workspaces) run it
in-process, with services dying alongside the CLI.

### 1.1 Rules that make the daemon safe

- **The caller's environment travels with the request.** Every request carries the client's `os.Environ()` and
  cwd, and the daemon spawns hooks and services with *that* environment. A daemon started by a Claude Code hook
  has none of the PATH, nvm, direnv or agent sockets of a login shell; services must never inherit it. The socket
  reports the binary's version, and a client whose version differs asks the daemon to re-exec itself (adopting
  running services, §1.2) before proceeding.
- **Long verbs are jobs.** `up`, `fork`, `reset`, `snapshot` and `down` create a job with an id; the API returns
  the id at once and streams the job's log as chunked HTTP. The CLI streams by default and can reattach with
  `spwn job attach <id>`. `env_fork` over MCP blocks until the job finishes unless `wait = false`. Claude Code
  hooks and MCP clients both have timeouts; a request/response verb that runs migrations would hit them.
- **Mutations are serialized per env**, not globally: forking env A never waits for env B's `up`.

### 1.2 Services outlive the daemon

`run` services are spawned with `Setpgid`, with stdout and stderr opened on `.spwn/logs/<service>.log` and passed
as files. The daemon is never in the log path, so a daemon crash loses no output. The registry records each
service's **pgid and process start time**; a restarted daemon re-adopts a service when both still match (pid reuse
after a reboot fails the match). Adopted processes give liveness only, not exit codes, so restart-on-failure
resumes for processes the new daemon spawns. Signals always go to `-pgid`: `go run ./cmd/api` execs a child, and
killing only the leader would orphan the server.

## 2. State on disk

| Location | Contents | Writer |
| --- | --- | --- |
| `$XDG_STATE_HOME/spwn/envs/<ulid>.json` | One record per env: resolved spec, port block, data roots, service pgids / container ids, state, parent and children, base snapshot id, timestamps. Written atomically (tmp + rename). | daemon |
| `$XDG_STATE_HOME/spwn/worktrees/<sha256(path)>` | Worktree path → primary env id plus shared-worktree children. Makes `up` idempotent (one env per worktree). | daemon |
| `$XDG_STATE_HOME/spwn/locks/<hash(project)>.json` | The env lock of one repo (PRD 013): holders with lease expiry and MCP sessions, the FIFO queue, recent losses. One file, so a release and the next grant are one atomic write. Absent while `[limits] active = 0`. | daemon |
| `$XDG_STATE_HOME/spwn/lock` | `flock` held by the running daemon. `doctor --fix` takes the same lock, so it either runs against a stopped daemon or routes through the running one. | daemon, doctor |
| `$XDG_RUNTIME_DIR/spwn/daemon.sock` (fallback: state dir) | The socket. | daemon |
| `$XDG_CONFIG_HOME/spwn/config.yaml` | User config: `port_range` (default `41000-49999`), `data_root`, `worktree_root`, `proxy_listen`, `network_pool` (default `172.28.0.0/14`, /24 per env network), telemetry opt-in. Never in the repo. | user |
| `data_root` (default `$XDG_STATE_HOME/spwn/data`) | `envs/<id>/<data-name>/` and `snapshots/<project>/<name>@<hash>/`. ZFS datasets or btrfs subvolumes where available, plain directories elsewhere. | engine |
| `<worktree>/.spwn/` | `env` (dotenv), `AGENT.md`, `logs/<service>.log`, `compose.override.yml`, `context.json`, `hooks/<name>.hash`. A `shared`-worktree child keeps the same set under `.spwn/forks/<child-slug>/`. | engine |

Copy-on-write works only inside one filesystem, so every `volumes.*` entry of an env lives under `data_root`, and
`up` refuses to materialize across volumes rather than silently copying (spec rule). Cloned worktrees are
different: they are created as **siblings of the parent worktree**, on the repo's filesystem, so `node_modules`
and build caches clone with `clonefile`/reflink instead of being copied into `data_root`.

## 3. Lifecycle

```mermaid
stateDiagram-v2
    [*] --> allocating: up
    allocating --> creating: id, slug, port block, .spwn/
    creating --> provisioning: create hooks, data materialized, infra ready
    provisioning --> starting: provision hooks
    starting --> running: app ready, ready hooks, env + AGENT.md written
    running --> degraded: a service exceeded 3 restarts
    degraded --> running: up
    running --> stopped: idle reaper or env lock release (services stopped, data kept)
    creating --> stopped: up without a lock slot (parked before provisioning)
    stopped --> running: up / lock granted
    allocating --> failed: any step fails
    creating --> failed
    provisioning --> failed
    starting --> failed
    failed --> allocating: up (resumes; completed steps are no-ops)
    running --> destroying: down / ttl
    stopped --> destroying
    failed --> destroying
    destroying --> [*]
```

`up` is idempotent and resumes from any state. Each internal step is a no-op when its result already exists: the
port block is reused if still free, data is left alone if present, a hook is skipped when its `inputs` hash
matches its last success, a running service is not restarted. A failing step marks the env `failed`, keeps its
logs and tears nothing down. Hook points run exactly where the spec places them: `create`, `provision`, `ready`,
`pre_fork`, `post_fork`, `pre_snapshot`, `post_reset`, `teardown`.

**Parked** (PRD 013) is `stopped` with `stopped_reason = "lock"`: with `limits.active ≥ 1`, an env runs only while
it holds (or, as a fork, shares) a slot of its repo's env lock. `up` without a slot completes `creating` and parks
before infra services start; a grant resumes it through the same idempotent `up` path, running any `post_fork` or
`post_reset` hook left pending by a fork or reset made while it was parked.

## 4. The world fork (R6)

The fork is the product's wedge: every stateful thing and the worktree, as one operation, while the parent keeps
running. The engine turns the spec's per-entry `fork` and `quiesce` keys into **one quiesce plan**, so the parent is
interrupted once, not once per entry.

```mermaid
sequenceDiagram
    participant C as client (CLI / MCP)
    participant E as engine (daemon)
    participant P as parent services
    participant FS as data/fs backend
    participant G as git
    C->>E: fork(parent, name, worktree mode)
    E->>E: check max_envs / max_forks; allocate child id, slug, new port block
    E->>P: pre_fork hooks
    E->>E: build quiesce plan over all [data.*]
    alt atomic backend (ZFS, btrfs subvolume)
        E->>P: CHECKPOINT / BGSAVE
        E->>FS: snapshot env root, clone for child
    else per-file backend (APFS clonefile, reflink, copy)
        E->>P: CHECKPOINT / BGSAVE
        E->>P: freeze all owning services (SIGSTOP -pgid / docker pause)
        E->>FS: sync; clone every entry
        E->>P: thaw (SIGCONT / docker unpause); record pause_ms
    end
    E->>G: fork worktree (clone: CoW copy + gitdir repair + branch; shared: none)
    E->>E: child record (parent = P); post_fork hooks
    E->>E: start infra, provision hooks (inputs unchanged → no-op), start app, ready hooks
    E->>E: write child .spwn/env + AGENT.md
    E-->>C: {id, slug, worktree, ports, urls, pause_ms, job_id}
```

Per strategy:

- **`snapshot`** (ZFS dataset or btrfs subvolume per env root): `CHECKPOINT` for Postgres, `BGSAVE` for Redis,
  then one filesystem snapshot of the env's root and one clone for the child. Nothing stops; the snapshot is a
  crash-consistent point in time, which both engines recover from by design.
- **`clone`** (APFS `clonefile(2)`, XFS and btrfs `FICLONE`), and **`copy`**: the default quiesce is **`pause`**.
  After the checkpoint, every owning service is frozen *together* (`SIGSTOP` to the whole process group, since the
  postmaster, checkpointer and walwriter are separate processes; `docker pause` for containers), the host runs
  `sync(2)` (or `docker exec <c> sync`), each entry is cloned, and the services are thawed. With `fsync = on`
  every committed transaction is already in WAL on disk, so the clone is exactly a `kill -9` image. The child's
  `postmaster.pid` is removed before it starts. `stop` (graceful stop, clone, start) remains an explicit option
  for engines that are not crash-safe. The pause is measured and returned as `pause_ms`; the benchmark publishes
  it (NFR: "on APFS, measure and publish the pause").
- **`empty`**, **`shared`** as the spec describes.

The worktree forks per `fork.worktree`:

- **`clone`** (P0, default): CoW copy of the whole worktree directory (tracked, untracked and ignored files) to a
  sibling path, rewrite the `.git` gitdir pointer, `git worktree repair`, check out branch `spwn/<slug>` at the
  parent's HEAD with the parent's working-tree changes already in place. `create` hooks are not re-run.
- **`shared`** (P0): same path; only runtime state forks; child state under `.spwn/forks/<slug>/`. This is the
  "try the destructive migration on a copy of the data" move the spec's `agent.notes` recommends.
- **`branch`** (P1, R19): `git worktree add` at the parent's HEAD plus the uncommitted diff applied as a patch.

## 5. Drivers

`internal/drivers.Driver` is the one interface the engine consumes for a service:

```go
type Driver interface {
    Start(ctx context.Context, svc Service) (Handle, error)
    Stop(ctx context.Context, h Handle, opts StopOptions) error   // stop_signal, stop_timeout, then SIGKILL
    Pause(ctx context.Context, h Handle) error                      // SIGSTOP -pgid / docker pause
    Resume(ctx context.Context, h Handle) error
    Status(ctx context.Context, h Handle) (Status, error)
    Exec(ctx context.Context, h Handle, argv []string) (ExecResult, error)
}
```

| Driver | Inferred from | Mechanism |
| --- | --- | --- |
| `process` | `run` | `osproc.Spawn`: `sh -c` (or `shell`), `Setpgid`, caller's env + spwn vars, logs to `.spwn/logs`. |
| `container` | `image` | `docker run -d --label spwn.env=<id> --label spwn.service=<name> -p 127.0.0.1:<host>:<container> -v <data path>:<mount> …` through the `Runtime` wrapper. |
| `compose` | a Compose file in `include` | `compose` package loads the project with compose-go v2, writes `.spwn/compose.override.yml` (host ports remapped into the block, named volumes backed by a `volumes.*` entry swapped for bind mounts of the volume's path), then `docker compose -p <project> -f … -f .spwn/compose.override.yml up -d <services>`. The user's files are never edited (PRD 010). |
| `external` | `url` | Nothing is started; the URL is templated. |

Containers go through the `docker` CLI (`drivers.Runtime`), not the Engine API client: the CLI is required for
Compose anyway, it works unchanged with Podman's docker compatibility, and it keeps the module's dependency tree
small. `Runtime` is an interface so an API client can replace it later, and so tests can assert argv against
golden files. Every container carries `spwn.env` and `spwn.service` labels; `doctor` reconciles by label.

Readiness (`internal/probe`): `http`, `tcp`, `cmd`, `log`, with the spec's defaults (`timeout = 60s`,
`interval = 500ms`). All given checks must pass.

## 6. Data layer

`internal/data` owns `volumes.*`: materializing a volume from its `source` (`empty` or `snapshot:<name>`), forking
it (§4), resetting it to its base, and building golden snapshots. Filesystem mechanics sit behind one interface:

```go
// data/fs
type Backend interface {
    Detect(ctx context.Context, path string) (Info, error) // filesystem, CoW support, atomic snapshots
    CreateRoot(ctx context.Context, path string) error     // dataset / subvolume / mkdir
    Snapshot(ctx context.Context, root, name string) (SnapshotRef, error)
    CloneFrom(ctx context.Context, snap SnapshotRef, dst string) error
    Destroy(ctx context.Context, path string) error
    Atomic() bool
}
```

| Backend | Where | Snapshot | Clone | Privileges |
| --- | --- | --- | --- | --- |
| `zfs` | ZFS dataset per env under `<pool>/spwn/envs/<id>` | `zfs snapshot` | `zfs clone` | Delegated with `zfs allow`; spwn never runs `sudo`, `doctor` prints the one-time setup |
| `btrfs` | Subvolume per env | `btrfs subvolume snapshot -r` | `btrfs subvolume snapshot` | Subvolume owned by the user |
| `apfs` | macOS | none (per-file) | `clonefile(2)` on the directory via `golang.org/x/sys/unix` | none |
| `reflink` | XFS, btrfs files, ext4 never | none | `FICLONE` ioctl per file | none |
| `copy` | anything | none | recursive copy with a warning | none |

`auto` picks `snapshot` where `Atomic()` is true, `clone` where the pair of paths supports CoW, else `copy`.
Detection is per *pair* of paths, not per machine (CoW across volumes does not exist).

**Golden snapshots** (R7) are built in a throwaway env: materialize from `from`, start the listed services, run
`provision` hooks and `steps`, quiesce, snapshot into `snapshots/<project>/<name>@<hash>`. The hash covers the
`inputs` globs, the entry definitions and the `from` snapshot id. `up` with `source = "snapshot:<name>"` clones
the current hash; when inputs changed it rebuilds first (`stale = "rebuild"`) or starts from the old one with a
warning. `keep` old versions are retained. **Reset** stops the owning services, destroys the env's data, clones the
base snapshot (or `--to <id>`) again, restarts and runs `post_reset` hooks; ports, id and worktree are kept.

`data/pg` recognises a Postgres data directory inside a `dir` entry (it never needs to be told), so a fork can
`CHECKPOINT` first and remove `postmaster.pid` from the clone. There is no database-specific entry kind (§10,
decision 18).

## 7. Agent surface

`spwn mcp` serves the spec's tools (`env_status`, `env_logs`, `env_exec`, `env_reset`, `env_snapshot`, `env_fork`;
`env_destroy` off by default; `env_lock` and `env_unlock` when `limits.active ≥ 1`, PRD 013) over stdio (MCP's
JSON-RPC framing; decision 21 for why not the SDK yet), and forwards to the daemon as a client. `env_exec` and
`env_destroy` are specified but not built: `mcp.Served` leaves them out of `tools/list`, and the engine renders
AGENT.md's Tools line from the same function, so the two never disagree (decision 26).
It resolves its env in this order: `SPWN_ENV_ID` in its environment → `.spwn/env` in its cwd → the MCP client's
`roots/list` → the only env registered for this repo → otherwise every tool returns an error that says how to
scope it. It refuses any env that is not its own or a descendant of its own. Secret *values* never cross the MCP
boundary; `env_status` reports names and whether they resolved.

`internal/agentctx` writes `.spwn/env` (dotenv or JSON) and `.spwn/AGENT.md` at `ready`: URLs, ports, data URLs,
the verbs, the repo's `agent.notes`, and explicit guidance on when to `env_fork` (before a destructive change)
and `env_reset` (after breaking state). Files listed in `include_in` get an `@.spwn/AGENT.md` import line.
`AGENT.md` matters as much as the tools: agents read files they are pointed at more reliably than they discover
tools.

## 8. Host integration

### 8.1 Claude Code (R11)

From the current Claude Code hooks, worktrees and MCP documentation:

- `WorktreeCreate` **replaces** Claude Code's own worktree creation. Its stdin is `{session_id, cwd, name, …}`
  (no branch, no target path); the hook must print the worktree directory as the last line of stdout; matchers
  are not supported; the default timeout is 600 s; the directory must not be created inside another repository's
  tree. `spwn install` therefore registers `spwn worktree create`, which runs `git worktree add` under
  `worktree_root` (default `$XDG_STATE_HOME/spwn/worktrees/<project>/<name>`), runs `spwn up`, and prints the path.
- `WorktreeRemove` receives `{worktree_path}`; exit 0 means "removed" and nothing else is read, so the hook must
  delete the directory itself: `spwn worktree remove` = `spwn down` + `git worktree remove`. Neither worktree hook
  is registered until these two verbs exist (decision 21).
- `SessionStart` (matcher `startup|resume`) runs `spwn up --no-wait --json` as well. It is idempotent, so resumed
  sessions bring idle envs back and worktrees created without the hook still get an env; `--no-wait` (also on
  `spwn worktree create`) parks the env when another session holds the env lock, so the session starts at once
  (PRD 013 FR-8). `SessionEnd` has a 1.5 s budget and runs `spwn unlock --json --detach`, which returns as soon as
  the daemon has the job and never starts a daemon (PRD 013 FR-15).
- `.mcp.json` gets `{"spwn": {"command": "spwn", "args": ["mcp"]}}`. `CLAUDE_PROJECT_DIR` is the **main**
  checkout even in a worktree session, and the stdio server's cwd there is undocumented, which is why `spwn mcp`
  resolves its env the way §7 describes.

**Open until milestone 6:** verify the hook process cwd, the MCP server cwd and the SessionStart/WorktreeCreate
ordering with a probe hook (`claude --worktree probe`) before freezing `install`.

### 8.2 Herdr (R12), Cursor (R22), benchmark (R15)

The Herdr plugin and the benchmark harness are separate public repositories. What this module owns is the JSON
contract they consume: `spwn list --json`, `spwn status --json`, `spwn up --json` and the job stream. The
`testdata/bench-world/` fixture (Postgres, Redis, an nginx container standing in for the API and owning the uploads
volume, and a pgbench load generator, every service an image) is shared by the benchmark and the integration tests
so both measure the same world.

## 9. Packages

All application code is under `internal/`; `pkg/` stays empty until something must be importable.

| Package | Responsibility | Key exports | Must never |
| --- | --- | --- | --- |
| `paths` | XDG dirs, `data_root`, `worktree_root`, socket path | `Dirs` | read the repo |
| `config` | Load the spwn bases `include` lists (`spwn*.yaml`) → `spwn.yaml` → `spwn.local.yaml`, each parsed with yaml.v4 into its node tree; raw-map merge (mappings merge, lists append, `false` disables) carrying a `keypath → {file, line, col}` side table taken from each node's line and column; strict typed decode of the Compose-shaped schema (PRD 014) with profile selection; cross-reference, start-graph and template validation reporting the file, line and column of the layer that set the value; any other `.yaml`/`.yml` in `include` is a Compose file (PRD 010), a `.toml` entry is an error | `Spec`, `Load`, `Diagnostic`, `StartGraph` | do I/O beyond reading the config files |
| `template` | `{{ ns.key }}` rendering and static validation; dotted lookup only, no logic (not `text/template`) | `Context`, `Render`, `Validate` | reach runtime without `Validate` having passed |
| `registry` | Env records, worktree index, singleton lock, env lock records, atomic writes | `Store`, `Env`, `State`, `Lock` | be written outside the daemon or `doctor --fix` |
| `ports` | Block allocation: `hash(id) mod blocks`, bind probe, offsets, `<NAME>_PORT` export | `Allocator`, `Block` | hand out a block without a bind test |
| `osproc` | pgid spawn, freeze/thaw, pid + start-time identity, per-OS files | `Spawn`, `Identity`, `Freeze`, `Thaw` | signal a pid instead of a pgid |
| `probe` | `http`, `tcp`, `cmd`, `log` readiness checks | `Check`, `Wait` | — |
| `hooks` | Run hook arrays: environment, working_dir, `inputs` hashing, timeout, `on_fail`, `secrets`; an `Exec` function runs a `post_start` / `pre_stop` entry inside a container | `Runner` | log secret values |
| `drivers` + `drivers/{process,container,compose,external}` | `Driver` interface and implementations; `Runtime` = docker CLI wrapper with `spwn.*` labels | `Driver`, `Handle`, `Runtime` | publish on anything but 127.0.0.1 |
| `compose` | compose-go v2 loading, the view of a project `config` decodes Compose services from (services, published ports, mounts, health checks, profiles, named volumes); `.spwn/compose.override.yml` generation; pure | `Load`, `Project`, `Override` | edit the user's Compose files; import `config` |
| `data` + `data/fs/{zfs,btrfs,apfs,reflink,copy}` + `data/pg` | Materialize / fork / reset entries, quiesce planning, golden snapshots, backends, Postgres specifics | `Backend`, `Plan`, `Quiescer`, `SnapshotID` | copy across filesystems silently; run `sudo` |
| `worktree` | `clone` / `shared` / `branch` forks, gitdir repair, branch naming | `Forker` | touch the main checkout's branches |
| `engine` | Verbs and the state machine; the env lock (acquire, release, park, lease expiry, `LockTick`); `SecretSource` interface with the `env` provider (full `secrets` package is P1, R20) | `Engine`, `UpOptions`, `ForkResult`, `LockOptions` | write secrets to disk; write lock records outside the daemon |
| `api` | Wire types shared by `daemon` and `client` | `Request`, `JobEvent` | — |
| `job` | Job table, log ring, streaming | `Table`, `Job` | — |
| `daemon` | Socket server, lazy start, supervisor and adoption, reaper, proxy host | `Serve` | spawn with its own environment |
| `proxy` | `httputil.ReverseProxy`, `<route>.<slug>.<domain>` host parsing, route table | `Server` | bind beyond 127.0.0.1 |
| `client` | Client side of the socket API, auto-start of the daemon, job streaming | `Client` | — |
| `cli` | stdlib `flag` subcommands, `--json`, exit codes | `Run` | hold business logic |
| `mcp` | Spec tools over stdio (JSON-RPC 2.0, stdlib; decision 21); env scoping; holds the env lock's session stream | `Server` | act outside its env and descendants; return secret values |
| `agentctx` | `.spwn/env`, `.spwn/AGENT.md` (opens with the env lock rule when `active ≥ 1`), `include_in` import lines | `Write` | include secrets unless `env_file.secrets` lists them |
| `logtail` | Tail and grep `.spwn/logs` | `Tail` | — |
| `scaffold` | `spwn init`: draft `spwn.yaml` from a Compose file | `Draft` | overwrite an existing `spwn.yaml` |
| `install` | Claude Code hooks and `.mcp.json`, Herdr, Cursor; idempotent edits | `Install` | clobber unrelated settings |
| `doctor` | Invariant checker with structured findings (also the test oracle) and `--fix` | `Check`, `Fix` | fix without the registry lock |
| `telemetry` | Opt-in counters: `up`, fork, reset, MCP calls | `Sink` | send anything unless opted in |

### 9.1 Dependencies

| Module | Why it earns its place |
| --- | --- |
| `github.com/compose-spec/compose-go/v2` | Reads Compose files exactly as Docker does (R4, mandated). |
| `go.yaml.in/yaml/v4` | compose-go's own YAML parser, so no new module. `config` decodes `spwn.yaml` through its node tree, whose line and column per node give the file:line:col diagnostics (R1, PRD 017); `scaffold` reads service order and uninterpolated `environment` values with it, which compose-go's model does not keep (R13); and the test runtime reads the override's labels. |
| `github.com/modelcontextprotocol/go-sdk` | Allowed for the MCP stdio transport (R9) but not in `go.mod`: decision 21 keeps the transport on the standard library until the SDK earns its modules. |
| `golang.org/x/sys/unix` | `clonefile`, `FICLONE`, `flock`, `Setpgid`, process start time. |

Everything else is the standard library. ULIDs are hand-rolled (26 characters, Crockford base32). Containers use
the `docker` CLI rather than an SDK (§5).

### 9.2 Traceability

| Requirement | Packages |
| --- | --- |
| R1 `spwn.yaml` parser, `spwn check` | `config`, `template`, `cli` |
| R2 port blocks, env vars, registry | `ports`, `registry`, `agentctx` |
| R3 process driver, start order (`depends_on`, provision hooks), readiness | `drivers/process`, `osproc`, `probe`, `engine` |
| R4 Compose override driver | `compose`, `drivers/compose` |
| R5 data entries: directories | `data`, `data/fs`, `data/pg` |
| R6 atomic world fork | `engine` (fork), `data`, `worktree`, `osproc` |
| R7 golden snapshots, reset | `data` |
| R8 hooks with `inputs` skipping | `hooks` |
| R9 env-scoped MCP | `mcp`, `client`, `job` |
| R10 `.spwn/AGENT.md`, `.spwn/env` | `agentctx` |
| R11 Claude Code install | `install`, `cli` (`worktree create/remove`) |
| R12 Herdr plugin | JSON contract in `cli`/`api`; plugin lives in its own repo |
| R13 `spwn init` from Compose | `scaffold`, `compose` |
| R14 preview: port map and `*.localhost` URL | `proxy`, `daemon` |
| R15 benchmark harness | `testdata/bench-world`; harness in its own repo |
| R16 container driver | `drivers/container` |
| NFR idempotent `up`, `doctor` reconciliation | `engine`, `doctor`, `registry` |
| NFR secrets never on disk or over MCP | `engine.SecretSource`, `hooks`, `agentctx`, `mcp` |

## 10. Decisions

Recorded here and in the spec's "Decisions" section.

1. **Daemon owns the engine.** See §1. Alternative rejected: a daemonless design with detached services, which
   cannot honour `restart`, `idle`, `ttl` or the proxy.
2. **Proxy default port 8642.** `spwn proxy install` for port 80 is P1.
3. **`proxy.<route>.url` is browser-only.** Chromium and Firefox resolve `*.localhost` themselves; the macOS
   resolver, Go, Node, Python and curl do not. Code uses `http://127.0.0.1:{{ ports.<name> }}`; `doctor` tests
   resolution.
4. **Quiesce `pause` is the default on per-file backends.** Added to the spec's `quiesce` enum; `stop` stays
   explicit. Proven by the consistency test in §12.
5. **One env per worktree, with shared-worktree children** under `.spwn/forks/<slug>/`.
6. **Worktree fork modes:** `clone` and `shared` in P0, `branch` in P1. Clones are siblings of the parent.
7. **No `sudo`, ever.** `doctor` prints the one-time ZFS/btrfs setup.
8. **Postgres per env (`kind = "dir"`)** is the only Postgres path; the `pg-database` entry was dropped (decision 18).
9. **Containers by default for stateful services** (§0, 2026-11-08). This reverses an earlier decision that
   steered macOS users to a host-process Postgres for speed. Data entries of container services are bind mounts of
   the env's data root, so they stay on the host filesystem and fork by clone; the cost of Docker Desktop's file
   sharing is measured, not avoided. Named volumes inside the runtime's VM still cannot be forked.
10. **Container driver in P0** (user decision, 2026-11-08).
11. **`docker` CLI, not the Engine API** (§5). **go-toml/v2** for positions (superseded by 28). **Hand-rolled ULIDs.**
12. **Herdr plugin and benchmark harness are separate repos** consuming the JSON contract.
13. **Records are updated read-modify-write under the registry lock** (milestone 2). Several processes write one
    record (an attached owner, a fork linking a child, a reset taking over), so none may write a stale whole copy.
14. **Provision hashes live in the data root and hash the command as written** (PRD 003), so they stay valid in
    forks, snapshots and resets.
15. **`reset` takes over from an attached owner** until the daemon exists (PRD 004); `quiesce = "stop"` waits for
    the daemon (PRD 005).
16. **Milestones reordered** (2026-11-08): the container driver moves ahead of the daemon, because the images-only
    benchmark and the Postgres consistency test need it (§0).
17. **The daemon re-executes in place** (2026-11-08, PRD 007): a version mismatch makes the daemon `exec(2)` the
    client's binary, so it keeps its pid. On start, a daemon therefore adopts every env it owns on record but does
    not supervise in memory, as well as envs whose owner is dead. `up` of an env it already supervises returns the
    running env unchanged. `spwn doctor` checks in the CLI with no daemon; `doctor --fix` runs as a daemon job.
18. **No database-specific entries** (2026-11-10, user): spwn assumes nothing about the user's infrastructure, not
    even that they run Postgres. The config lists images or a Compose file, and spwn provisions those services for
    each worktree; their data is forked as directories. `kind = "pg-database"`, the `template` fork strategy and
    PRD 012 are dropped.
19. **Resource bounds** (2026-11-10, after a resource review; user): every env and fork is a full set of its
    services, so the bounds are what keep many agent sessions affordable. `max_envs` and `max_forks` are enforced in
    P0 (R21's reaper stays P1); full copies on filesystems without copy-on-write are announced with their size; env
    networks take /24s from spwn's `network_pool` instead of Docker's ~30 default networks; service, hook, daemon and
    container logs are capped; and the daemon's route refresh reads the registry only when it changed.
20. **The env lock parks, it does not freeze** (2026-11-11, PRD 013, user-approved): `[limits] active` caps the
    running envs of a repo (default 0, no cap); the rest are parked, `stopped` with data, ports, worktree and URL
    kept, because only stopping services gives memory back (`docker pause` and `SIGSTOP` keep it). The lock is a
    per-repo record in the registry that only the daemon writes; a release parks the holder first and then writes
    the hand-off once, so a crash leaves at most a free slot, which the daemon's one-second tick grants. CLI locks
    are leases of `lock_idle` (default 30m) renewed by any activity; MCP locks last as long as the server's
    session stream (`POST /v1/sessions`), and a restarted daemon keeps a session while its process lives. Waiters
    are streamed jobs on their own job key; resumes run as jobs on the env, with the waiting caller's environment
    for secrets. A fork by a holder shares its slot (bounded by `max_forks`). `up --foreground` ignores the lock.
21. **`spwn mcp` speaks MCP's stdio framing with the standard library** (2026-11-11, PRD 013): newline-delimited
    JSON-RPC 2.0 with `initialize`, `ping`, `tools/list` and `tools/call`. The official Go SDK (§7, §9.1) was not
    vendored and brings modules not reviewed here; the transport is one file and can be swapped for the SDK
    without touching the tools. `spwn install` registers the SessionStart and SessionEnd hooks and `.mcp.json` now,
    and the worktree hooks only once `spwn worktree create` exists (R11), because `WorktreeCreate` replaces Claude
    Code's own worktree creation.
22. **`spwn.toml` is Compose-shaped** (2026-11-12, user). Anything a service uses is declared on the service
    (ports, `volumes` mounts, `environment`, `secrets`, `profiles`, `post_start`/`pre_stop`); top-level tables are
    only shared or env-wide things (`volumes`, `secrets`, host `hooks`, `env_file`, `snapshots`, `proxy`, `fork`,
    `agent`, `limits`). `stage` is replaced by `depends_on` plus one default: services no `provision` hook depends
    on start after provisioning. Containers get only their declared environment; host processes also get the env
    file. Mapping and alternatives: `product_requirements/spec/proposal-compose-shape.md`. PRD 014 migrated the
    parser, engine, fixtures and the earlier PRDs (2026-11-12); the internal `Spec` keeps flat `Ports` and `Volumes`
    with an owning service, so the engine and drivers changed little. Files in the earlier shape fail `spwn check`
    with a diagnostic naming each old key's replacement.
23. **`spwn init` reads the Compose files twice: once through compose-go, once as YAML** (2026-11-11, PRD 011).
    compose-go's project model is what `docker compose` sees (interpolation, `extends`, overrides) and is the only
    source for images, ports and volumes, but it stores services in a map and resolves `${…}` before anything can
    tell a literal credential from an interpolated one. `scaffold` therefore also walks each file with
    `go.yaml.in/yaml/v4` for the order of `services:` and the raw `environment` values. `POSTGRES_PASSWORD` is copied
    into `url` only when the file states it literally; env_file, `.env` and the environment are never copied. The
    draft is validated with `config.LoadBytes`, the same parser as `spwn check`, before it is written; an invalid
    draft is reported as a bug and nothing is written. Discovery looks in the worktree root only.
24. **A Compose service is a container service with a different starter** (2026-11-11, PRD 010). `drivers/compose`
    runs `docker compose -p <project> --project-directory <worktree> -f <files…> -f .spwn/compose.override.yml up -d
    --no-deps <svc>` and then hands the container it finds (by Compose's own labels) to `drivers/container` for
    everything else: stop (which removes it), pause, unpause, exec, wait, logs, state. The engine therefore keeps one
    code path for readiness, `post_start`/`pre_stop`, checkpoints, fork pause, supervision and doctor, keyed on the
    recorded container id; only `driverFor` and `buildService` know the difference. The override is a pure function
    in `internal/compose` (`Load`, `Override`), golden-tested without Docker and checked by loading fixture plus
    override through compose-go, so what spwn writes is what `docker compose` would merge. Because Compose also
    creates networks and volumes, the `spwn.env` label goes on those through the override, `RemoveEnv` sweeps all
    three kinds by label, and doctor gains a `volume` finding. Secret values reach the compose CLI only through its
    process environment: the override lists such variables by name, which Compose resolves from that environment.
25. **Compose services enter the spec from `config.Load`** (2026-11-27, PRD 010 ported to the Compose-shaped
    schema). A `.yml`/`.yaml` entry in `include` is loaded through `internal/compose` while the TOML layers merge,
    with every Compose profile enabled, and the project's services are decoded with the rest of the file: by their
    Compose names, with `Driver` compose, their published ports named automatically (`<service>`, then
    `<service>-<port>`; the table's `ports` array renames them), the Compose `depends_on`, `profiles` and
    `healthcheck` carried over, and `[volumes.<name>]` owners taken from the one Compose service that mounts the
    volume. `internal/compose` therefore no longer imports `config`; the branch's `compose.Validate` became
    decoder diagnostics, so `spwn check`, the engine and `spwn init` read one spec and every mismatch has a
    `spwn.toml` file:line. The engine passes the env's profile selection to `docker compose` as `--profile`, since
    Compose would otherwise refuse to start a gated service.
26. **The MCP server serves what is built, and AGENT.md lists what the server serves** (2026-11-27, PRD 015). `fork`,
    `reset` and `snapshot` were already daemon jobs and `engine.Logs` already served `spwn logs`, so `env_fork`,
    `env_reset`, `env_snapshot` and `env_logs` are thin wiring in `internal/mcp` (results pass through the daemon's
    JSON; `env_fork` takes `wait = false` per §1.1). `env_exec` has no engine verb and no definition for a
    host-process service, so it is deferred to its own PRD and neither listed nor named. The engine calls
    `mcp.Served(spec)` for AGENT.md instead of keeping its own filter, which is what let the file advertise tools
    the server did not answer. `internal/mcp`'s server tests became an external test package so the engine can
    import `mcp` without a test-only cycle.
27. **The env file is derived state with a marker** (2026-11-27, PRD 016). `.spwn/env` holds exactly the variables
    a host process receives from spwn plus `[env_file].environment` and the secrets `[env_file].secrets` lists, so
    `source .spwn/env` reproduces a service's view; the caller's environment and `SPWN_CONTEXT` stay out. The file
    opens with a marker and spwn refuses to replace a file without one rather than merge into a user's `.env.local`,
    the same rule as for Compose files and `.gitignore`. With secrets listed, `up` runs `git check-ignore` on the
    path and fails when git would track it. The written path is recorded on the env so `down` and `status` find it
    without the spec, and the file is rewritten at every `ready` and removed at `down`, so `doctor` has nothing to
    reconcile.
28. **YAML file format** (2026-11-27, user, PRD 017). `spwn.yaml` replaces `spwn.toml`, `spwn.local.yaml` replaces
    `spwn.local.toml`, user config is `config.yaml`; schema unchanged. go-toml leaves the module; positions come from
    yaml.v4 nodes. In `include`, `spwn*.yaml` is a spwn base, any other YAML a Compose file, `.toml` an error.
    Values that start with `{{`, or hold `{{` inside flow-style `{ }`/`[ ]`, are quoted; in block style `{{` may
    stay bare.

## 11. Build order (P0)

Seven milestones. Milestones 1 and 2 are done on macOS; the order after them changed on 2026-11-08 (§10, 16).

| # | Milestone | Packages | Requirements |
| --- | --- | --- | --- |
| 1 | **Foundation** (done). Parse and validate, allocate ports, run processes and hooks, `up`/`down`/`status`/`logs`. With no daemon yet, `up` runs attached and supervises its services. Feature PRDs [001](../product_requirements/features/001-spwn-toml-parser.md), [002](../product_requirements/features/002-foreground-env-lifecycle.md) | `paths`, `config`, `template`, `registry`, `ports`, `osproc`, `drivers/process`, `probe`, `hooks`, `engine`, `cli` | R1, R2, R3, R8 |
| 2 | **Fork and data** (done; only the ZFS contract test awaits a Linux machine with ZFS). `dir` entries, copy-on-write backends, golden snapshots, save, reset, world fork. Feature PRDs [003](../product_requirements/features/003-data-entries.md), [004](../product_requirements/features/004-golden-snapshots-and-reset.md), [005](../product_requirements/features/005-world-fork.md) | `data`, `data/fs`, `data/pg`, `worktree`, `engine` | R5, R6, R7 |
| 3 | **Container driver** (done). `image` services, data entries as bind mounts, fork pause through `docker pause`, readiness, checkpoints and `in` hooks inside containers; the bench world and the Postgres test move to images; the containerized test runner. Feature PRD [006](../product_requirements/features/006-container-driver.md) | `drivers/container`, `drivers` (`Runtime`), `engine`, `data/pg`, `testdata/ci` | R16 |
| 4 | **Daemon** (done). Socket API, jobs, supervisor with adoption, proxy; `up` detaches, `--foreground` keeps today's behaviour; `doctor`. (The idle/TTL reaper is R21, P1.) Feature PRDs [007](../product_requirements/features/007-daemon.md), [008](../product_requirements/features/008-preview-proxy.md), [009](../product_requirements/features/009-doctor.md) | `api`, `job`, `daemon`, `proxy`, `client`, `doctor` | R14, NFR reliability |
| 5 | **Compose and adoption** (in progress: built and verified against Docker on the earlier schema on 2026-11-11, ported to the Compose-shaped schema on 2026-11-27; the Docker runs are to be repeated). Compose override driver, `spwn init`. Feature PRDs [010](../product_requirements/features/010-compose-driver.md), [011](../product_requirements/features/011-spwn-init.md) | `compose`, `drivers/compose`, `scaffold` | R4, R13 |
| 6 | **Agent surface** (done for R9 and R10: the tools `env_status`, `env_logs`, `env_reset`, `env_snapshot`, `env_fork` and AGENT.md are served, PRD 013 and [015](../product_requirements/features/015-mcp-env-tools.md); `.spwn/env` is written at `ready`, [016](../product_requirements/features/016-env-file.md). `env_exec` and `env_destroy` await their own PRD; the §8.1 probe of hook and MCP cwd is still open). MCP server, context files, `env_fork` over jobs | `mcp`, `agentctx`, `logtail` | R9, R10 |
| 7 | **Distribution and proof.** Claude Code install, Herdr contract, telemetry, ZFS/btrfs on a Linux box, benchmark publish | `install`, `telemetry` | R11, R12, R15 |

## 12. Testing

- **The engine is pure orchestration.** Unit tests inject a scripted `Spawner` (records argv, scripts exit codes
  and readiness), the `copy` backend over `t.TempDir()` (it is also the production fallback, so it is always
  exercised), and a `Runtime` fake that asserts docker argv against golden files in `testdata/`. Compose override
  generation is golden-YAML tested against fixture Compose files with no Docker.
- **Teardown gets a failure-injection table.** One table-driven test runs `up`, `fork`, `reset` and `down` with
  the fakes failing at step N for every N, then runs `down` and `doctor --check`, and asserts the invariants: no
  registered port without an env, no data dir or worktree without a registry record, no live pgid, no
  `spwn.env`-labelled container in the fake runtime. `doctor --check` returns structured findings, so it doubles
  as the oracle.
- **Real processes without tags.** `TestMain` re-exec helpers (`SPWN_TEST_HELPER`) stand in for services: they
  listen, log, ignore `SIGTERM` (exercises `stop_timeout` → `SIGKILL`) and spawn a grandchild (exercises pgid
  kill, the `go run` case). The daemon crash test runs the daemon as a subprocess, `kill -9`s it, restarts it and
  asserts adoption and intact logs.
- **Test runner image** (`testdata/ci/`): integration tests that need Postgres, Redis or btrfs run inside one
  container built from official images (`postgres:18` with Go copied from `golang`), with the repo mounted. Nothing
  is installed on the developer's host (§0). Darwin-only behaviour (APFS) is still tested natively.
- **Build tags** for real infrastructure, per CLAUDE.md: `integration_docker`, `integration_zfs` (file-backed pool
  in a privileged Linux CI job), `integration_btrfs` (loop device), `integration_pg` (needs `initdb`). APFS tests
  run untagged on darwin and skip when `statfs` reports a non-APFS temp dir. Docker tests label everything
  `spwn.test=1` and `TestMain` removes it.
- **Failpoints for crash tests** (PRD 009): the end-to-end tests build the binary with `-tags spwn_failpoints`.
  Only then does the engine honour a caller's `SPWN_FAILPOINT=<point>` (`fork-worktree`, `fork-paused`,
  `save-paused`): it creates `SPWN_FAILPOINT_FILE` and blocks, so a test can `kill -9` the daemon at that exact step.
  Release builds compile the failpoints to nothing.
- **The consistency proof** (`integration_pg`): a continuous writer runs against the parent; a fork with
  checkpoint + pause + clone is taken; the child starts, recovers, passes `amcheck`, and its rows are a prefix of
  the parent's. All tests run under `-race`.

## 13. Non-goals restated for implementers

spwn does not run or supervise agents, manage sessions, host cloud sandboxes, run inside a VM or Docker-in-Docker,
edit a user's Compose files, write secrets to disk, return secrets over MCP, bind anything beyond 127.0.0.1, make a
network call the user did not configure, or escalate privileges. When a feature seems to need one of these, stop
and raise it in the feature PRD's open questions.
