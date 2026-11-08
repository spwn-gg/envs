package fs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// Linux statfs magic numbers.
const (
	magicZFS   = 0x2fc12fc2
	magicBtrfs = 0x9123683e
)

// prober is the seam Detect uses to look at the machine; tests replace it.
type prober struct {
	goos           string
	fsMagic        func(dir string) (int64, error)
	inZFSDataset   func(ctx context.Context, dir string) bool
	haveCLI        func(name string) bool
	probeFICLONE   func(dir string) bool
	probeClonefile func(dir string) bool
}

func systemProber() prober {
	return prober{
		goos:    runtime.GOOS,
		fsMagic: fsMagic,
		inZFSDataset: func(ctx context.Context, dir string) bool {
			_, err := NewZFS().datasetFor(ctx, dir)
			return err == nil
		},
		haveCLI: func(name string) bool {
			_, err := exec.LookPath(name)
			return err == nil
		},
		probeFICLONE:   probeFICLONE,
		probeClonefile: probeClonefile,
	}
}

// Detect returns the cheapest backend that can clone within dir, which must exist, proving it with a real clone of
// a temporary file or directory (never trusting the filesystem name alone).
func Detect(ctx context.Context, dir string) (Backend, error) {
	return detectWith(ctx, dir, systemProber())
}

func detectWith(ctx context.Context, dir string, p prober) (Backend, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("detecting backend for %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("detecting backend for %s: not a directory", dir)
	}
	switch p.goos {
	case "darwin":
		if p.probeClonefile(dir) {
			return NewAPFS(), nil
		}
	case "linux":
		magic, err := p.fsMagic(dir)
		if err != nil {
			return nil, fmt.Errorf("detecting backend for %s: %w", dir, err)
		}
		switch magic {
		case magicZFS:
			if p.haveCLI("zfs") && p.inZFSDataset(ctx, dir) {
				return NewZFS(), nil
			}
		case magicBtrfs:
			if p.haveCLI("btrfs") {
				return NewBtrfs(), nil
			}
		}
		if p.probeFICLONE(dir) {
			return NewReflink(), nil
		}
	}
	return NewCopy(), nil
}

// ForKind returns the backend of the given kind without probing (for records that already name their backend).
func ForKind(k Kind) (Backend, error) {
	goos := runtime.GOOS
	switch k {
	case KindCopy:
		return NewCopy(), nil
	case KindAPFS:
		if goos == "darwin" {
			return NewAPFS(), nil
		}
	case KindReflink:
		if goos == "linux" {
			return NewReflink(), nil
		}
	case KindZFS:
		if goos == "linux" {
			return NewZFS(), nil
		}
	case KindBtrfs:
		if goos == "linux" {
			return NewBtrfs(), nil
		}
	default:
		return nil, fmt.Errorf("unknown backend kind %q", k)
	}
	return nil, fmt.Errorf("backend %s is not available on %s", k, goos)
}

// SameFilesystem reports whether two existing paths are on the same filesystem.
func SameFilesystem(a, b string) (bool, error) {
	da, err := devOf(a)
	if err != nil {
		return false, err
	}
	db, err := devOf(b)
	if err != nil {
		return false, err
	}
	return da == db, nil
}

// Usage returns the bytes used by the regular files in the tree at path. A missing path is 0.
func Usage(path string) (int64, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	return usage(path)
}

func errUnsupportedOS(what string) error {
	return fmt.Errorf("%s is not available on %s: %w", what, runtime.GOOS, errors.ErrUnsupported)
}

// probePair creates a small file in dir, runs clone(src, dst) on it, and cleans up. It reports whether the clone
// worked.
func probePair(dir string, clone func(src, dst string) error) bool {
	tmp, err := os.MkdirTemp(dir, ".spwn-probe-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(tmp, "src")
	if err := os.WriteFile(src, []byte("spwn clone probe\n"), 0o600); err != nil {
		return false
	}
	return clone(src, filepath.Join(tmp, "dst")) == nil
}
