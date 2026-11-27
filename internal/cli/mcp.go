package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/client"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/engine"
	"github.com/spwn-gg/envs/internal/mcp"
	"github.com/spwn-gg/envs/internal/osproc"
)

// runMCP is `spwn mcp`: the env-scoped MCP server on stdio (R9; PRD 013 for env_lock and env_unlock). It resolves
// its env from SPWN_ENV_ID, else the worktree it starts in, and reaches the daemon (starting one) only when a tool
// needs it. Closing stdin ends the session, which releases the env lock it held.
func runMCP(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	return runMCPOn(ctx, args, os.Stdin, stdout, stderr)
}

func runMCPOn(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	asJSON := false
	fs := newFlags("mcp")
	destroy := fs.Bool("enable-destroy", false, "expose env_destroy")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn mcp [--enable-destroy]"); !ok {
		return code
	}
	c, err := newEnvCtx(io.Discard, stderr, false)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	opts := mcp.Options{EnableDestroy: *destroy, Version: api.BinaryVersion()}
	id := os.Getenv("SPWN_ENV_ID")
	target := engine.Target{ID: id}
	if id == "" {
		target = engine.Target{Worktree: c.worktree(ctx)}
	}
	if st, err := c.engine.Status(ctx, target.ID, target.Worktree, nil); err == nil {
		opts.EnvID = st.ID
		if spec := c.optionalSpec(ctx); spec != nil {
			opts.Spec = spec
		}
		// Fork, reset and snapshot jobs load the env's own spwn.toml, as `spwn fork` passes it (PRD 015).
		if p, err := config.Find(ctx, st.Worktree); err == nil {
			opts.SpecPath = p
		}
	} else {
		opts.Unscoped = err.Error()
		opts.Spec = c.optionalSpec(ctx)
	}
	opts.Status = func(ctx context.Context, envID string) (json.RawMessage, error) {
		st, err := c.engine.Status(ctx, envID, "", opts.Spec)
		if err != nil {
			return nil, err
		}
		return json.Marshal(st)
	}
	opts.Logs = func(ctx context.Context, envID string, in mcp.LogsInput, w io.Writer) error {
		var services []string
		if in.Service != "" {
			services = []string{in.Service}
		}
		return c.engine.Logs(ctx, engine.LogsOptions{ID: envID, Services: services, Lines: in.Lines, Grep: in.Grep}, w)
	}
	var cl *client.Client
	var clMu sync.Mutex
	opts.Daemon = mcp.ClientDaemon{Get: func(ctx context.Context) (*client.Client, error) {
		clMu.Lock()
		defer clMu.Unlock()
		if cl != nil {
			return cl, nil
		}
		var err error
		cl, err = c.daemonClient(ctx)
		return cl, err
	}}
	opts.Session = api.Session{ID: newSessionID(), PID: os.Getpid()}
	if t, err := osproc.StartTimeOf(os.Getpid()); err == nil {
		opts.Session.StartTime = t
	}
	if err := mcp.New(opts).Serve(ctx, stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "spwn mcp: %v\n", err)
		return ExitError
	}
	return ExitOK
}

func newSessionID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
