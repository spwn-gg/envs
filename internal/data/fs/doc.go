// Package fs holds the copy-on-write backends that clone data roots.
//
// Responsibility: one Backend per filesystem capability: zfs (dataset per env
// root), btrfs (subvolume), apfs (clonefile per file), reflink (FICLONE per
// file on XFS and btrfs files) and copy (plain copy, the universal fallback).
// Detect picks the backend for a path; Atomic says whether a root is cloned
// in one operation or file by file.
//
// Invariants:
//   - Clones never cross filesystems; Detect refuses a path on a different
//     volume from the data root.
//   - Destroy removes only what CreateRoot or CloneFrom created.
//   - No backend ever runs sudo; doctor prints the one-time zfs allow or
//     btrfs setup the user must do.
//   - The copy backend is always available and always exercised by tests; it
//     is the production fallback on ext4.
package fs
