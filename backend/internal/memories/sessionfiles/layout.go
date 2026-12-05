package sessionfiles

import (
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Layout says where session files and their version content live. The daemon
// installs one that puts both in the user's Memories store: a session's folder
// is its memory's folder in the library, and version content is the store's
// shared, content-addressed blob area.
//
// With no layout installed (unit tests of the packages that only need a
// folder), a session's files live under the data directory passed to Dir.
type Layout struct {
	// Dir is the session's folder, or "" when memories cannot be used. It never
	// falls back to another location: with no store there is no folder.
	Dir func(id domain.SessionID) string
	// BlobRoot is the directory that holds blobs/<aa>/<sha256>, or "".
	BlobRoot func() string
}

var layout atomic.Pointer[Layout]

// SetLayout installs the layout; nil removes it.
func SetLayout(l *Layout) { layout.Store(l) }

// Dir returns the folder that holds a session's files.
func Dir(dataDir string, id domain.SessionID) string {
	if l := layout.Load(); l != nil {
		return l.Dir(id)
	}
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "artifacts", string(id))
}

// BlobHome returns the directory that holds version content for a session
// whose folder is dir, and the blob directory's path inside it.
func BlobHome(dir string) (root, rel string) {
	if l := layout.Load(); l != nil {
		return l.BlobRoot(), "blobs"
	}
	return dir, filepath.Join(VersionsDir, "blobs")
}

// VersionBlobPath is the file that holds the version content named by sum.
func VersionBlobPath(dir, sum string) string {
	root, rel := BlobHome(dir)
	if root == "" || len(sum) < 2 {
		return ""
	}
	return filepath.Join(root, rel, sum[:2], sum)
}

// Managed reports whether session files live in the Memories store.
func Managed() bool { return layout.Load() != nil }

// InStore reports whether dir is where the layout puts the session's files.
// With a layout installed, a folder anywhere else (a session from before its
// files were moved into the store) is read-only: it may be listed, but nothing
// about it is recorded until its files are in the store.
func InStore(dir string, id domain.SessionID) bool {
	l := layout.Load()
	if l == nil {
		return true
	}
	want := l.Dir(id)
	return want != "" && filepath.Clean(dir) == filepath.Clean(want)
}
