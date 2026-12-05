//go:build unix

package diskguard

import "golang.org/x/sys/unix"

// volumeInodes returns the total and free inode counts for path's filesystem.
// ok is false when the filesystem does not report inodes (Files == 0) or Statfs fails
// (elastic-ci-stack bk-check-disk-space.sh:4-55; issue #2082).
func volumeInodes(path string) (total, free uint64, ok bool) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil || stat.Files == 0 {
		return 0, 0, false
	}

	return stat.Files, min(stat.Ffree, stat.Files), true
}
