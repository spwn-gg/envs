// Package fs holds the copy-on-write backends that clone data roots (PRD 003).
//
// Responsibility: one Backend per filesystem capability: zfs (a dataset per
// root, snapshot + clone), btrfs (a subvolume per root, subvolume snapshot),
// apfs (one clonefile(2) call clones a whole tree), reflink (FICLONE per file
// on XFS and btrfs outside subvolumes) and copy (byte copy, the universal
// fallback). Detect picks the cheapest backend that a real probe proves
// works for a directory; Atomic says whether a root is captured at one
// instant (zfs, btrfs) or file by file (the rest, whose writers must be
// paused).
//
// Invariants:
//   - Copy-on-write clones never cross filesystems: Clone returns an error
//     wrapping ErrCrossFilesystem instead of silently copying. Only Copy may
//     cross.
//   - Clone never overwrites an existing destination and never leaves a
//     partial one behind on failure or cancellation.
//   - Destroy removes read-only and 0700 trees, never destroys a clone when
//     destroying the root it came from (zfs promotes it first), and treats a
//     missing path as done.
//   - No backend ever runs sudo. Permission refusals become *PermissionError
//     carrying the one-time command the user can run.
//   - The copy backend is always available and always exercised by tests; it
//     is the production fallback on ext4.
package fs
