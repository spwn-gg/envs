package engine

import (
	"io"

	"github.com/spwn-gg/envs/internal/data/fs"
)

// warnFullCopy says, before it happens, that what is about to be copied byte for byte because the filesystem under
// dir has no copy-on-write (ext4, or anything fs.Detect falls back to copy on), and how much that is. Copies there
// cost their full size in disk and time for every env and fork. Sizes are measured before any service is frozen.
func warnFullCopy(log io.Writer, dir, what string, paths ...string) {
	var total int64
	for _, p := range paths {
		if n, err := fs.Usage(p); err == nil {
			total += n
		}
	}
	logf(log, "warning: %s has no copy-on-write; %s copies %s in full (APFS, btrfs, XFS or ZFS clone it instead)",
		dir, what, humanBytes(total))
}

// entriesNeedingCopy lists the paths (keys of recs, valued by each entry's recorded backend) that will be copied in
// full: all of them when the data root's backend is copy, else the entries recorded as copy (another filesystem).
func entriesNeedingCopy(be fs.Backend, recs map[string]string) []string {
	var out []string
	for path, kind := range recs {
		if be.Kind() == fs.KindCopy || kind == string(fs.KindCopy) {
			out = append(out, path)
		}
	}
	return out
}
