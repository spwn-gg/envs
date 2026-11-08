package fs

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Kind names a backend.
type Kind string

// Backend kinds, in order of preference when several apply.
const (
	KindZFS     Kind = "zfs"
	KindBtrfs   Kind = "btrfs"
	KindAPFS    Kind = "apfs"
	KindReflink Kind = "reflink"
	KindCopy    Kind = "copy"
)

// Backend clones and destroys data roots on one kind of filesystem.
type Backend interface {
	// Detect reports whether this backend can manage path.
	Detect(ctx context.Context, path string) (bool, error)
	// CreateRoot creates an empty env data root at path (a dataset,
	// subvolume or directory).
	CreateRoot(ctx context.Context, path string) error
	// Snapshot takes a read-only snapshot of root named name and returns its
	// identifier (a dataset@snap, a subvolume path, or a directory).
	Snapshot(ctx context.Context, root, name string) (string, error)
	// CloneFrom creates a writable copy of src at dst.
	CloneFrom(ctx context.Context, src, dst string) error
	// Destroy removes a root, snapshot or clone this backend created.
	Destroy(ctx context.Context, path string) error
	// Atomic reports whether CloneFrom copies a whole root in one operation
	// (zfs, btrfs) or file by file (apfs, reflink, copy).
	Atomic() bool
}

// Copy is the plain-copy Backend, available everywhere.
type Copy struct{}

// Detect implements Backend; Copy always applies.
func (Copy) Detect(ctx context.Context, path string) (bool, error) {
	return false, spwnerr.NotImplemented("fs.Copy.Detect")
}

// CreateRoot implements Backend.
func (Copy) CreateRoot(ctx context.Context, path string) error {
	return spwnerr.NotImplemented("fs.Copy.CreateRoot")
}

// Snapshot implements Backend.
func (Copy) Snapshot(ctx context.Context, root, name string) (string, error) {
	return "", spwnerr.NotImplemented("fs.Copy.Snapshot")
}

// CloneFrom implements Backend.
func (Copy) CloneFrom(ctx context.Context, src, dst string) error {
	return spwnerr.NotImplemented("fs.Copy.CloneFrom")
}

// Destroy implements Backend.
func (Copy) Destroy(ctx context.Context, path string) error {
	return spwnerr.NotImplemented("fs.Copy.Destroy")
}

// Atomic implements Backend; Copy clones file by file.
func (Copy) Atomic() bool {
	return false
}

// Detect returns the preferred Backend for path among candidates.
func Detect(ctx context.Context, path string, candidates []Backend) (Backend, error) {
	return nil, spwnerr.NotImplemented("fs.Detect")
}

var _ Backend = Copy{}
