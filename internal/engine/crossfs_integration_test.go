//go:build integration_btrfs

package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/data/fs"
)

// TestExplicitPathOnAnotherFilesystemWarns is PRD 003 FR-4: an entry whose explicit path is on another filesystem
// than data_root warns at up and is recorded as copy-only. Needs SPWN_TEST_BTRFS_DIR on a filesystem other than
// the temp dir (the test runner mounts one).
func TestExplicitPathOnAnotherFilesystemWarns(t *testing.T) {
	other := os.Getenv("SPWN_TEST_BTRFS_DIR")
	if other == "" {
		t.Skip("SPWN_TEST_BTRFS_DIR not set")
	}
	e := newTestEngine(t, t.TempDir())
	if same, err := fs.SameFilesystem(other, filepath.Dir(e.deps.DataRoot)); err != nil || same {
		t.Skipf("%s is on the data root's filesystem (%v)", other, err)
	}
	root := t.TempDir()
	spec := testSpec(root)
	db := addService(spec, "db", "sleep", nil)
	db.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	d := addVolume(spec, "store", "db", "empty")
	d.Path = filepath.Join(other, "store-{{ env.slug }}")
	var log strings.Builder
	s, err := e.Up(context.Background(), UpOptions{Caller: caller(root), Spec: spec, Log: &log})
	if err != nil {
		t.Fatalf("up: %v\n%s", err, log.String())
	}
	defer cleanupEnv(t, e, s, spec)
	if !strings.Contains(log.String(), "on another filesystem") {
		t.Errorf("no warning at up:\n%s", log.String())
	}
	if got := s.Env().Data["store"].Backend; got != string(fs.KindCopy) {
		t.Errorf("backend = %s, want copy", got)
	}
}
