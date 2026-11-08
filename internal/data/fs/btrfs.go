package fs

import (
	"context"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

// btrfsSubvolumeIno is the inode number of every btrfs subvolume's root directory.
const btrfsSubvolumeIno = 256

// Btrfs keeps each root as a subvolume, so a whole root is snapshotted in constant time while its writers keep
// running. It drives the btrfs CLI. Trees that are not subvolumes are cloned file by file with FICLONE.
type Btrfs struct {
	// CLI is the btrfs executable; default "btrfs".
	CLI string
}

// NewBtrfs returns the btrfs backend.
func NewBtrfs() *Btrfs { return &Btrfs{CLI: "btrfs"} }

// Kind returns KindBtrfs.
func (*Btrfs) Kind() Kind { return KindBtrfs }

// Atomic is true: a subvolume snapshot captures a whole root at one instant.
func (*Btrfs) Atomic() bool { return true }

func (b *Btrfs) cli() string {
	if b.CLI == "" {
		return "btrfs"
	}
	return b.CLI
}

const btrfsHint = "mount the btrfs filesystem with -o user_subvol_rm_allowed and make sure you own the data root's parent directory"

func (b *Btrfs) run(ctx context.Context, op string, args ...string) (string, error) {
	return runCLI(ctx, b.cli(), op, btrfsHint, args...)
}

func (b *Btrfs) isSubvolume(ctx context.Context, path string) bool {
	if !exists(path) {
		return false
	}
	_, err := b.run(ctx, "inspecting "+path, "subvolume", "show", path)
	return err == nil
}

// CreateRoot creates a subvolume at path. An existing empty directory is replaced by the subvolume.
func (b *Btrfs) CreateRoot(ctx context.Context, path string) error {
	if b.isSubvolume(ctx, path) {
		return nil
	}
	if exists(path) {
		if !isEmptyDir(path) {
			return fmt.Errorf("creating root %s: it exists and is not a btrfs subvolume", path)
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("creating root %s: %w", path, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating root %s: %w", path, err)
	}
	_, err := b.run(ctx, "creating root "+path, "subvolume", "create", path)
	return err
}

// Clone snapshots the subvolume at src as a writable subvolume at dst; other trees are cloned file by file.
func (b *Btrfs) Clone(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if exists(dst) {
		return fmt.Errorf("clone: destination %s already exists", dst)
	}
	if !b.isSubvolume(ctx, src) {
		return cloneTreeAtomically(ctx, dst, func() error {
			return mapXDev(copyTree(ctx, src, dst, ficlone), src, dst)
		})
	}
	if _, err := b.run(ctx, "snapshotting "+src, "subvolume", "snapshot", src, dst); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		_ = b.Destroy(context.Background(), dst)
		return err
	}
	return nil
}

// Destroy deletes the subvolume at path, nested subvolumes first; plain trees are removed as files.
func (b *Btrfs) Destroy(ctx context.Context, path string) error {
	if !exists(path) {
		return nil
	}
	if !b.isSubvolume(ctx, path) {
		return removeTree(path)
	}
	for _, nested := range nestedSubvolumes(path) {
		if _, err := b.run(ctx, "deleting "+nested, "subvolume", "delete", nested); err != nil {
			return err
		}
	}
	// Make read-only directories writable so the kernel can remove their entries.
	_ = filepath.WalkDir(path, func(p string, d iofs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	_, err := b.run(ctx, "deleting "+path, "subvolume", "delete", path)
	return err
}

// nestedSubvolumes lists subvolume roots strictly inside path, deepest first.
func nestedSubvolumes(path string) []string {
	var out []string
	_ = filepath.WalkDir(path, func(p string, d iofs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || p == path {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Ino == btrfsSubvolumeIno {
			out = append(out, p)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

var _ Backend = (*Btrfs)(nil)
