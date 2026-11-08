//go:build darwin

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
		return time.Unix(st.Atimespec.Sec, st.Atimespec.Nsec)
	}
	return info.ModTime()
}

// clonefileTree clones the directory hierarchy at src to dst in one clonefile(2) call. APFS clones the whole tree,
// copy-on-write, preserving modes, ownership, timestamps and symlinks.
func clonefileTree(src, dst string) error {
	return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
}

// ficlone is Linux-only.
func ficlone(dst, src *os.File) error { return errUnsupportedOS("FICLONE") }

// fsMagic is Linux-only; darwin reports 0 so Detect probes instead.
func fsMagic(dir string) (int64, error) { return 0, nil }

func probeClonefile(dir string) bool {
	return probePair(dir, func(src, dst string) error { return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW) })
}

func probeFICLONE(dir string) bool { return false }
