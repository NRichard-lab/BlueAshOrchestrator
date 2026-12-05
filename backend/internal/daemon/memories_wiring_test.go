package daemon

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	memoriessvc "github.com/aoagents/agent-orchestrator/backend/internal/service/memories"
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

// The old folders are never removed, so "is there anything under artifacts"
// stays true for good. Once every session is across, later starts must not read
// the app database and hash every old file again.
func TestEarlierSessionFilesAreMovedOnce(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	old := filepath.Join(dataDir, "artifacts", "old-1")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "report.html"), []byte("<p>kept</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessions := &fakeSessionFolders{sessions: map[domain.SessionID]domain.SessionRecord{
		"old-1": {ID: "old-1", Metadata: domain.SessionMetadata{ArtifactDir: old}},
	}}
	store, err := memories.Create(ctx, memories.FilePointer{Path: filepath.Join(root, "pointer.json")}, filepath.Join(root, "Memories"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	moveSessionFilesIntoStore(ctx, store, sessions, dataDir, log)
	if !store.LegacyImportDone(ctx, dataDir) {
		t.Fatal("a complete move was not recorded")
	}
	inStore := store.SessionDir("old-1")
	if got := sessions.sessions["old-1"].Metadata.ArtifactDir; got != inStore {
		t.Fatalf("old-1 points at %s, want %s", got, inStore)
	}

	// The session works on in the store, and a new file appears in the old folder
	// (nothing writes there any more; this only proves the second start does not look).
	if err := os.WriteFile(filepath.Join(inStore, "report.html"), []byte("<p>edited in the store</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "late.html"), []byte("late"), 0o600); err != nil {
		t.Fatal(err)
	}
	runs, _ := store.ImportRuns(ctx)

	moveSessionFilesIntoStore(ctx, store, sessions, dataDir, log)

	if after, _ := store.ImportRuns(ctx); len(after) != len(runs) {
		t.Fatalf("the second start ran the import again: %d runs before, %d after", len(runs), len(after))
	}
	if _, err := os.Stat(filepath.Join(inStore, "late.html")); err == nil {
		t.Fatal("the second start copied from the old folder again")
	}
	if data, err := os.ReadFile(filepath.Join(inStore, "report.html")); err != nil || string(data) != "<p>edited in the store</p>" {
		t.Fatalf("the session's file in the store = %q, %v", data, err)
	}
}

// A session records its folder as a full path. The app does not move a store,
// but the user can copy or move its folder and point the app at it. Every time
// a store is opened, the sessions whose folder is in another copy of this
// store, or in a store folder that is gone, follow it; everything else is left
// alone.
func TestSessionFoldersAreRepairedToTheStoreInUse(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	oldHome, newHome := filepath.Join(root, "First"), filepath.Join(root, "Second")
	pointer := memories.FilePointer{Path: filepath.Join(root, "pointer.json")}
	first, err := memories.Create(ctx, pointer, oldHome, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	// The user copies the folder to another place and points the app at the copy.
	// The original is still there, complete, with the same store id.
	if err := os.CopyFS(newHome, os.DirFS(oldHome)); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(newHome, "datadir.lock"))
	if _, err := memories.Locate(pointer, newHome, nil); err != nil {
		t.Fatal(err)
	}
	store, err := memories.Open(ctx, pointer)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// A different store, with its own id, somewhere else.
	other, err := memories.Create(ctx, memories.FilePointer{Path: filepath.Join(root, "other-pointer.json")}, filepath.Join(root, "Other"), nil)
	if err != nil {
		t.Fatal(err)
	}
	otherDir := other.SessionDir("s-other")
	_ = other.Close()

	elsewhere := filepath.Join(root, "custom", "s-3")
	sessions := &fakeSessionFolders{sessions: map[domain.SessionID]domain.SessionRecord{
		"s-1":     {ID: "s-1", Metadata: domain.SessionMetadata{ArtifactDir: filepath.Join(oldHome, "library", "sessions", "s-1")}},
		"s-2":     {ID: "s-2", Metadata: domain.SessionMetadata{ArtifactDir: store.SessionDir("s-2")}},
		"s-3":     {ID: "s-3", Metadata: domain.SessionMetadata{ArtifactDir: elsewhere}},
		"s-4":     {ID: "s-4"},
		"s-other": {ID: "s-other", Metadata: domain.SessionMetadata{ArtifactDir: otherDir}},
		// The folder of another session's id is not this session's folder.
		"s-6": {ID: "s-6", Metadata: domain.SessionMetadata{ArtifactDir: filepath.Join(oldHome, "library", "sessions", "s-1")}},
		// A store folder that no longer exists can only have been this store's.
		"s-7": {ID: "s-7", Metadata: domain.SessionMetadata{ArtifactDir: filepath.Join(root, "Gone", "library", "sessions", "s-7")}},
	}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	repairSessionFolders(ctx, store, sessions, log)

	want := map[domain.SessionID]string{
		"s-1":     store.SessionDir("s-1"),
		"s-2":     store.SessionDir("s-2"),
		"s-3":     elsewhere,
		"s-4":     "",
		"s-other": otherDir,
		"s-6":     filepath.Join(oldHome, "library", "sessions", "s-1"),
		"s-7":     store.SessionDir("s-7"),
	}
	check := func(when string) {
		t.Helper()
		for id, dir := range want {
			if got := sessions.sessions[id].Metadata.ArtifactDir; got != dir {
				t.Errorf("%s: %s points at %q, want %q", when, id, got, dir)
			}
		}
	}
	check("after the repair")
	if !strings.HasPrefix(store.SessionDir("s-1"), newHome) {
		t.Fatalf("the store in use is at %s, want it under %s", store.Home(), newHome)
	}
	// Running it again changes nothing.
	repairSessionFolders(ctx, store, sessions, log)
	check("after a second repair")
}

// Reinstall, or a folder moved by hand: the user locates the store, and the
// very next request for a session's files must be served from it. The repair
// is part of opening the store, not something that happens a moment later.
func TestSessionFilesAreServedFromALocatedStoreAtOnce(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	pointer := memories.FilePointer{Path: filepath.Join(root, "pointer.json")}
	oldHome, newHome := filepath.Join(root, "First"), filepath.Join(root, "Second")
	const session = domain.SessionID("s-1")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sessions := &fakeSessionFolders{sessions: map[domain.SessionID]domain.SessionRecord{}}
	service := func() *memoriessvc.Service {
		return memoriessvc.New(memoriessvc.Config{
			Pointer: pointer, DataDir: filepath.Join(root, "data"), RuntimeRoot: filepath.Join(root, "runtime"), Logger: log,
			OnOpened: func(ctx context.Context, store *memories.Store) { repairSessionFolders(ctx, store, sessions, log) },
		})
	}

	first := service()
	if _, err := first.Create(ctx, oldHome); err != nil {
		t.Fatal(err)
	}
	dir := first.SessionLayout().Dir(session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.html"), []byte("<p>kept</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.SessionFiles().AddSessionArtifacts(ctx, session, []domain.SessionArtifactRegistration{{Path: "report.html"}}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	sessions.sessions[session] = domain.SessionRecord{ID: session, Metadata: domain.SessionMetadata{ArtifactDir: dir}}
	first.Close(ctx)

	// The app is closed; the folder is moved; the app starts and the user locates it.
	if err := os.Rename(oldHome, newHome); err != nil {
		t.Fatal(err)
	}
	svc := service()
	defer svc.Close(ctx)
	svc.Open(ctx)
	if got := sessions.sessions[session].Metadata.ArtifactDir; got != dir {
		t.Fatalf("a session was repointed while its store is missing: %s", got)
	}
	if _, err := svc.Locate(ctx, newHome); err != nil {
		t.Fatal(err)
	}

	// Immediately, with no waiting.
	recorded := sessions.sessions[session].Metadata.ArtifactDir
	if !strings.HasPrefix(recorded, newHome) {
		t.Fatalf("right after Locate the session still records %s, want a folder under %s", recorded, newHome)
	}
	if data, err := os.ReadFile(filepath.Join(recorded, "report.html")); err != nil || string(data) != "<p>kept</p>" {
		t.Fatalf("the session's file through its recorded folder = %q, %v", data, err)
	}
	rows, err := svc.SessionFiles().ListSessionArtifacts(ctx, session)
	if err != nil || len(rows) != 1 || rows[0].Path != "report.html" || rows[0].RegisteredAt == nil {
		t.Fatalf("the session's files right after Locate = %+v, %v", rows, err)
	}
}
