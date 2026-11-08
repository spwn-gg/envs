package fs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ZFS keeps each root as a dataset, so a whole root is snapshotted and cloned in constant time while its writers
// keep running. It drives the zfs CLI; spwn never runs sudo, so the user delegates the needed permissions once
// with `zfs allow` (see PermissionError).
type ZFS struct {
	// CLI is the zfs executable; default "zfs".
	CLI string
}

// NewZFS returns the ZFS backend.
func NewZFS() *ZFS { return &ZFS{CLI: "zfs"} }

// Kind returns KindZFS.
func (*ZFS) Kind() Kind { return KindZFS }

// Atomic is true: a ZFS snapshot captures a whole dataset at one instant.
func (*ZFS) Atomic() bool { return true }

type zfsDataset struct{ name, mountpoint string }

func (d zfsDataset) pool() string { return strings.SplitN(d.name, "/", 2)[0] }

func (z *ZFS) cli() string {
	if z.CLI == "" {
		return "zfs"
	}
	return z.CLI
}

func (z *ZFS) hint(pool string) string {
	if pool == "" {
		pool = "<pool>"
	}
	return fmt.Sprintf("zfs allow -u %s create,snapshot,clone,destroy,mount,promote %s", currentUser(), pool)
}

func (z *ZFS) run(ctx context.Context, op, pool string, args ...string) (string, error) {
	return runCLI(ctx, z.cli(), op, z.hint(pool), args...)
}

// datasets lists mounted filesystem datasets.
func (z *ZFS) datasets(ctx context.Context) ([]zfsDataset, error) {
	out, err := z.run(ctx, "listing datasets", "", "list", "-H", "-o", "name,mountpoint", "-t", "filesystem")
	if err != nil {
		return nil, err
	}
	var ds []zfsDataset
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 2 || !strings.HasPrefix(f[1], "/") {
			continue // "none", "legacy", "-"
		}
		ds = append(ds, zfsDataset{name: f[0], mountpoint: filepath.Clean(f[1])})
	}
	return ds, nil
}

// datasetFor returns the dataset whose mountpoint is the longest prefix of path.
func (z *ZFS) datasetFor(ctx context.Context, path string) (zfsDataset, error) {
	p, err := absClean(path)
	if err != nil {
		return zfsDataset{}, err
	}
	all, err := z.datasets(ctx)
	if err != nil {
		return zfsDataset{}, err
	}
	var best zfsDataset
	for _, d := range all {
		if (p == d.mountpoint || strings.HasPrefix(p, strings.TrimSuffix(d.mountpoint, "/")+"/")) &&
			len(d.mountpoint) > len(best.mountpoint) {
			best = d
		}
	}
	if best.name == "" {
		return zfsDataset{}, fmt.Errorf("%s is not inside a ZFS dataset", path)
	}
	return best, nil
}

// rootAt returns the dataset mounted exactly at path.
func (z *ZFS) rootAt(ctx context.Context, path string) (zfsDataset, bool, error) {
	d, err := z.datasetFor(ctx, path)
	if err != nil {
		return zfsDataset{}, false, nil
	}
	p, err := absClean(path)
	if err != nil {
		return zfsDataset{}, false, err
	}
	return d, d.mountpoint == p, nil
}

// childName names the dataset that will be mounted at path, as a direct child of parent. Using one flat level of
// children avoids creating intermediate datasets that would be mounted over existing directories.
func childName(parent zfsDataset, path string) (string, error) {
	p, err := absClean(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(parent.mountpoint, p)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("spwn-")
	for _, r := range rel {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '.', r == ':', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return parent.name + "/" + b.String(), nil
}

// CreateRoot creates a dataset mounted at path, as a child of the dataset holding path's parent.
func (z *ZFS) CreateRoot(ctx context.Context, path string) error {
	if _, ok, err := z.rootAt(ctx, path); err != nil {
		return err
	} else if ok {
		return nil
	}
	if exists(path) && !isEmptyDir(path) {
		return fmt.Errorf("creating root %s: it exists and is not a ZFS dataset", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating root %s: %w", path, err)
	}
	parent, err := z.datasetFor(ctx, filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("creating root %s: %w", path, err)
	}
	name, err := childName(parent, path)
	if err != nil {
		return err
	}
	p, _ := absClean(path)
	_, err = z.run(ctx, "creating root "+path, parent.pool(), "create", "-o", "mountpoint="+p, name)
	return err
}

// Clone snapshots the dataset at src and clones the snapshot as a new dataset mounted at dst. A src that is not a
// dataset root is copied file by file.
func (z *ZFS) Clone(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if exists(dst) {
		return fmt.Errorf("clone: destination %s already exists", dst)
	}
	srcDS, ok, err := z.rootAt(ctx, src)
	if err != nil {
		return err
	}
	if !ok {
		return cloneTreeAtomically(ctx, dst, func() error { return copyTree(ctx, src, dst, ioCopy) })
	}
	parent, err := z.datasetFor(ctx, filepath.Dir(dst))
	if err != nil {
		return fmt.Errorf("clone %s to %s: %w", src, dst, err)
	}
	if parent.pool() != srcDS.pool() {
		return fmt.Errorf("clone %s (pool %s) to %s (pool %s): %w", src, srcDS.pool(), dst, parent.pool(), ErrCrossFilesystem)
	}
	name, err := childName(parent, dst)
	if err != nil {
		return err
	}
	snap := srcDS.name + "@spwn-" + randSuffix()
	if _, err := z.run(ctx, "snapshotting "+src, srcDS.pool(), "snapshot", snap); err != nil {
		return err
	}
	p, _ := absClean(dst)
	if _, err := z.run(ctx, "cloning "+src, srcDS.pool(), "clone", "-o", "mountpoint="+p, snap, name); err != nil {
		_, _ = z.run(context.Background(), "cleaning up", srcDS.pool(), "destroy", snap)
		return err
	}
	if err := ctx.Err(); err != nil {
		_, _ = z.run(context.Background(), "cleaning up", srcDS.pool(), "destroy", "-r", name)
		_, _ = z.run(context.Background(), "cleaning up", srcDS.pool(), "destroy", snap)
		return err
	}
	return nil
}

// Destroy destroys the dataset at path. Clones that depend on its snapshots are promoted first, so destroying a
// parent never destroys a child; the snapshot path itself was cloned from is removed once nothing uses it. A path
// that is not a dataset is removed as a plain tree.
func (z *ZFS) Destroy(ctx context.Context, path string) error {
	if !exists(path) {
		return nil
	}
	ds, ok, err := z.rootAt(ctx, path)
	if err != nil {
		return err
	}
	if !ok {
		return removeTree(path)
	}
	pool := ds.pool()
	for range 64 {
		promoted, err := z.promoteOneClone(ctx, ds)
		if err != nil {
			return err
		}
		if !promoted {
			break
		}
	}
	origin, err := z.get(ctx, pool, "origin", ds.name)
	if err != nil {
		return err
	}
	if _, err := z.run(ctx, "destroying "+path, pool, "destroy", "-r", ds.name); err != nil {
		return err
	}
	if strings.Contains(origin, "@spwn-") {
		clones, err := z.get(ctx, pool, "clones", origin)
		if err == nil && (clones == "" || clones == "-") {
			_, _ = z.run(ctx, "destroying "+origin, pool, "destroy", origin)
		}
	}
	_ = os.Remove(path) // the empty mountpoint directory, if zfs left it
	return nil
}

// promoteOneClone promotes the first clone found on any snapshot of ds and reports whether it did.
func (z *ZFS) promoteOneClone(ctx context.Context, ds zfsDataset) (bool, error) {
	out, err := z.run(ctx, "listing snapshots of "+ds.name, ds.pool(), "list", "-H", "-t", "snapshot", "-o", "name", "-d", "1", ds.name)
	if err != nil {
		return false, err
	}
	for _, snap := range strings.Fields(out) {
		clones, err := z.get(ctx, ds.pool(), "clones", snap)
		if err != nil {
			return false, err
		}
		if clones == "" || clones == "-" {
			continue
		}
		clone := strings.Split(clones, ",")[0]
		if _, err := z.run(ctx, "promoting "+clone, ds.pool(), "promote", clone); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func (z *ZFS) get(ctx context.Context, pool, prop, name string) (string, error) {
	out, err := z.run(ctx, "reading "+prop+" of "+name, pool, "get", "-H", "-o", "value", prop, name)
	return strings.TrimSpace(out), err
}

var _ Backend = (*ZFS)(nil)
