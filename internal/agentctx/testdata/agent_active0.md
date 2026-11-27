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
