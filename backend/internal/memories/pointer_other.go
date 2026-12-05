//go:build !windows

package memories

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Outside Windows the pointer is a small per-user config file. It is not in the
// app bundle, the app data directory or the Memories home, so replacing the app
// or its data leaves it in place.
func platformPointerStore() (PointerStore, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("memories pointer: %w", err)
	}
	if runtime.GOOS == "darwin" {
		return FilePointer{Path: filepath.Join(home, "Library", "Preferences", DirName(), "memories-location.json")}, nil
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	return FilePointer{Path: filepath.Join(base, strings.ToLower(DirName()), "memories-location.json")}, nil
}
