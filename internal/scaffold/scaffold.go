package scaffold

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Options configures Draft.
type Options struct {
	// ProjectDir is the repository root.
	ProjectDir string
	// ComposeFiles are the Compose files to read; empty uses docker compose's
	// default discovery.
	ComposeFiles []string
	// GOOS steers platform-specific advice; defaults to runtime.GOOS.
	GOOS string
}

// Draft returns a proposed spwn.toml as bytes.
func Draft(ctx context.Context, opts Options) ([]byte, error) {
	return nil, spwnerr.NotImplemented("init")
}
