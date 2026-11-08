// Command spwn is the single spwn binary. The first argument selects the role:
// the thin CLI that hosts call, the stdio MCP server an agent calls, or the
// per-user daemon that owns the engine, registry and proxy. All three share
// the packages under internal/; main only wires signals to a context and
// hands off to cli.Run.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spwn-gg/envs/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
