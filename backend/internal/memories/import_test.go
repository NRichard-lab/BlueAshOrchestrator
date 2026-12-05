package memories

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// legacyData is a throwaway app data directory laid out the way the artifact
// feature left it: artifacts/<session>/ with a .versions blob store, ao.db with
// the artifact tables, and share-links.json.
type legacyData struct {
	t   *testing.T
	dir string
}

const legacySchema = `
CREATE TABLE sessions (id TEXT PRIMARY KEY, project_id TEXT, harness TEXT NOT NULL DEFAULT '', display_name TEXT NOT NULL DEFAULT '',
  prompt TEXT NOT NULL DEFAULT '', artifact_dir TEXT NOT NULL DEFAULT '');
CREATE TABLE session_artifacts (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, path TEXT NOT NULL, registered_at TIMESTAMP,
  previous_paths TEXT NOT NULL DEFAULT '[]', created_at TIMESTAMP NOT NULL, UNIQUE (session_id, path));
CREATE TABLE session_artifact_versions (session_id TEXT NOT NULL, path TEXT NOT NULL, version INTEGER NOT NULL, sha256 TEXT NOT NULL,
  size INTEGER NOT NULL, content_type TEXT NOT NULL, mtime INTEGER NOT NULL, created_at TIMESTAMP NOT NULL,
  source TEXT NOT NULL DEFAULT 'agent', harness TEXT NOT NULL DEFAULT '', restored_from INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (session_id, path, version));`

func newLegacyData(t *testing.T) *legacyData {
	t.Helper()
	d := &legacyData{t: t, dir: filepath.Join(t.TempDir(), "data")}
	if err := os.MkdirAll(filepath.Join(d.dir, "artifacts"), 0o700); err != nil {
		t.Fatal(err)
	}
	d.exec(legacySchema)
	return d
}

func (d *legacyData) exec(query string, args ...any) {
	d.t.Helper()
	file := url.URL{Path: filepath.Join(d.dir, "ao.db")}
	db, err := sql.Open("sqlite", "file:"+file.EscapedPath()+"?_pragma=journal_mode(WAL)")
	if err != nil {
		d.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		d.t.Fatal(err)
	}
}

func (d *legacyData) session(id, project, name string) {
	var p any
	if project != "" {
		p = project
	}
	d.exec(`INSERT INTO sessions (id, project_id, harness, display_name) VALUES (?, ?, 'claude-code', ?)`, id, p, name)
}

// file writes the current file of an artifact.
func (d *legacyData) file(session, rel, body string) {
	d.t.Helper()
	p := filepath.Join(d.dir, "artifacts", session, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// version records a version row and its blob.
func (d *legacyData) version(session, rel string, n int, body, source string) {
	d.t.Helper()
	sha := sum([]byte(body))
	blob := filepath.Join(d.dir, "artifacts", session, ".versions", "blobs", sha[:2], sha)
	if err := os.MkdirAll(filepath.Dir(blob), 0o700); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(blob, []byte(body), 0o600); err != nil {
		d.t.Fatal(err)
	}
	created := time.Date(2026, 11, 1, 10, n, 0, 0, time.UTC)
	d.exec(`INSERT INTO session_artifact_versions (session_id, path, version, sha256, size, content_type, mtime, created_at, source, harness)
		VALUES (?, ?, ?, ?, ?, 'text/plain', ?, ?, ?, 'claude-code')`, session, rel, n, sha, len(body), created.UnixNano(), created.Format(time.RFC3339Nano), source)
}

func (d *legacyData) artifact(id, session, rel string, registered bool, previous ...string) {
	var reg any
	if registered {
		reg = "2026-11-01T10:00:00Z"
	}
	prev, _ := json.Marshal(previous)
	if previous == nil {
		prev = []byte("[]")
	}
	d.exec(`INSERT INTO session_artifacts (id, session_id, path, registered_at, previous_paths, created_at) VALUES (?, ?, ?, ?, ?, '2026-11-01T10:00:00Z')`, id, session, rel, reg, string(prev))
}

// snapshot hashes every file under the legacy directory, so a test can prove
// the import changed nothing there.
func (d *legacyData) snapshot() map[string]string {
	d.t.Helper()
	out := map[string]string{}
	for _, p := range tree(d.t, d.dir) {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			h, err := hashFile(p)
			if err != nil {
				d.t.Fatal(err)
			}
			out[p] = h
		}
	}
	return out
}

func sameSnapshot(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func seedLegacy(t *testing.T) *legacyData {
	d := newLegacyData(t)
	d.session("sess-a", "proj-1", "Quarterly report")
	d.session("sess-b", "", "")
	d.artifact("11111111-1111-4111-8111-111111111111", "sess-a", "report.html", true, "draft.html")
	d.artifact("22222222-2222-4222-8222-222222222222", "sess-a", "notes/scratch.md", false)
	d.version("sess-a", "report.html", 3, "<p>v3</p>", "agent") // versions 1 and 2 were pruned long ago
	d.version("sess-a", "report.html", 4, "<p>v4 user edit</p>", "user")
	d.version("sess-a", "report.html", 5, "<p>current</p>", "agent")
	d.file("sess-a", "report.html", "<p>current</p>")
	d.file("sess-a", "notes/scratch.md", "# scratch\n")
	d.file("sess-a", "Logo.icon/assets/layer.png", "\x89PNG")
	d.file("sess-b", "ümläut 日本語.txt", "unicode")
	d.file("sess-b", "empty.bin", "")
	links := map[string]any{
		`["https://cloud.example","sess-a","","11111111-1111-4111-8111-111111111111"]`: map[string]string{"shareId": "share-by-id", "url": "https://cloud.example/s/1", "access": "anyone", "fingerprint": "fp1"},
		`["https://cloud.example","sess-b","ümläut 日本語.txt"]`:                          map[string]string{"shareId": "share-by-path", "url": "https://cloud.example/s/2"},
		`["https://cloud.example","sess-gone","","no-such-artifact"]`:                  map[string]string{"shareId": "orphan", "url": "https://cloud.example/s/3"},
	}
	data, _ := json.Marshal(links)
	if err := os.WriteFile(filepath.Join(d.dir, "share-links.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestImportCopiesFilesHistoryAndShareLinksWithoutTouchingTheSource(t *testing.T) {
	ctx := context.Background()
	d := seedLegacy(t)
	l := newLab(t)
	s := l.create("Memories")
	before := d.snapshot()

	report, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != "complete" || report.Sessions != 2 || report.FilesImported != 5 || report.VersionsImported != 3 || report.ShareLinksImported != 2 || len(report.Failures) != 0 {
		t.Fatalf("report = %+v", report)
	}
	if !sameSnapshot(before, d.snapshot()) {
		t.Fatal("the import changed the legacy data directory")
	}
	if _, err := os.Stat(report.ReportPath); err != nil {
		t.Fatalf("no report file: %v", err)
	}

	list, _ := s.List(ctx, ListFilter{SessionID: "sess-a"})
	if len(list) != 1 || list[0].Title != "Quarterly report" || list[0].ScopeKind != ScopeProject || list[0].ScopeID != "proj-1" || list[0].OriginKind != OriginImport {
		t.Fatalf("memory for sess-a = %+v", list)
	}
	// The attachment keeps the artifact id, its earlier names, its history and its numbering.
	a, err := s.Attachment(ctx, "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	if a.RelPath != "report.html" || !a.Registered || len(a.PreviousPaths) != 1 || a.PreviousPaths[0] != "draft.html" || a.SHA256 != sum([]byte("<p>current</p>")) {
		t.Fatalf("attachment = %+v", a)
	}
	versions, _ := s.Versions(ctx, a.ID)
	if len(versions) != 3 || versions[0].Version != 5 || versions[2].Version != 3 || versions[1].Source != SourceUser || versions[0].Harness != "claude-code" {
		t.Fatalf("history = %+v", versions)
	}
	if !versions[2].CreatedAt.Equal(time.Date(2026, 11, 1, 10, 3, 0, 0, time.UTC)) {
		t.Fatalf("version date = %s", versions[2].CreatedAt)
	}
	rc, _, err := s.OpenVersion(ctx, a.ID, 4)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := io.ReadAll(rc)
	rc.Close()
	if string(old) != "<p>v4 user edit</p>" {
		t.Fatalf("version 4 = %q", old)
	}
	if scratch, _ := s.Attachment(ctx, "22222222-2222-4222-8222-222222222222"); scratch.Registered {
		t.Fatal("an unregistered file was imported as a deliverable")
	}

	links, _ := s.ShareLinks(ctx, "https://cloud.example")
	byShare := map[string]ShareLink{}
	for _, link := range links {
		byShare[link.ShareID] = link
	}
	if got := byShare["share-by-id"]; got.AttachmentID != a.ID || got.Access != "anyone" || got.PublishedFingerprint != "fp1" || got.URL != "https://cloud.example/s/1" {
		t.Fatalf("id-keyed share link = %+v", got)
	}
	unicode, err := s.LegacyAttachment(ctx, "sess-b", "ümläut 日本語.txt")
	if err != nil || byShare["share-by-path"].AttachmentID != unicode.ID {
		t.Fatalf("path-keyed share link = %+v (attachment %+v, %v)", byShare["share-by-path"], unicode, err)
	}

	if verify, err := s.Verify(ctx); err != nil || len(verify.Problems) != 0 || verify.CurrentFiles != 5 {
		t.Fatalf("Verify = %+v, %v", verify, err)
	}
}

func TestImportTwiceAddsNothing(t *testing.T) {
	ctx := context.Background()
	d := seedLegacy(t)
	l := newLab(t)
	s := l.create("Memories")
	if _, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir}); err != nil {
		t.Fatal(err)
	}
	first, _ := s.Stats(ctx)

	again, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir})
	if err != nil {
		t.Fatal(err)
	}
	if again.FilesImported != 0 || again.FilesAlreadyImported != 5 || again.VersionsImported != 0 || again.MemoriesCreated != 0 {
		t.Fatalf("second run = %+v", again)
	}
	if second, _ := s.Stats(ctx); second != first {
		t.Fatalf("stats changed from %+v to %+v", first, second)
	}

	// A file that changed at the source since the first run is imported as a new version.
	d.file("sess-b", "empty.bin", "no longer empty")
	third, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir})
	if err != nil || third.FilesImported != 1 || third.FilesAlreadyImported != 4 {
		t.Fatalf("third run = %+v, %v", third, err)
	}
	changed, _ := s.LegacyAttachment(ctx, "sess-b", "empty.bin")
	if changed.VersionCount != 2 || changed.SHA256 != sum([]byte("no longer empty")) {
		t.Fatalf("changed file = %+v", changed)
	}
}

func TestInterruptedImportResumes(t *testing.T) {
	d := seedLegacy(t)
	l := newLab(t)
	s := l.create("Memories")
	ctx, cancel := context.WithCancel(context.Background())
	report, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir, Progress: func(done, _ int) {
		if done == 1 {
			cancel() // the app is closed after the first session
		}
	}})
	if !errors.Is(err, context.Canceled) || report.Status != "failed" {
		t.Fatalf("interrupted run = %+v, %v", report, err)
	}
	if runs, _ := s.ImportRuns(context.Background()); len(runs) != 1 || runs[0].Status != "failed" {
		t.Fatalf("interrupted run not recorded: %+v", runs)
	}

	resumed, err := s.ImportArtifacts(context.Background(), ImportOptions{DataDir: d.dir})
	if err != nil || resumed.Status != "complete" {
		t.Fatalf("resumed run = %+v, %v", resumed, err)
	}
	if resumed.FilesAlreadyImported != 3 || resumed.FilesImported != 2 {
		t.Fatalf("resumed run copied %d and skipped %d", resumed.FilesImported, resumed.FilesAlreadyImported)
	}
	stats, _ := s.Stats(context.Background())
	if stats.Memories != 2 || stats.Attachments != 5 {
		t.Fatalf("stats after resume = %+v", stats)
	}
	if verify, _ := s.Verify(context.Background()); len(verify.Problems) != 0 {
		t.Fatalf("Verify after resume: %v", verify.Problems)
	}
}

func TestImportWithALostDatabaseRecoversTheFiles(t *testing.T) {
	ctx := context.Background()
	d := seedLegacy(t)
	for _, name := range []string{"ao.db", "ao.db-wal", "ao.db-shm"} {
		_ = os.Remove(filepath.Join(d.dir, name))
	}
	l := newLab(t)
	s := l.create("Memories")
	report, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir})
	if err != nil {
		t.Fatal(err)
	}
	if report.FilesImported != 5 || len(report.Recovered) != 2 || !strings.Contains(report.CatalogNote, "files only") {
		t.Fatalf("report = %+v", report)
	}
	// Stored versions are kept as content even though nothing describes them any more.
	if len(report.UnattributedVersions) != 2 {
		t.Fatalf("unattributed versions = %v", report.UnattributedVersions)
	}
	if _, err := os.Stat(s.blobPath(sum([]byte("<p>v4 user edit</p>")))); err != nil {
		t.Fatalf("an earlier version was not kept: %v", err)
	}
	list, _ := s.List(ctx, ListFilter{ScopeKind: ScopeUser, ScopeID: recoveredScope})
	if len(list) != 2 || !strings.HasPrefix(list[0].Title, "Recovered: ") {
		t.Fatalf("recovered memories = %+v", list)
	}
}

func TestImportReportsADamagedVersionAndKeepsGoing(t *testing.T) {
	ctx := context.Background()
	d := seedLegacy(t)
	sha := sum([]byte("<p>v3</p>"))
	if err := os.WriteFile(filepath.Join(d.dir, "artifacts", "sess-a", ".versions", "blobs", sha[:2], sha), []byte("bit rot"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := newLab(t)
	s := l.create("Memories")
	report, err := s.ImportArtifacts(ctx, ImportOptions{DataDir: d.dir})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != "incomplete" || len(report.Failures) != 1 || report.Failures[0].Path != "report.html" || !strings.Contains(report.Failures[0].Error, "version 3") {
		t.Fatalf("report = %+v", report)
	}
	if report.FilesImported != 5 || report.VersionsImported != 2 {
		t.Fatalf("the rest was not imported: %+v", report)
	}
	if _, err := os.Stat(s.blobPath(sum([]byte("bit rot")))); !os.IsNotExist(err) {
		t.Fatal("damaged content was stored")
	}
}

func TestImportRefusesAHomeInsideItsSource(t *testing.T) {
	d := seedLegacy(t)
	pointer := FilePointer{Path: filepath.Join(t.TempDir(), "pointer.json")}
	s, err := Create(context.Background(), pointer, filepath.Join(d.dir, "memories"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ImportArtifacts(context.Background(), ImportOptions{DataDir: d.dir}); !errors.Is(err, ErrReservedLocation) {
		t.Fatalf("import into a home inside the source = %v", err)
	}
}
