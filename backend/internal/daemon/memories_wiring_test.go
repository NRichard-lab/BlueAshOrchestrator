package daemon

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
)

type fakeSessionFolders struct {
	sessions map[domain.SessionID]domain.SessionRecord
}

func (f *fakeSessionFolders) ListAllSessions(context.Context) ([]domain.SessionRecord, error) {
	var out []domain.SessionRecord
	for _, rec := range f.sessions {
		out = append(out, rec)
	}
	return out, nil
}

func (f *fakeSessionFolders) GetSession(_ context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	rec, ok := f.sessions[id]
	return rec, ok, nil
}

func (f *fakeSessionFolders) UpdateSessionArtifactOutput(_ context.Context, id domain.SessionID, dir string, _ domain.SessionOutputType) (bool, error) {
	rec := f.sessions[id]
	rec.Metadata.ArtifactDir = dir
	f.sessions[id] = rec
	return true, nil
}

func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			data, readErr := os.ReadFile(p)
			if readErr != nil {
				t.Fatal(readErr)
			}
			out[p] = string(data)
		}
		return nil
	})
	return out
}

func TestEarlierSessionFilesAreMovedIntoTheStoreAndSessionsRepointed(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	write := func(session, rel, body string) {
		p := filepath.Join(dataDir, "artifacts", session, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("old-1", "report.html", "<p>kept</p>")
	write("old-1", "assets/site.css", "p{}")
	write("old-2", "notes.md", "# notes")
	elsewhere := filepath.Join(root, "custom", "old-3")
	sessions := &fakeSessionFolders{sessions: map[domain.SessionID]domain.SessionRecord{
		"old-1": {ID: "old-1", Metadata: domain.SessionMetadata{ArtifactDir: filepath.Join(dataDir, "artifacts", "old-1")}},
		"old-2": {ID: "old-2", Metadata: domain.SessionMetadata{ArtifactDir: filepath.Join(dataDir, "artifacts", "old-2")}},
		// A folder that was never under the data directory is not this move's to change.
		"old-3": {ID: "old-3", Metadata: domain.SessionMetadata{ArtifactDir: elsewhere}},
	}}
	store, err := memories.Create(ctx, memories.FilePointer{Path: filepath.Join(root, "pointer.json")}, filepath.Join(root, "Memories"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	before := tree(t, filepath.Join(dataDir, "artifacts"))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	moveSessionFilesIntoStore(ctx, store, sessions, dataDir, log)

	for id, files := range map[domain.SessionID]map[string]string{"old-1": {"report.html": "<p>kept</p>", "assets/site.css": "p{}"}, "old-2": {"notes.md": "# notes"}} {
		dir := store.SessionDir(string(id))
		if got := sessions.sessions[id].Metadata.ArtifactDir; got != dir {
			t.Errorf("%s points at %s, want its folder in the store %s", id, got, dir)
		}
		for rel, want := range files {
			if data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel))); err != nil || string(data) != want {
				t.Errorf("%s/%s in the store = %q, %v", id, rel, data, err)
			}
		}
		if _, ok, _ := store.SessionMemory(ctx, id); !ok {
			t.Errorf("%s has no memory", id)
		}
	}
	if got := sessions.sessions["old-3"].Metadata.ArtifactDir; got != elsewhere {
		t.Errorf("a folder outside the data directory was repointed to %s", got)
	}
	after := tree(t, filepath.Join(dataDir, "artifacts"))
	if len(after) != len(before) {
		t.Fatalf("the old folders changed: %d files before, %d after", len(before), len(after))
	}
	for p, body := range before {
		if after[p] != body {
			t.Fatalf("%s changed", p)
		}
	}
	if report, err := store.Verify(ctx); err != nil || len(report.Problems) != 0 || report.CurrentFiles != 3 {
		t.Fatalf("Verify = %+v, %v", report, err)
	}

	// A second start finds nothing to do and leaves no report behind.
	moveSessionFilesIntoStore(ctx, store, sessions, dataDir, log)
	if runs, _ := store.ImportRuns(ctx); len(runs) != 1 {
		t.Fatalf("import runs recorded = %d, want the one that copied files", len(runs))
	}
}
