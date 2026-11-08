package fs

import (
	"context"
	"errors"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Kind names a copy mechanism.
type Kind string

// Backend kinds, from cheapest to most expensive.
const (
	KindZFS     Kind = "zfs"
	KindBtrfs   Kind = "btrfs"
	KindAPFS    Kind = "apfs"
	KindReflink Kind = "reflink"
	KindCopy    Kind = "copy"
)

// Backend copies directory trees cheaply within one filesystem (PRD 003 FR-5, FR-6).
type Backend interface {
	// Kind names the mechanism.
	Kind() Kind
	// Atomic reports whether Clone of a root captures every file at one instant (ZFS, btrfs), so writers need not
	// be paused.
	Atomic() bool
	// CreateRoot makes path a root that Clone can later copy whole: a dataset (zfs), a subvolume (btrfs), else a
	// plain directory. Parent directories are created. Idempotent.
	CreateRoot(ctx context.Context, path string) error
	// Clone copies the tree at src to dst, which must not exist; dst's parent must. When src is a root created by
	// CreateRoot (or by an earlier Clone of a root), dst becomes a root too. Modes, symlinks (never followed) and
	// timestamps are preserved. A partial dst is removed on failure.
	Clone(ctx context.Context, src, dst string) error
	// Destroy removes the tree or root at path, including read-only directories and roots that other roots were
	// cloned from. A missing path is not an error.
	Destroy(ctx context.Context, path string) error
}

// PermissionError means a ZFS or btrfs operation was refused for lack of privileges. Hint is the one-time command
// the user can run (spwn never runs sudo).
type PermissionError struct {
	Op   string
	Err  error
	Hint string
}

func (e *PermissionError) Error() string {
	return e.Op + ": " + e.Err.Error() + "; to allow it, run: " + e.Hint
}

// Unwrap returns the underlying error.
func (e *PermissionError) Unwrap() error { return e.Err }

// ErrCrossFilesystem means a clone was asked to cross filesystems on a copy-on-write backend.
var ErrCrossFilesystem = errors.New("source and destination are on different filesystems")

// Detect returns the cheapest backend that can clone within dir, which must exist, proving it with a real clone of
// a temporary file or directory (never trusting the filesystem name alone).
func Detect(ctx context.Context, dir string) (Backend, error) {
	return nil, spwnerr.NotImplemented("fs.Detect")
}

// ForKind returns the backend of the given kind without probing (for records that already name their backend).
func ForKind(k Kind) (Backend, error) {
	return nil, spwnerr.NotImplemented("fs.ForKind")
}

// SameFilesystem reports whether two existing paths are on the same filesystem.
func SameFilesystem(a, b string) (bool, error) {
	return false, spwnerr.NotImplemented("fs.SameFilesystem")
}

// Usage returns the bytes used by the regular files in the tree at path. A missing path is 0.
func Usage(path string) (int64, error) {
	return 0, spwnerr.NotImplemented("fs.Usage")
}
