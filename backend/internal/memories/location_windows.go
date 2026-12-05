//go:build windows

package memories

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func removableDrive(path string) bool {
	volume := filepath.VolumeName(path)
	if volume == "" {
		return false
	}
	root, err := windows.UTF16PtrFromString(volume + `\`)
	if err != nil {
		return false
	}
	return windows.GetDriveType(root) == windows.DRIVE_REMOVABLE
}

// freeBytes is the space available to this user on the volume holding path.
func freeBytes(path string) (uint64, bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, nil, nil); err != nil {
		return 0, false
	}
	return free, true
}

// resolveLinks returns where an existing path really is. filepath.EvalSymlinks
// does not follow junctions, which need no special rights to create and are the
// usual way a folder is redirected on Windows, so the system is asked for the
// final path of the opened folder instead.
func resolveLinks(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	// Backup semantics opens a directory; no access rights are needed to ask for its name.
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	buf := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0) //nolint:gosec // G115: a fixed, small buffer length
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			break
		}
		buf = make([]uint16, n+1)
	}
	final := windows.UTF16ToString(buf)
	switch {
	case strings.HasPrefix(final, `\?\UNC\`):
		final = `\` + final[len(`\?\UNC\`):]
	case strings.HasPrefix(final, `\?\`):
		final = final[len(`\?\`):]
	}
	return filepath.Clean(final), nil
}
