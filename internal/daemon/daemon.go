package daemon

import (
	"context"
	"time"

	"github.com/spwn-gg/envs/internal/engine"
	"github.com/spwn-gg/envs/internal/job"
	"github.com/spwn-gg/envs/internal/registry"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// DefaultIdleTimeout is how long the daemon stays up with no live envs.
const DefaultIdleTimeout = 10 * time.Minute

// Options configures Serve.
type Options struct {
	SocketPath string
	// ProxyAddr is the proxy listen address; must be on 127.0.0.1.
	ProxyAddr   string
	IdleTimeout time.Duration
	Engine      *engine.Engine
	Registry    registry.Store
	Locker      registry.Locker
	Jobs        *job.Table
}

// Serve takes the singleton lock, binds the socket and proxy, adopts services
// from the registry, and serves until ctx is done or the idle timeout fires.
func Serve(ctx context.Context, opts Options) error {
	return spwnerr.NotImplemented("daemon")
}
