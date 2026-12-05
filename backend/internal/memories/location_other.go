//go:build !windows

package memories

import (
	"path/filepath"

	"golang.org/x/sys/unix"
)

func removableDrive(string) bool { return false }

// freeBytes is the space available to this user on the volume holding path.
func freeBytes(path string) (uint64, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true //nolint:gosec,unconvert // the field types differ by platform; block counts are non-negative
}

// resolveLinks returns where an existing path really is.
func resolveLinks(path string) (string, error) { return filepath.EvalSymlinks(path) }
