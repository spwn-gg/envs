package fs

import (
	"context"
	"fmt"
	"os"
)

// dirRoots is the root handling shared by the per-file backends: a root is a plain directory.
type dirRoots struct{}

// Atomic is false: a per-file clone is not a point-in-time copy, so writers must be paused.
func (dirRoots) Atomic() bool { return false }

// CreateRoot creates path and its parents.
func (dirRoots) CreateRoot(ctx context.Context, path string) error {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return fmt.Errorf("creating root %s: %w", path, err)
	}
	return nil
}

// Destroy removes the tree at path.
func (dirRoots) Destroy(ctx context.Context, path string) error { return removeTree(path) }

// Copy copies trees byte by byte. It works on every filesystem and is the fallback when nothing cheaper does.
type Copy struct{ dirRoots }

// NewCopy returns the copy backend.
func NewCopy() *Copy { return &Copy{} }

// Kind returns KindCopy.
func (*Copy) Kind() Kind { return KindCopy }

// Clone copies src to dst file by file. Copy may cross filesystems.
func (*Copy) Clone(ctx context.Context, src, dst string) error {
	return cloneTreeAtomically(ctx, dst, func() error { return copyTree(ctx, src, dst, ioCopy) })
}

// APFS clones a whole directory tree with one clonefile(2) call (macOS).
type APFS struct {
	dirRoots
	sameFS func(a, b string) (bool, error)
}

// NewAPFS returns the APFS backend. Its Clone fails on systems without clonefile.
func NewAPFS() *APFS { return &APFS{} }

// Kind returns KindAPFS.
func (*APFS) Kind() Kind { return KindAPFS }

// Clone clones src to dst in one call; the copy shares blocks with src until either is written.
func (b *APFS) Clone(ctx context.Context, src, dst string) error {
	if err := checkSameFS(b.sameFS, src, dst); err != nil {
		return err
	}
	return cloneTreeAtomically(ctx, dst, func() error {
		if err := clonefileTree(src, dst); err != nil {
			return mapXDev(fmt.Errorf("clonefile %s to %s: %w", src, dst, err), src, dst)
		}
		if err := restoreDirTimes(src, dst); err != nil {
			return fmt.Errorf("clonefile %s to %s: restoring directory times: %w", src, dst, err)
		}
		return nil
	})
}

// Reflink clones a tree file by file with the FICLONE ioctl (XFS, and btrfs outside subvolumes).
type Reflink struct {
	dirRoots
	sameFS func(a, b string) (bool, error)
}

// NewReflink returns the reflink backend. Its Clone fails on systems without FICLONE.
func NewReflink() *Reflink { return &Reflink{} }

// Kind returns KindReflink.
func (*Reflink) Kind() Kind { return KindReflink }

// Clone recreates src's directories and links and shares every regular file's extents with the copy.
func (b *Reflink) Clone(ctx context.Context, src, dst string) error {
	if err := checkSameFS(b.sameFS, src, dst); err != nil {
		return err
	}
	return cloneTreeAtomically(ctx, dst, func() error {
		return mapXDev(copyTree(ctx, src, dst, ficlone), src, dst)
	})
}

var (
	_ Backend = (*Copy)(nil)
	_ Backend = (*APFS)(nil)
	_ Backend = (*Reflink)(nil)
)
