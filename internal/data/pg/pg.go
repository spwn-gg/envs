package pg

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Conn identifies a cluster to talk to. DSN is never persisted or logged.
type Conn struct {
	DSN string
}

// Checkpoint issues CHECKPOINT so a subsequent per-file clone is as close to
// consistent as the engine allows.
func Checkpoint(ctx context.Context, c Conn) error {
	return spwnerr.NotImplemented("pg.Checkpoint")
}

// Template creates dst from src with the PG18 file-copy clone strategy,
// terminating connections to src for the duration.
func Template(ctx context.Context, c Conn, src, dst string) error {
	return spwnerr.NotImplemented("pg.Template")
}
