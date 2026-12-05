package memories

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// After the first start a session records its folder in the store. That folder
// is where its files went; a later run must keep reading the old folder, or it
// treats the store as the old layout, looks for version content under it and
// reports every version missing, at every start.
func TestImportAfterSessionsMovedIntoTheStoreFindsNothingNewAndFailsNothing(t *testing.T) {
	ctx := context.Background()
	d := seedLegacy(t)
	l := newLab(t)
	s := l.create("Memories")
	if _, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir, Quiet: true}); err != nil {
		t.Fatal(err)
	}
	// What the daemon does once the copy is complete.
	d.exec(`UPDATE sessions SET artifact_dir = ? WHERE id = 'sess-a'`, s.SessionDir("sess-a"))
	d.exec(`UPDATE sessions SET artifact_dir = ? WHERE id = 'sess-b'`, s.SessionDir("sess-b"))
	// The session went on working in its new folder.
	if err := os.WriteFile(filepath.Join(s.SessionDir("sess-a"), "report.html"), []byte("<p>edited after the move</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	stats, _ := s.Stats(ctx)
	runs, _ := s.ImportRuns(ctx)

	again, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir, Quiet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Failures) != 0 || again.FilesImported != 0 || again.VersionsImported != 0 || again.MemoriesCreated != 0 || again.Status != "complete" {
		t.Fatalf("run after the move = %+v", again)
	}
	if after, _ := s.Stats(ctx); after != stats {
		t.Fatalf("stats changed from %+v to %+v", stats, after)
	}
	if after, _ := s.ImportRuns(ctx); len(after) != len(runs) {
		t.Fatalf("a quiet run that found nothing left a run record: %d before, %d after", len(runs), len(after))
	}
	// One session at a time takes the same care.
	catalog, err := ReadLegacyCatalog(ctx, d.dir)
	if err != nil {
		t.Fatal(err)
	}
	if one, err := s.ImportSession(ctx, d.dir, "sess-a", catalog); err != nil || len(one.Failures) != 0 || one.FilesImported != 0 {
		t.Fatalf("ImportSession after the move = %+v, %v", one, err)
	}
}

// A session's view decides what is a deliverable from the time it was marked,
// so the import has to carry that time, not only the fact.
func TestImportKeepsWhichFilesWereDeliverablesInTheSessionView(t *testing.T) {
	ctx := context.Background()
	d := seedLegacy(t)
	l := newLab(t)
	s := l.create("Memories")
	if _, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir}); err != nil {
		t.Fatal(err)
	}
	files := SessionFilesIn(s, d.dir, nil)
	rows, err := files.ListSessionArtifacts(ctx, "sess-a")
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, row := range rows {
		registered[row.Path] = row.RegisteredAt != nil
		if row.Path == "report.html" && (row.RegisteredAt == nil || row.RegisteredAt.UTC().Format("2006-01-02T15:04:05Z") != "2026-11-01T10:00:00Z") {
			t.Fatalf("report.html registered at %v, want the time the earlier version recorded", row.RegisteredAt)
		}
	}
	if !registered["report.html"] || registered["notes/scratch.md"] {
		t.Fatalf("deliverables in the session view = %v, want report.html only", registered)
	}

	// Marking a new file must leave the earlier deliverable a deliverable.
	if err := os.WriteFile(filepath.Join(s.SessionDir("sess-a"), "new.html"), []byte("<p>new</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := files.AddSessionArtifacts(ctx, "sess-a", []domain.SessionArtifactRegistration{{Path: "new.html"}}, s.now()); err != nil {
		t.Fatal(err)
	}
	rows, err = files.ListSessionArtifacts(ctx, "sess-a")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Path == "report.html" && row.RegisteredAt == nil {
			t.Fatal("registering a new file dropped the imported deliverable")
		}
	}
}

// Emptying the trash is the user deleting for good. The folder it was imported
// from is still on disk, and a later import must not bring it back.
func TestImportDoesNotBringBackAMemoryEmptiedFromTheTrash(t *testing.T) {
	ctx := context.Background()
	d := seedLegacy(t)
	l := newLab(t)
	s := l.create("Memories")
	if _, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir}); err != nil {
		t.Fatal(err)
	}
	mem, ok, err := s.SessionMemory(ctx, "sess-a")
	if err != nil || !ok {
		t.Fatalf("sess-a memory: %v %v", ok, err)
	}
	if err := s.Delete(ctx, mem.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.EmptyTrash(ctx); err != nil || n != 1 {
		t.Fatalf("EmptyTrash = %d, %v", n, err)
	}
	blobs := l.blobCount(s)

	again, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir})
	if err != nil {
		t.Fatal(err)
	}
	if again.MemoriesCreated != 0 || again.VersionsImported != 0 || again.FilesImported != 0 {
		t.Fatalf("import after emptying the trash = %+v", again)
	}
	if _, err := s.Memory(ctx, mem.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the emptied memory is back: %v", err)
	}
	if after := l.blobCount(s); after != blobs {
		t.Fatalf("version content was copied in again: %d blobs before, %d after", blobs, after)
	}
}

// The automatic run must not read a database it could not copy whole: without
// the catalog every session would be filed under Recovered for good.
func TestAutomaticImportStopsWhenTheDatabaseCannotBeRead(t *testing.T) {
	ctx := context.Background()
	d := seedLegacy(t)
	l := newLab(t)
	s := l.create("Memories")
	if err := os.WriteFile(filepath.Join(d.dir, "ao.db"), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(d.dir, "ao.db-wal"))

	if _, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir, Quiet: true}); err == nil {
		t.Fatal("the automatic run imported without the catalog")
	}
	if list, _ := s.List(ctx, ListFilter{}); len(list) != 0 {
		t.Fatalf("memories were created without the catalog: %d", len(list))
	}
	// The user asking for it still gets the files.
	report, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir})
	if err != nil || report.FilesImported == 0 || len(report.Recovered) == 0 {
		t.Fatalf("requested import = %+v, %v", report, err)
	}
}

// The snapshot of the app database is app state: it is taken inside the data
// directory and removed, never left in the system temp folder.
func TestReadingTheLegacyCatalogLeavesNothingBehind(t *testing.T) {
	ctx := context.Background()
	d := seedLegacy(t)
	before := d.snapshot()
	if _, err := ReadLegacyCatalog(ctx, d.dir); err != nil {
		t.Fatal(err)
	}
	if !sameSnapshot(before, d.snapshot()) {
		t.Fatal("reading the catalog changed the data directory")
	}
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "memories-import-*")); len(left) != 0 {
		t.Fatalf("a database snapshot was left in the system temp folder: %v", left)
	}
}

// blobCount counts the version content files a store holds.
func (l *lab) blobCount(s *Store) int {
	l.t.Helper()
	n := 0
	_ = filepath.WalkDir(s.BlobRoot(), func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			n++
		}
		return nil
	})
	return n
}
