package fs

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// fileCloner copies one regular file's contents from src (open for reading) to dst (created, open for writing).
type fileCloner func(dst, src *os.File) error

// ioCopy is the portable fileCloner.
func ioCopy(dst, src *os.File) error {
	_, err := io.Copy(dst, src)
	return err
}

// dirMeta is applied to a directory after its children exist, so read-only directories can be filled first and
// their mtimes are not disturbed by the children's creation.
type dirMeta struct {
	path  string
	mode  iofs.FileMode
	mtime time.Time
	atime time.Time
}

// copyTree copies the tree at src to dst (which must not exist) file by file with clone, preserving modes,
// mtimes and symlinks (never followed). Sockets and devices are skipped; FIFOs are recreated. The caller removes
// a partial dst on error.
func copyTree(ctx context.Context, src, dst string, clone fileCloner) error {
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("clone %s: destination %s already exists", src, dst)
	}
	root, err := os.Lstat(src)
	if err != nil {
		return fmt.Errorf("clone %s: %w", src, err)
	}
	if !root.IsDir() {
		return fmt.Errorf("clone %s: not a directory", src)
	}
	var dirs []dirMeta
	err = filepath.WalkDir(src, func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch mode := info.Mode(); {
		case mode.IsDir():
			if err := os.Mkdir(target, 0o700); err != nil {
				return err
			}
			dirs = append(dirs, dirMeta{path: target, mode: mode.Perm() | mode&(iofs.ModeSetuid|iofs.ModeSetgid|iofs.ModeSticky), mtime: info.ModTime(), atime: atime(info)})
		case mode&iofs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.Symlink(link, target); err != nil {
				return err
			}
		case mode.IsRegular():
			if err := copyFile(path, target, info, clone); err != nil {
				return err
			}
		case mode&iofs.ModeNamedPipe != 0:
			if err := syscall.Mkfifo(target, uint32(mode.Perm())); err != nil {
				return err
			}
		default:
			// Sockets and devices are runtime artifacts, not data; skip them.
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("clone %s to %s: %w", src, dst, err)
	}
	// Deepest directories first, so setting a parent's mtime is the last change made inside it.
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := os.Chmod(d.path, d.mode); err != nil {
			return fmt.Errorf("clone %s to %s: %w", src, dst, err)
		}
		if err := os.Chtimes(d.path, d.atime, d.mtime); err != nil {
			return fmt.Errorf("clone %s to %s: %w", src, dst, err)
		}
	}
	return nil
}

func copyFile(src, dst string, info iofs.FileInfo, clone fileCloner) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := clone(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chmod(dst, info.Mode().Perm()|info.Mode()&(iofs.ModeSetuid|iofs.ModeSetgid|iofs.ModeSticky)); err != nil {
		return err
	}
	return os.Chtimes(dst, atime(info), info.ModTime())
}

// restoreDirTimes copies each directory's access and modification times from src to the matching directory in
// dst, deepest first. clonefile(2) preserves file times but stamps cloned directories with the current time.
func restoreDirTimes(src, dst string) error {
	var dirs []dirMeta
	err := filepath.WalkDir(src, func(path string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		dirs = append(dirs, dirMeta{path: filepath.Join(dst, rel), mtime: info.ModTime(), atime: atime(info)})
		return nil
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chtimes(dirs[i].path, dirs[i].atime, dirs[i].mtime); err != nil {
			return err
		}
	}
	return nil
}

// removeTree removes path and everything under it, making directories writable first so read-only trees (and
// Postgres-style 0700 directories owned by the user) can be removed. A missing path is not an error.
func removeTree(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		_ = filepath.WalkDir(path, func(p string, d iofs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o700)
			} else if err != nil && d != nil && d.IsDir() {
				// The walk could not read this directory; make it readable and retry once.
				if os.Chmod(p, 0o700) == nil {
					return nil
				}
			}
			return nil
		})
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	return nil
}

// cloneTreeAtomically runs fill to create dst and removes any partial dst when fill fails or ctx is done.
func cloneTreeAtomically(ctx context.Context, dst string, fill func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("clone: destination %s already exists", dst)
	}
	if err := fill(); err != nil {
		_ = removeTree(dst)
		return err
	}
	if err := ctx.Err(); err != nil {
		_ = removeTree(dst)
		return err
	}
	return nil
}

// checkSameFS returns an error wrapping ErrCrossFilesystem when src and dst's parent are on different filesystems.
func checkSameFS(sameFS func(a, b string) (bool, error), src, dst string) error {
	if sameFS == nil {
		sameFS = SameFilesystem
	}
	same, err := sameFS(src, filepath.Dir(dst))
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("clone %s to %s: %w", src, dst, ErrCrossFilesystem)
	}
	return nil
}

// mapXDev turns an EXDEV from a clone syscall or tool into ErrCrossFilesystem.
func mapXDev(err error, src, dst string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("clone %s to %s: %w (%v)", src, dst, ErrCrossFilesystem, err)
	}
	return err
}

func devOf(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Dev), nil //nolint:unconvert // Dev is int32 on darwin, uint64 on linux
}

func usage(path string) (int64, error) {
	var total int64
	err := filepath.WalkDir(path, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && p == path {
				return iofs.SkipAll
			}
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}
