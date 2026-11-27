## Before you use this env: take the lock

This repo runs at most one env at a time on this machine ([limits] active = 1). Other envs are parked: their
services are stopped, their data, ports and URLs kept.

- Call `env_lock` before you use the env (run tests, call its URLs, query its databases). It returns when
  the env is running, with its ports and URLs. If another session holds the lock, expect to wait: the call blocks
  until the slot is yours, or returns your place in the queue with `wait = false`.
- Call `env_unlock` when your task is done, so the next session gets the slot. Your env is parked, not
  destroyed: `env_lock` brings it back as you left it.
- `env_status` tells you whether you hold the lock. If a call fails saying you lost the lock (you were idle
  too long, or a human released it), call `env_lock` again.
- Forks you make while holding the lock share your slot.

# spwn env k7mq

This worktree runs in its own spwn env `k7mq` (id `01JF0000000000000000000000`, project `orders`), forked from `abcd`. Its services, volumes, ports and URLs are yours alone; other worktrees have their own.

## Ports

Code reaches services on 127.0.0.1; preview URLs are for browsers.

| Port | Address | Preview URL |
| --- | --- | --- |
| pg | 127.0.0.1:41001 |  |
| web | 127.0.0.1:41000 | http://web.k7mq.localhost:8642 |

The same ports and URLs, with the variables `[env_file]` adds, are in `.spwn/env` (dotenv): `source` it, or point your framework at it.

## Volumes

- pgdata: `postgres://postgres@127.0.0.1:41001/orders`

## Tools

The `spwn` MCP server acts on this env and its forks only: `env_fork`, `env_lock`, `env_logs`, `env_reset`, `env_snapshot`, `env_status`, `env_unlock`.

## When to fork or reset

- Before a destructive change (a migration, a bulk delete, a risky script), fork the env (`env_fork` or
  `spwn fork`) and try it on the copy.
- After you broke the env's state, reset it (`env_reset` or `spwn reset`): its volumes return to their
  base snapshot.
- `spwn status` and `spwn logs` show what runs and why it failed.

## Notes

Run `make test-int` against this env.
