// Package memoriestest gives tests a real Memories store with session files
// laid out in it, the way the daemon runs.
package memoriestest

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories/sessionfiles"
)

// SessionStore creates a Memories store under root and makes it the place
// session files live for the rest of the test: a session's folder is its
// memory's folder, and version content goes to the store's blob area. It
// returns the row store for session files and the store itself.
//
// The layout is process-wide, so tests that use this must not run in parallel.
func SessionStore(t testing.TB, root, dataDir string) (memories.SessionFiles, *memories.Store) {
	t.Helper()
	store, err := memories.Create(context.Background(), memories.FilePointer{Path: filepath.Join(root, "memories-pointer.json")}, filepath.Join(root, "Memories"), nil)
	if err != nil {
		t.Fatalf("create memories store: %v", err)
	}
	sessionfiles.SetLayout(&sessionfiles.Layout{
		Dir:      func(id domain.SessionID) string { return store.SessionDir(string(id)) },
		BlobRoot: store.BlobRoot,
	})
	t.Cleanup(func() {
		sessionfiles.SetLayout(nil)
		_ = store.Close()
	})
	return memories.SessionFilesIn(store, dataDir, nil), store
}
