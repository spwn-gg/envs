// Package logrotate keeps spwn's log files bounded.
//
// Services, hooks and the daemon write their logs directly to files spwn opened for them in append mode, so spwn
// is not in the write path and cannot rotate by renaming: the writer would keep the renamed file. Rotate instead
// copies a file that has grown past its limit to <file>.1 and truncates it in place; append-mode writers carry on
// at the new end. Lines written between the copy and the truncate are lost, which is the accepted cost of not
// sitting in the log path. Each log therefore takes at most about twice its limit on disk.
package logrotate

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"time"
)

// DefaultMax is the size at which a log is rotated.
const DefaultMax = 10 << 20

// DefaultInterval is how often Loop checks.
const DefaultInterval = 30 * time.Second

// Rotate rotates path when it is larger than max and reports whether it did. A missing file is not an error.
func Rotate(path string, max int64) (bool, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fi.Size() <= max {
		return false, nil
	}
	src, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer src.Close()
	tmp := path + ".1.tmp"
	dst, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode().Perm())
	if err != nil {
		return false, err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(tmp)
		return false, err
	}
	if err := dst.Close(); err != nil {
		os.Remove(tmp)
		return false, err
	}
	if err := os.Rename(tmp, path+".1"); err != nil {
		os.Remove(tmp)
		return false, err
	}
	return true, os.Truncate(path, 0)
}

// Loop rotates every file paths returns, now and then each interval, until ctx is done. Errors are skipped: a log
// that cannot be rotated this time is tried again next time.
func Loop(ctx context.Context, interval time.Duration, max int64, paths func() []string) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		for _, p := range paths() {
			_, _ = Rotate(p, max)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
