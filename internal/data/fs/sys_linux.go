//go:build linux

package fs

import (
	iofs "io/fs"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func atime(info iofs.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(int64(st.Atim.Sec), int64(st.Atim.Nsec)) //nolint:unconvert // field widths vary by arch
	}
	return info.ModTime()
}

// clonefileTree is darwin-only.
func clonefileTree(src, dst string) error { return errUnsupportedOS("clonefile") }

// ficlone shares src's extents with dst (XFS, btrfs), copy-on-write.
func ficlone(dst, src *os.File) error {
	return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd()))
}

// fsMagic returns the statfs f_type of dir.
func fsMagic(dir string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Type), nil //nolint:unconvert // Type's width varies by arch
}

func probeClonefile(dir string) bool { return false }

func probeFICLONE(dir string) bool {
	return probePair(dir, func(src, dst string) error {
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer out.Close()
		return ficlone(out, in)
	})
}
