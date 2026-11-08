package fs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

var oldTime = time.Date(2020, 1, 2, 3, 4, 5, 600, time.UTC)

// buildTree writes the contract fixture under root: 1,000 small files in nested directories, a symlink pointing
// outside the tree, a Postgres-style 0700 directory, a read-only file and a read-only directory, with fixed mtimes.
func buildTree(t testing.TB, root string) {
	t.Helper()
	for i := range 10 {
		d := filepath.Join(root, fmt.Sprintf("d%02d", i), "sub")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := range 100 {
			if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("f%03d", j)), []byte(fmt.Sprintf("%d-%d", i, j)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	outside := filepath.Join(filepath.Dir(root), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside.txt", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "pgdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pgdata", "PG_VERSION"), []byte("18\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ro.txt"), []byte("read only"), 0o444); err != nil {
		t.Fatal(err)
	}
	rodir := filepath.Join(root, "rodir")
	if err := os.Mkdir(rodir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rodir, "inner"), []byte("inner"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(rodir, 0o555); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(root, "d00", "sub", "f000"), filepath.Join(root, "ro.txt"), rodir, filepath.Join(root, "d03", "sub")} {
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
}

// compareTrees fails unless b holds exactly a's entries with the same contents, modes, mtimes and link targets.
func compareTrees(t *testing.T, a, b string) {
	t.Helper()
	count := func(root string) int {
		n := 0
		_ = filepath.WalkDir(root, func(string, iofs.DirEntry, error) error { n++; return nil })
		return n
	}
	if na, nb := count(a), count(b); na != nb {
		t.Errorf("entries: %s has %d, %s has %d", a, na, b, nb)
	}
	err := filepath.WalkDir(a, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(a, p)
		q := filepath.Join(b, rel)
		ia, err := os.Lstat(p)
		if err != nil {
			return err
		}
		ib, err := os.Lstat(q)
		if err != nil {
			t.Errorf("%s missing in clone: %v", rel, err)
			return nil
		}
		if ia.Mode() != ib.Mode() {
			t.Errorf("%s mode %v, clone %v", rel, ia.Mode(), ib.Mode())
		}
		switch {
		case ia.Mode()&iofs.ModeSymlink != 0:
			la, _ := os.Readlink(p)
			lb, _ := os.Readlink(q)
			if la != lb {
				t.Errorf("%s link %q, clone %q", rel, la, lb)
			}
		case ia.Mode().IsRegular():
			ca, _ := os.ReadFile(p)
			cb, _ := os.ReadFile(q)
			if !bytes.Equal(ca, cb) {
				t.Errorf("%s contents differ", rel)
			}
			if !ia.ModTime().Equal(ib.ModTime()) {
				t.Errorf("%s mtime %v, clone %v", rel, ia.ModTime(), ib.ModTime())
			}
		case ia.IsDir() && rel != ".":
			if !ia.ModTime().Equal(ib.ModTime()) {
				t.Errorf("%s/ mtime %v, clone %v", rel, ia.ModTime(), ib.ModTime())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func readString(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// testBackend is the contract every backend must pass (PRD 003 FR-6, FR-7, NFR-3).
func testBackend(t *testing.T, b Backend, dir string) {
	ctx := context.Background()
	root := filepath.Join(dir, "root")
	clone := filepath.Join(dir, "clone")

	t.Run("create root is idempotent", func(t *testing.T) {
		for range 2 {
			if err := b.CreateRoot(ctx, root); err != nil {
				t.Fatal(err)
			}
		}
	})
	buildTree(t, root)

	t.Run("clone preserves the tree", func(t *testing.T) {
		if err := b.Clone(ctx, root, clone); err != nil {
			t.Fatal(err)
		}
		compareTrees(t, root, clone)
		if fi, err := os.Lstat(filepath.Join(clone, "link")); err != nil || fi.Mode()&iofs.ModeSymlink == 0 {
			t.Errorf("link was not cloned as a symlink: %v %v", fi, err)
		}
	})

	t.Run("clone and original are independent", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(clone, "d00", "sub", "f001"), []byte("changed in clone"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "d01", "sub", "f001"), []byte("changed in root"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(clone, "new"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := readString(t, filepath.Join(root, "d00", "sub", "f001")); got != "0-1" {
			t.Errorf("write to clone reached root: %q", got)
		}
		if got := readString(t, filepath.Join(clone, "d01", "sub", "f001")); got != "1-1" {
			t.Errorf("write to root reached clone: %q", got)
		}
		if exists(filepath.Join(root, "new")) {
			t.Errorf("file created in clone appeared in root")
		}
	})

	t.Run("existing destination is refused and kept", func(t *testing.T) {
		if err := b.Clone(ctx, root, clone); err == nil {
			t.Fatal("clone onto an existing destination succeeded")
		}
		if readString(t, filepath.Join(clone, "new")) != "x" {
			t.Errorf("refused clone damaged the existing destination")
		}
	})

	t.Run("cancelled context leaves nothing", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		dst := filepath.Join(dir, "cancelled")
		if err := b.Clone(cctx, root, dst); err == nil {
			t.Fatal("clone with a cancelled context succeeded")
		}
		if exists(dst) {
			t.Errorf("cancelled clone left %s behind", dst)
		}
	})

	t.Run("destroying the source keeps its clones", func(t *testing.T) {
		second := filepath.Join(dir, "second")
		if err := b.Clone(ctx, root, second); err != nil {
			t.Fatal(err)
		}
		if err := b.Destroy(ctx, root); err != nil {
			t.Fatal(err)
		}
		if exists(root) {
			t.Errorf("root still exists after Destroy")
		}
		if got := readString(t, filepath.Join(second, "d02", "sub", "f005")); got != "2-5" {
			t.Errorf("clone damaged by destroying its source: %q", got)
		}
		if n, err := Usage(second); err != nil || n == 0 {
			t.Errorf("Usage(second) = %d, %v", n, err)
		}
		if err := b.Destroy(ctx, second); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("destroy removes read-only trees and is idempotent", func(t *testing.T) {
		for range 2 {
			if err := b.Destroy(ctx, clone); err != nil {
				t.Fatal(err)
			}
		}
		if exists(clone) {
			t.Errorf("clone still exists after Destroy")
		}
	})
}

func TestCopyContract(t *testing.T) {
	testBackend(t, NewCopy(), t.TempDir())
}

func TestAPFSContract(t *testing.T) {
	dir := t.TempDir()
	if runtime.GOOS != "darwin" || !probeClonefile(dir) {
		t.Skip("temp dir is not on APFS")
	}
	testBackend(t, NewAPFS(), dir)
}

func TestCrossFilesystemRefused(t *testing.T) {
	notSame := func(a, b string) (bool, error) { return false, nil }
	for _, b := range []Backend{&APFS{sameFS: notSame}, &Reflink{sameFS: notSame}} {
		t.Run(string(b.Kind()), func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "src")
			if err := os.Mkdir(src, 0o755); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(dir, "dst")
			err := b.Clone(context.Background(), src, dst)
			if !errors.Is(err, ErrCrossFilesystem) {
				t.Fatalf("err = %v, want ErrCrossFilesystem", err)
			}
			if exists(dst) {
				t.Errorf("refused clone created %s", dst)
			}
		})
	}
	t.Run("copy may cross", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		_ = os.Mkdir(src, 0o755)
		if err := NewCopy().Clone(context.Background(), src, filepath.Join(dir, "dst")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("EXDEV maps to ErrCrossFilesystem", func(t *testing.T) {
		if err := mapXDev(fmt.Errorf("clone: %w", syscall.EXDEV), "a", "b"); !errors.Is(err, ErrCrossFilesystem) {
			t.Fatalf("err = %v", err)
		}
		if mapXDev(nil, "a", "b") != nil {
			t.Fatal("nil error mapped to non-nil")
		}
	})
}

func TestCloneRefusesFileSource(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "file")
	_ = os.WriteFile(f, []byte("x"), 0o644)
	if err := NewCopy().Clone(context.Background(), f, filepath.Join(dir, "dst")); err == nil {
		t.Fatal("cloning a file as a tree succeeded")
	}
	if exists(filepath.Join(dir, "dst")) {
		t.Error("failed clone left a destination")
	}
}

func TestSameFilesystemAndUsage(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	_ = os.Mkdir(a, 0o755)
	_ = os.Mkdir(b, 0o755)
	if same, err := SameFilesystem(a, b); err != nil || !same {
		t.Errorf("SameFilesystem(two temp dirs) = %v, %v", same, err)
	}
	if same, err := SameFilesystem(a, "/dev"); err != nil || same {
		t.Errorf("SameFilesystem(temp, /dev) = %v, %v", same, err)
	}
	if _, err := SameFilesystem(filepath.Join(dir, "missing"), a); err == nil {
		t.Error("SameFilesystem of a missing path succeeded")
	}

	_ = os.WriteFile(filepath.Join(a, "one"), make([]byte, 1000), 0o644)
	_ = os.MkdirAll(filepath.Join(a, "x", "y"), 0o755)
	_ = os.WriteFile(filepath.Join(a, "x", "y", "two"), make([]byte, 234), 0o644)
	big := filepath.Join(dir, "big")
	_ = os.WriteFile(big, make([]byte, 1<<20), 0o644)
	_ = os.Symlink(big, filepath.Join(a, "link-to-big"))
	if n, err := Usage(a); err != nil || n != 1234 {
		t.Errorf("Usage = %d, %v; want 1234 (symlinks not followed)", n, err)
	}
	if n, err := Usage(filepath.Join(dir, "missing")); err != nil || n != 0 {
		t.Errorf("Usage(missing) = %d, %v", n, err)
	}
}

func TestDestroyMissingAndPlainDir(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, b := range []Backend{NewCopy(), NewAPFS(), NewReflink()} {
		if err := b.Destroy(ctx, filepath.Join(dir, "nope")); err != nil {
			t.Errorf("%s: Destroy(missing) = %v", b.Kind(), err)
		}
	}
	locked := filepath.Join(dir, "locked")
	_ = os.MkdirAll(filepath.Join(locked, "inner"), 0o755)
	_ = os.WriteFile(filepath.Join(locked, "inner", "f"), []byte("x"), 0o444)
	_ = os.Chmod(filepath.Join(locked, "inner"), 0o500)
	_ = os.Chmod(locked, 0o500)
	if err := NewCopy().Destroy(ctx, locked); err != nil {
		t.Fatal(err)
	}
	if exists(locked) {
		t.Error("read-only tree survived Destroy")
	}
}
