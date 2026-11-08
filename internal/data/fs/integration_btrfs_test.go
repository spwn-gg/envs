//go:build integration_btrfs

package fs

import (
	"os"
	"testing"
)

// btrfsDir returns a fresh directory on the btrfs filesystem named by SPWN_TEST_BTRFS_DIR (for example a loop
// device mounted with -o user_subvol_rm_allowed and owned by the test user).
func btrfsDir(t *testing.T) string {
	base := os.Getenv("SPWN_TEST_BTRFS_DIR")
	if base == "" {
		t.Skip("set SPWN_TEST_BTRFS_DIR to run against real btrfs")
	}
	dir, err := os.MkdirTemp(base, "spwn-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = removeTree(dir) })
	return dir
}

func TestBtrfsContract(t *testing.T) {
	testBackend(t, NewBtrfs(), btrfsDir(t))
}

func TestReflinkContract(t *testing.T) {
	dir := btrfsDir(t)
	if !probeFICLONE(dir) {
		t.Skip("FICLONE not supported here")
	}
	testBackend(t, NewReflink(), dir)
}
