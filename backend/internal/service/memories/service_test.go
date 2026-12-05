package memoriessvc

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
)

// setupPointer is a file pointer that also carries a folder chosen during setup,
// as the registry pointer does on Windows.
type setupPointer struct {
	memories.FilePointer
	choice  string
	cleared int
}

func (p *setupPointer) SetupChoice() (string, bool) { return p.choice, p.choice != "" }

func (p *setupPointer) ClearSetupChoice() error {
	p.choice = ""
	p.cleared++
	return nil
}

func newTestService(t *testing.T, pointer memories.PointerStore, reserved ...memories.Reserved) *Service {
	t.Helper()
	svc := New(Config{Pointer: pointer, Reserved: reserved, DataDir: filepath.Join(t.TempDir(), "data"), RuntimeRoot: filepath.Join(t.TempDir(), "runtime")})
	t.Cleanup(func() { svc.Close(context.Background()) })
	return svc
}

func TestFolderChosenDuringSetupBecomesTheStoreOnce(t *testing.T) {
	root := t.TempDir()
	chosen := filepath.Join(root, "Chosen", "Memories")
	pointer := &setupPointer{FilePointer: memories.FilePointer{Path: filepath.Join(root, "pointer.json")}, choice: chosen}
	svc := newTestService(t, pointer)

	status := svc.Status(context.Background())
	if status.State != memories.StateReady || status.HomePath != chosen {
		t.Fatalf("status = %+v", status)
	}
	if pointer.choice != "" {
		t.Fatal("the setup choice was not forgotten after use")
	}
	svc.Close(context.Background())

	// The user deletes the folder. It is reported missing, not recreated.
	if err := os.RemoveAll(chosen); err != nil {
		t.Fatal(err)
	}
	again := newTestService(t, pointer)
	if got := again.Status(context.Background()).State; got != memories.StateMissing {
		t.Fatalf("state after the folder was deleted = %s, want missing", got)
	}
	if _, err := os.Stat(chosen); !os.IsNotExist(err) {
		t.Fatal("a deleted store was recreated")
	}
}

func TestFolderChosenDuringSetupAdoptsAnExistingStore(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "Existing")
	first, err := memories.Create(context.Background(), memories.FilePointer{Path: filepath.Join(root, "old-pointer.json")}, existing, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := first.ID()
	_ = first.Close()

	// A reinstall on a profile with no pointer: setup found and offered the store.
	pointer := &setupPointer{FilePointer: memories.FilePointer{Path: filepath.Join(root, "pointer.json")}, choice: existing}
	svc := newTestService(t, pointer)
	status := svc.Status(context.Background())
	if status.State != memories.StateReady || status.StoreID != id {
		t.Fatalf("status = %+v, want the existing store %s", status, id)
	}
}

func TestUnusableSetupChoiceLeavesMemoriesUnconfigured(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "install")
	pointer := &setupPointer{FilePointer: memories.FilePointer{Path: filepath.Join(root, "pointer.json")}, choice: filepath.Join(install, "Memories")}
	svc := newTestService(t, pointer, memories.Reserved{What: "the install folder", Path: install})
	if got := svc.Status(context.Background()).State; got != memories.StateUnconfigured {
		t.Fatalf("state = %s, want unconfigured", got)
	}
	if _, err := os.Stat(install); !os.IsNotExist(err) {
		t.Fatal("a refused setup choice created folders")
	}
	if _, err := svc.Store(context.Background()); err == nil {
		t.Fatal("a store was opened")
	}
}

func TestSetupChoiceDoesNotReplaceAConfiguredStore(t *testing.T) {
	root := t.TempDir()
	pointer := &setupPointer{FilePointer: memories.FilePointer{Path: filepath.Join(root, "pointer.json")}}
	svc := newTestService(t, pointer)
	if _, err := svc.Create(context.Background(), filepath.Join(root, "Mine")); err != nil {
		t.Fatal(err)
	}
	svc.Close(context.Background())

	pointer.choice = filepath.Join(root, "Other")
	again := newTestService(t, pointer)
	status := again.Status(context.Background())
	if status.HomePath != filepath.Join(root, "Mine") || status.State != memories.StateReady {
		t.Fatalf("status = %+v", status)
	}
	if _, err := os.Stat(filepath.Join(root, "Other")); !os.IsNotExist(err) {
		t.Fatal("a second store was created beside the configured one")
	}
}

// legacySession lays out one session's artifacts the way the app data
// directory holds them, with the rows the daemon's database has for it.
func legacySession(t *testing.T, dataDir, sessionID, title string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(dataDir, "artifacts", sessionID, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file := url.URL{Path: filepath.Join(dataDir, "ao.db")}
	db, err := sql.Open("sqlite", "file:"+file.EscapedPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS sessions (id TEXT PRIMARY KEY, project_id TEXT, harness TEXT NOT NULL DEFAULT '', display_name TEXT NOT NULL DEFAULT '', prompt TEXT NOT NULL DEFAULT '', artifact_dir TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS session_artifacts (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, path TEXT NOT NULL, registered_at TIMESTAMP, previous_paths TEXT NOT NULL DEFAULT '[]', created_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS session_artifact_versions (session_id TEXT NOT NULL, path TEXT NOT NULL, version INTEGER NOT NULL, sha256 TEXT NOT NULL, size INTEGER NOT NULL, content_type TEXT NOT NULL, mtime INTEGER NOT NULL, created_at TIMESTAMP NOT NULL, source TEXT NOT NULL DEFAULT 'agent', harness TEXT NOT NULL DEFAULT '', restored_from INTEGER NOT NULL DEFAULT 0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO sessions (id, project_id, display_name) VALUES (?, 'proj-1', ?)`, sessionID, title); err != nil {
		t.Fatal(err)
	}
}

func TestKeepSessionCopiesItsArtifactsOnceAndAgainWhenTheyChange(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	svc := newTestService(t, memories.FilePointer{Path: filepath.Join(root, "pointer.json")})
	dataDir := svc.cfg.DataDir
	legacySession(t, dataDir, "sess-1", "Landing page", map[string]string{"index.html": "<p>v1</p>", "assets/site.css": "p{}"})

	// No store chosen: nothing to keep them in, and that is not an error.
	if err := svc.KeepSession(ctx, "sess-1"); err != nil {
		t.Fatalf("KeepSession with no store = %v", err)
	}
	if _, err := svc.Create(ctx, filepath.Join(root, "Memories")); err != nil {
		t.Fatal(err)
	}
	if err := svc.KeepSession(ctx, "sess-1"); err != nil {
		t.Fatal(err)
	}
	store, _ := svc.Store(ctx)
	list, _ := store.List(ctx, memories.ListFilter{SessionID: "sess-1"})
	if len(list) != 1 || list[0].Title != "Landing page" || list[0].ScopeID != "proj-1" || len(list[0].Attachments) != 2 {
		t.Fatalf("kept memory = %+v", list)
	}

	// Again with nothing changed, then after an edit in the session folder.
	if err := svc.KeepSession(ctx, "sess-1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "artifacts", "sess-1", "index.html"), []byte("<p>v2</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.KeepSession(ctx, "sess-1"); err != nil {
		t.Fatal(err)
	}
	list, _ = store.List(ctx, memories.ListFilter{SessionID: "sess-1"})
	versions := map[string]int{}
	for _, a := range list[0].Attachments {
		versions[a.RelPath] = a.VersionCount
	}
	if len(list) != 1 || versions["index.html"] != 2 || versions["assets/site.css"] != 1 {
		t.Fatalf("after an edit: %d memories, versions %v", len(list), versions)
	}

	// The session's folder is deleted, as when the session is: the memory stays.
	if err := os.RemoveAll(filepath.Join(dataDir, "artifacts", "sess-1")); err != nil {
		t.Fatal(err)
	}
	if err := svc.KeepSession(ctx, "sess-1"); err != nil {
		t.Fatal(err)
	}
	if report, _ := store.Verify(ctx); len(report.Problems) != 0 || report.CurrentFiles != 2 {
		t.Fatalf("Verify after the session folder was deleted = %+v", report)
	}
}

func TestKeepSessionFailsWhenTheChosenStoreCannotBeReached(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	pointer := memories.FilePointer{Path: filepath.Join(root, "pointer.json")}
	svc := newTestService(t, pointer)
	if _, err := svc.Create(ctx, filepath.Join(root, "Drive", "Memories")); err != nil {
		t.Fatal(err)
	}
	dataDir := svc.cfg.DataDir
	legacySession(t, dataDir, "sess-1", "Report", map[string]string{"report.md": "only copy"})
	svc.Close(ctx)
	if err := os.Rename(filepath.Join(root, "Drive"), filepath.Join(root, "unplugged")); err != nil {
		t.Fatal(err)
	}

	again := New(Config{Pointer: pointer, DataDir: dataDir, RuntimeRoot: filepath.Join(root, "runtime")})
	t.Cleanup(func() { again.Close(ctx) })
	if err := again.KeepSession(ctx, "sess-1"); !errors.Is(err, memories.ErrUnavailable) {
		t.Fatalf("KeepSession with the store unplugged = %v, want ErrUnavailable so the delete is stopped", err)
	}
	if _, err := os.Stat(filepath.Join(root, "Drive")); !os.IsNotExist(err) {
		t.Fatal("an unreachable store was recreated")
	}
}
