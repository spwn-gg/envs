package mcp

import (
	"context"
	"io"

	"github.com/spwn-gg/envs/internal/client"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Tool names the server registers.
const (
	ToolEnvStatus   = "env_status"
	ToolEnvLogs     = "env_logs"
	ToolEnvExec     = "env_exec"
	ToolEnvReset    = "env_reset"
	ToolEnvSnapshot = "env_snapshot"
	ToolEnvFork     = "env_fork"
	ToolEnvDestroy  = "env_destroy"
)

// Options configures a Server.
type Options struct {
	// EnvID is the env the session is scoped to, after resolution.
	EnvID string
	// EnableDestroy turns on env_destroy, which is off by default.
	EnableDestroy bool
	Client        *client.Client
}

// Server is one agent session's MCP server.
type Server struct {
	opts Options
}

// New returns a Server.
func New(opts Options) *Server {
	return &Server{opts: opts}
}

// Serve runs the stdio transport on in and out until ctx is done or in
// closes.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	return spwnerr.NotImplemented("mcp")
}
