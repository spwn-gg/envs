//go:build integration_zfs

package fs

import (
	"context"
	"os"
	"testing"
)

// TestZFSContract runs the backend contract on a real pool. Set SPWN_TEST_ZFS_DATASET to a dataset the user may
// create, snapshot, clone, promote and destroy children of (see the PermissionError hint), e.g. a file-backed pool.
func TestZFSContract(t *testing.T) {
	ds := os.Getenv("SPWN_TEST_ZFS_DATASET")
	if ds == "" {
		t.Skip("set SPWN_TEST_ZFS_DATASET to run against real ZFS")
	}
	z := NewZFS()
	mp, err := z.get(context.Background(), "", "mountpoint", ds)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(mp, "spwn-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = removeTree(dir) })
	testBackend(t, z, dir)
}
