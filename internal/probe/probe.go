package probe

import (
	"context"
	"time"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Kind selects how a Check is evaluated.
type Kind string

// Check kinds.
const (
	KindHTTP Kind = "http"
	KindTCP  Kind = "tcp"
	KindCmd  Kind = "cmd"
	KindLog  Kind = "log"
)

// Check is one readiness check as declared on a service, with templates
// already rendered.
type Check struct {
	Kind Kind
	// Target is the URL (http), host:port (tcp), command line (cmd) or regular
	// expression (log) for the kind.
	Target string
	// Env and Dir apply to cmd checks and come from the caller.
	Env []string
	Dir string
	// LogPath is the file a log check tails.
	LogPath  string
	Interval time.Duration
	Timeout  time.Duration
}

// Wait polls c every c.Interval until it passes, c.Timeout elapses, or ctx is
// done.
func Wait(ctx context.Context, c Check) error {
	return spwnerr.NotImplemented("probe.Wait")
}
