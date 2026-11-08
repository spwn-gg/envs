package pg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Conn names a Postgres database to reach through psql.
type Conn struct {
	// DSN is a libpq connection string or URL (the data entry's url).
	DSN string
	// Env is the environment psql runs with; nil means the current process's.
	Env []string
}

// IsCluster reports whether dir holds a Postgres data directory (PG_VERSION present).
func IsCluster(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "PG_VERSION"))
	return err == nil
}

// Checkpoint runs CHECKPOINT through psql so a crash-consistent copy replays little WAL (PRD 005 FR-4). It is an
// optimization: callers warn and continue on error.
func Checkpoint(ctx context.Context, c Conn) error {
	if c.DSN == "" {
		return errors.New("no url to reach the database")
	}
	cmd := exec.CommandContext(ctx, "psql", c.DSN, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-c", "CHECKPOINT")
	cmd.Env = c.Env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("psql CHECKPOINT: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// CleanCopy removes the lock file a running postmaster leaves in its data directory, so a cloned cluster starts
// (PRD 005 FR-5). A missing file is not an error.
func CleanCopy(dir string) error {
	err := os.Remove(filepath.Join(dir, "postmaster.pid"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Template creates database dst from template src (pg-database entries, milestone 4).
func Template(ctx context.Context, c Conn, src, dst string) error {
	return spwnerr.NotImplemented("pg.Template")
}
