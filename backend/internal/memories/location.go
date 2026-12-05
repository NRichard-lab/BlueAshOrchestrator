// Package memories is the user-owned Memories store: real files with their
// original names, an immutable version history and a SQLite catalog, all under
// one directory the user chose (the Memories home).
//
// Rules this package keeps, because the store must outlive the app:
//   - The home is never inside the install folder, the app data directory, the
//     Electron profile, the temp directory or any other place an installer or
//     cleanup may remove (ValidateHome).
//   - Where the home is, is recorded outside the install folder: in a per-user
//     pointer (the registry on Windows) and in a marker file inside the home.
//   - Nothing creates a home implicitly. Only Create makes one; Open and Locate
//     need an existing marker. A pointer whose folder is missing is reported as
//     missing, never replaced by a new empty store.
//   - Deleting is the user's act: the app moves things to the home's trash and
//     removes nothing from it by itself.
package memories

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/brand"
)

// Names inside a Memories home.
const (
	MarkerName  = "blueash-memories.json"
	readmeName  = "README.txt"
	catalogDir  = "catalog"
	catalogName = "memories.db"
	libraryDir  = "library"
	versionsDir = "versions"
	blobsDir    = "blobs"
	incomingDir = "incoming"
	trashDir    = "trash"
	engineDir   = "hindsight"
	logsDir     = "logs"
)

// ErrReservedLocation reports a path that an installer, updater or cleanup can
// remove, so a Memories home may not live there.
var ErrReservedLocation = errors.New("memories cannot be stored in this location")

// Reserved is a directory a Memories home must not be, contain, or be inside.
type Reserved struct {
	// What names the directory for the person reading the error.
	What string
	Path string
}

// DirNameEnv overrides the product folder name used for the default home and
// the per-user pointer. The desktop app sets it for isolated test installs, so
// a test build can never open or re-point the installed product's store.
const DirNameEnv = "AO_MEMORIES_DIR_NAME"

// DirName is this product's folder name for the Memories home and pointer.
func DirName() string {
	name := strings.TrimSpace(os.Getenv(DirNameEnv))
	if name == "" || len(name) > 64 || strings.ContainsAny(name, `\/:*?"<>|`) || strings.Trim(name, ". ") != name {
		return brand.MemoriesDirName
	}
	return name
}

// DefaultHome is the suggested Memories home for this user. It is only a
// suggestion: nothing is created there until the user chooses it.
func DefaultHome() (string, error) {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("memories default home: %w", err)
			}
			base = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(base, DirName(), "Memories"), nil
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("memories default home: %w", err)
		}
		return filepath.Join(home, "Library", "Application Support", DirName(), "Memories"), nil
	default:
		base := os.Getenv("XDG_DATA_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("memories default home: %w", err)
			}
			base = filepath.Join(home, ".local", "share")
		}
		return filepath.Join(base, strings.ToLower(DirName()), "memories"), nil
	}
}

// RuntimeDir holds what can be rebuilt (the engine's Python environment,
// PostgreSQL binaries, models). It sits beside the default home, never in it,
// and an uninstaller may remove it.
func RuntimeDir() (string, error) {
	home, err := DefaultHome()
	if err != nil {
		return "", err
	}
	name := "MemoriesRuntime"
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		name = "memories-runtime"
	}
	return filepath.Join(filepath.Dir(home), name), nil
}

// CleanHome returns path as an absolute, cleaned path, or an error when it is
// empty or relative. A relative path would resolve against whatever directory
// the process happened to start in.
func CleanHome(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("memories folder is required")
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("memories folder must be an absolute path, got %q", path)
	}
	return filepath.Clean(path), nil
}

// ValidateHome rejects a home that is, contains, or is inside a reserved
// directory.
func ValidateHome(path string, reserved []Reserved) error {
	home, err := CleanHome(path)
	if err != nil {
		return err
	}
	if filepath.Dir(home) == home {
		return fmt.Errorf("%w: %s is the root of a drive", ErrReservedLocation, home)
	}
	// Compare where the folders really are. A junction or symlink anywhere above
	// the chosen folder can put it inside the install folder, the data directory
	// or the temp folder while its name says otherwise.
	actual := physicalPath(home)
	if filepath.Dir(actual) == actual {
		return fmt.Errorf("%w: %s is the root of a drive", ErrReservedLocation, actual)
	}
	for _, r := range reserved {
		if strings.TrimSpace(r.Path) == "" {
			continue
		}
		other := physicalPath(filepath.Clean(r.Path))
		switch {
		case samePath(actual, other):
			return fmt.Errorf("%w: %s is %s", ErrReservedLocation, home, r.What)
		case within(actual, other):
			return fmt.Errorf("%w: %s is inside %s (%s)", ErrReservedLocation, home, r.What, other)
		case within(other, actual):
			return fmt.Errorf("%w: %s contains %s (%s)", ErrReservedLocation, home, r.What, other)
		}
	}
	return nil
}

// physicalPath resolves the links in path. A folder that does not exist yet has
// no links of its own, so the nearest ancestor that exists is resolved and the
// rest of the path is kept beneath it. A path that cannot be resolved at all is
// returned cleaned: the comparison is then by name, as it was.
func physicalPath(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for dir := path; ; {
		if resolved, err := resolveLinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// LocationWarnings lists reasons the user should confirm a home before using
// it. They do not make the path invalid: the files are safe there, but the
// engine's PostgreSQL data does not tolerate these locations.
func LocationWarnings(path string) []string {
	home, err := CleanHome(path)
	if err != nil {
		return nil
	}
	var warnings []string
	if strings.HasPrefix(home, `\\`) || strings.HasPrefix(home, "//") {
		warnings = append(warnings, "This is a network location. Search indexing keeps a database here, which can be damaged on a network share.")
	}
	if removableDrive(home) {
		warnings = append(warnings, "This is a removable drive. Memories are unavailable whenever it is unplugged.")
	}
	lower := strings.ToLower(filepath.ToSlash(home))
	for _, sync := range []string{"/onedrive", "/dropbox", "/google drive", "/googledrive", "/icloud drive", "/iclouddrive", "/mobile documents/"} {
		if strings.Contains(lower, sync) {
			warnings = append(warnings, "This folder looks cloud-synced. A sync client can corrupt the search database by copying it while it is in use.")
			break
		}
	}
	return warnings
}

// within reports whether child is strictly inside parent.
func within(child, parent string) bool {
	rel, err := filepath.Rel(fold(parent), fold(child))
	if err != nil || rel == "." {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func samePath(a, b string) bool { return fold(filepath.Clean(a)) == fold(filepath.Clean(b)) }

// fold makes paths comparable on the case-insensitive filesystems Windows and
// macOS use by default.
func fold(path string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(path)
	}
	return path
}
