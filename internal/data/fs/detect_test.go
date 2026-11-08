package fs

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDetectBranches(t *testing.T) {
	const ext4 = 0xef53
	yes := func(string) bool { return true }
	no := func(string) bool { return false }
	cases := []struct {
		name    string
		p       prober
		want    Kind
		inZFS   bool
		haveCLI bool
	}{
		{"linux zfs dataset", prober{goos: "linux", fsMagic: magic(magicZFS), probeFICLONE: no}, KindZFS, true, true},
		{"linux zfs outside dataset", prober{goos: "linux", fsMagic: magic(magicZFS), probeFICLONE: no}, KindCopy, false, true},
		{"linux zfs without cli", prober{goos: "linux", fsMagic: magic(magicZFS), probeFICLONE: no}, KindCopy, true, false},
		{"linux btrfs", prober{goos: "linux", fsMagic: magic(magicBtrfs), probeFICLONE: yes}, KindBtrfs, false, true},
		{"linux btrfs without cli", prober{goos: "linux", fsMagic: magic(magicBtrfs), probeFICLONE: yes}, KindReflink, false, false},
		{"linux xfs reflink", prober{goos: "linux", fsMagic: magic(0x58465342), probeFICLONE: yes}, KindReflink, false, true},
		{"linux ext4", prober{goos: "linux", fsMagic: magic(ext4), probeFICLONE: no}, KindCopy, false, true},
		{"darwin apfs", prober{goos: "darwin", probeClonefile: yes}, KindAPFS, false, false},
		{"darwin hfs", prober{goos: "darwin", probeClonefile: no}, KindCopy, false, false},
		{"other os", prober{goos: "freebsd"}, KindCopy, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.p
			p.inZFSDataset = func(context.Context, string) bool { return tc.inZFS }
			p.haveCLI = func(string) bool { return tc.haveCLI }
			b, err := detectWith(context.Background(), t.TempDir(), p)
			if err != nil {
				t.Fatal(err)
			}
			if b.Kind() != tc.want {
				t.Errorf("kind = %s, want %s", b.Kind(), tc.want)
			}
		})
	}
}

func magic(m int64) func(string) (int64, error) {
	return func(string) (int64, error) { return m, nil }
}

func TestDetectOnThisMachine(t *testing.T) {
	dir := t.TempDir()
	b, err := Detect(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && probeClonefile(dir) && b.Kind() != KindAPFS {
		t.Errorf("kind = %s on an APFS temp dir, want apfs", b.Kind())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("Detect left probe files behind: %v", entries)
	}
	if _, err := Detect(context.Background(), filepath.Join(dir, "missing")); err == nil {
		t.Error("Detect of a missing directory succeeded")
	}
	f := filepath.Join(dir, "file")
	_ = os.WriteFile(f, nil, 0o644)
	if _, err := Detect(context.Background(), f); err == nil {
		t.Error("Detect of a file succeeded")
	}
}

func TestForKind(t *testing.T) {
	if b, err := ForKind(KindCopy); err != nil || b.Kind() != KindCopy {
		t.Errorf("ForKind(copy) = %v, %v", b, err)
	}
	if _, err := ForKind("nfs"); err == nil {
		t.Error("ForKind(unknown) succeeded")
	}
	switch runtime.GOOS {
	case "darwin":
		if b, err := ForKind(KindAPFS); err != nil || b.Kind() != KindAPFS {
			t.Errorf("ForKind(apfs) = %v, %v", b, err)
		}
		for _, k := range []Kind{KindZFS, KindBtrfs, KindReflink} {
			if _, err := ForKind(k); err == nil {
				t.Errorf("ForKind(%s) succeeded on darwin", k)
			}
		}
	case "linux":
		if _, err := ForKind(KindAPFS); err == nil {
			t.Error("ForKind(apfs) succeeded on linux")
		}
	}
}
