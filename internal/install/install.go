package install

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Host is an agent host spwn can integrate with.
type Host string

// Supported hosts.
const (
	HostClaudeCode Host = "claude-code"
	HostHerdr      Host = "herdr"
	HostCursor     Host = "cursor"
)

// Options configures Install.
type Options struct {
	Host       Host
	ProjectDir string
	// DryRun prints the planned edits and writes nothing.
	DryRun bool
}

// Change describes one edit Install made or would make.
type Change struct {
	File    string
	Summary string
}

// Install configures the host for the project and returns the changes.
func Install(ctx context.Context, opts Options) ([]Change, error) {
	return nil, spwnerr.NotImplemented("install")
}
