package memories

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// These are the row semantics the session file tracker relies on: one row per
// path, registration order, renames that keep an artifact's id and history,
// and the all-or-nothing change set a scan applies. They ran against the app
// database before session files became memories; the same cases run here
// against the Memories catalog.

type sessionRows struct {
	SessionFiles
	store *Store
	n     int
}

type testSession struct{ ID domain.SessionID }

func newSessionRows(t *testing.T) *sessionRows {
	t.Helper()
	root := t.TempDir()
	store, err := Create(context.Background(), FilePointer{Path: filepath.Join(root, "pointer.json")}, filepath.Join(root, "Memories"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &sessionRows{SessionFiles: SessionFilesIn(store, filepath.Join(root, "data"), nil), store: store}
}

func (r *sessionRows) session() (testSession, error) {
	r.n++
	return testSession{ID: domain.SessionID(fmt.Sprintf("sess-%d", r.n))}, nil
}

func artifactRegistrations(paths ...string) []domain.SessionArtifactRegistration {
	out := make([]domain.SessionArtifactRegistration, 0, len(paths))
	for _, path := range paths {
		out = append(out, domain.SessionArtifactRegistration{Path: path})
	}
	return out
}

func TestSessionFilesRegistration(t *testing.T) {
	st := newSessionRows(t)
	ctx := context.Background()
	sess, err := st.session()
	if err != nil {
		t.Fatal(err)
	}
	read := func() []string {
		t.Helper()
		rows, err := st.ListSessionArtifactsForSessions(ctx, []domain.SessionID{sess.ID})
		if err != nil {
			t.Fatal(err)
		}
		return registeredPaths(rows[sess.ID])
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("new session paths = %v, want none", got)
	}
	first := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	got, found, err := st.AddSessionArtifacts(ctx, sess.ID, artifactRegistrations("z.html", "b.md", "z.html"), first)
	if err != nil || !found || !slices.Equal(got, []string{"b.md", "z.html"}) {
		t.Fatalf("add = %v, %v, %v", got, found, err)
	}
	// Adding a path again keeps its row, and so its place: oldest first.
	got, _, err = st.AddSessionArtifacts(ctx, sess.ID, artifactRegistrations("a.md", "b.md"), first.Add(time.Minute))
	if err != nil || !slices.Equal(got, []string{"b.md", "z.html", "a.md"}) {
		t.Fatalf("add again = %v, %v", got, err)
	}
	if err := st.RemoveSessionArtifact(ctx, sess.ID, "z.html"); err != nil {
		t.Fatal(err)
	}
	if got := read(); !slices.Equal(got, []string{"a.md", "b.md"}) {
		t.Fatalf("after remove = %v", got)
	}
	if err := st.ClearSessionArtifacts(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("after clear = %v", got)
	}
}

func TestSessionFilesAreReadPerSession(t *testing.T) {
	st := newSessionRows(t)
	ctx := context.Background()
	one, _ := st.session()
	two, err := st.session()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddSessionArtifacts(ctx, one.ID, artifactRegistrations("a.md"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddSessionArtifacts(ctx, two.ID, artifactRegistrations("b.md"), time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListSessionArtifactsForSessions(ctx, []domain.SessionID{one.ID, two.ID, "missing"})
	if err != nil || len(got) != 2 || !slices.Equal(registeredPaths(got[one.ID]), []string{"a.md"}) || !slices.Equal(registeredPaths(got[two.ID]), []string{"b.md"}) {
		t.Fatalf("rows = %v, %v", got, err)
	}
}

func registeredPaths(rows []domain.SessionArtifactRecord) []string {
	var paths []string
	for _, row := range rows {
		if row.RegisteredAt != nil {
			paths = append(paths, row.Path)
		}
	}
	return paths
}

// Registration is one row per path, so nothing bounds how many files a session
// can register in total.
func TestSessionFilesHaveNoSessionLimit(t *testing.T) {
	st := newSessionRows(t)
	ctx := context.Background()
	sess, err := st.session()
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 3*domain.MaxArtifactRegistrationPaths)
	for i := range paths {
		paths[i] = fmt.Sprintf("f%d.md", i)
	}
	got, _, err := st.AddSessionArtifacts(ctx, sess.ID, artifactRegistrations(paths...), time.Now())
	if err != nil || len(got) != len(paths) {
		t.Fatalf("registered %d of %d, %v", len(got), len(paths), err)
	}
}

// A rename moves an artifact's row and its versions to the new path, keeping
// its ID; artifacts that take each other's paths do not collide on one.
func TestSessionFileChangesMoveRowsAndVersions(t *testing.T) {
	st := newSessionRows(t)
	ctx := context.Background()
	sess, err := st.session()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	file := func(n uint64) domain.FileIdentity { return domain.FileIdentity{Dev: 1, Ino: n, Birth: int64(n)} }
	if _, err := st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{Insert: []domain.SessionArtifactRecord{
		{ID: "id-a", Path: "a.html", File: file(1), CreatedAt: now},
		{ID: "id-b", Path: "b.html", File: file(2), CreatedAt: now},
		{ID: "id-gone", Path: "gone.html", CreatedAt: now},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddSessionArtifacts(ctx, sess.ID, artifactRegistrations("a.html"), now); err != nil {
		t.Fatal(err)
	}
	version := func(path, sha string) {
		t.Helper()
		if _, _, err := st.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{
			SessionID: sess.ID, Path: path, SHA256: sha, ContentType: "text/html", ModTime: now, CreatedAt: now,
		}, 50); err != nil {
			t.Fatal(err)
		}
	}
	version("a.html", "sha-a1")
	version("a.html", "sha-a2")
	version("b.html", "sha-b1")
	version("gone.html", "sha-gone")

	// a and b swap paths, and c.html, once a file that is gone, takes nothing.
	freed, err := st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{Move: []domain.SessionArtifactMove{
		{ID: "id-a", From: "a.html", To: "b.html", File: file(1), PreviousPaths: []string{"a.html"}},
		{ID: "id-b", From: "b.html", To: "a.html", File: file(2), PreviousPaths: []string{"b.html"}},
	}})
	if err != nil || len(freed) != 0 {
		t.Fatalf("swap: freed=%v err=%v", freed, err)
	}
	rows, err := st.ListSessionArtifacts(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]domain.SessionArtifactRecord{}
	for _, row := range rows {
		byID[row.ID] = row
	}
	if a := byID["id-a"]; a.Path != "b.html" || a.RegisteredAt == nil || !slices.Equal(a.PreviousPaths, []string{"a.html"}) {
		t.Fatalf("a after the swap = %+v", a)
	}
	if b := byID["id-b"]; b.Path != "a.html" || b.RegisteredAt != nil {
		t.Fatalf("b after the swap = %+v", b)
	}
	shas := func(path string) []string {
		t.Helper()
		vs, err := st.ListSessionArtifactVersions(ctx, sess.ID, path)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, v := range vs {
			out = append(out, v.SHA256)
		}
		return out
	}
	if got := shas("b.html"); !slices.Equal(got, []string{"sha-a2", "sha-a1"}) {
		t.Fatalf("versions at b.html = %v, want a's", got)
	}
	if got := shas("a.html"); !slices.Equal(got, []string{"sha-b1"}) {
		t.Fatalf("versions at a.html = %v, want b's", got)
	}

	// A move onto the path of a file that was gone drops that row and its
	// history, and returns the history's blobs.
	freed, err = st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{
		Drop: []domain.SessionArtifactFileUpdate{{ID: "id-gone", Path: "gone.html"}},
		Move: []domain.SessionArtifactMove{{ID: "id-a", From: "b.html", To: "gone.html", File: file(1), PreviousPaths: []string{"a.html", "b.html"}}},
	})
	if err != nil || !slices.Equal(freed, []string{"sha-gone"}) {
		t.Fatalf("move onto a gone file: freed=%v err=%v", freed, err)
	}
	if got := shas("gone.html"); !slices.Equal(got, []string{"sha-a2", "sha-a1"}) {
		t.Fatalf("versions at gone.html = %v", got)
	}

	// Changes planned from rows that have changed since apply nothing.
	_, err = st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{
		Insert: []domain.SessionArtifactRecord{{ID: "id-new", Path: "new.html", CreatedAt: now}},
		Move:   []domain.SessionArtifactMove{{ID: "id-a", From: "b.html", To: "c.html"}},
	})
	if !errors.Is(err, domain.ErrSessionArtifactsChanged) {
		t.Fatalf("stale move err = %v", err)
	}
	if rows, _ := st.ListSessionArtifacts(ctx, sess.ID); len(rows) != 2 {
		t.Fatalf("rows after a stale move = %+v", rows)
	}
}

// A move onto a gone registered artifact's path takes its registration, and a
// gone file is forgotten only when it was never registered nor versioned.
func TestSessionFileChangesMoveOntoADroppedPathAndForget(t *testing.T) {
	st := newSessionRows(t)
	ctx := context.Background()
	sess, err := st.session()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	if _, err := st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{Insert: []domain.SessionArtifactRecord{
		{ID: "id-draft", Path: "draft.html", CreatedAt: now},
		{ID: "id-report", Path: "report.html", CreatedAt: now},
		{ID: "id-tmp", Path: "page.tmp", CreatedAt: now},
		{ID: "id-kept", Path: "kept.md", CreatedAt: now},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{
		SessionID: sess.ID, Path: "kept.md", SHA256: "sha-kept", ContentType: "text/markdown", ModTime: now, CreatedAt: now,
	}, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{
		Drop:   []domain.SessionArtifactFileUpdate{{ID: "id-report", Path: "report.html"}},
		Move:   []domain.SessionArtifactMove{{ID: "id-draft", From: "draft.html", To: "report.html", PreviousPaths: []string{"draft.html"}}},
		Forget: []domain.SessionArtifactFileUpdate{{ID: "id-tmp", Path: "page.tmp"}, {ID: "id-kept", Path: "kept.md"}},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListSessionArtifacts(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]domain.SessionArtifactRecord{}
	for _, row := range rows {
		byPath[row.Path] = row
	}
	if report := byPath["report.html"]; report.ID != "id-draft" || report.RegisteredAt != nil || report.HasVersions {
		t.Fatalf("report.html = %+v, want draft's artifact, unregistered and with no history", report)
	}
	if _, ok := byPath["page.tmp"]; ok {
		t.Fatal("an unregistered file with no history was kept")
	}
	// A scan reads which rows have history, so it can keep them at their path.
	if kept, ok := byPath["kept.md"]; !ok || kept.ID != "id-kept" || !kept.HasVersions {
		t.Fatalf("a file with history was forgotten or not marked: %+v", rows)
	}
}

// A session's files are one memory: listed with it, searchable, and still
// there when the user has moved the memory to the trash and taken it back.
func TestSessionFilesAreAMemory(t *testing.T) {
	st := newSessionRows(t)
	ctx := context.Background()
	sess, _ := st.session()
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	if _, _, err := st.AddSessionArtifacts(ctx, sess.ID, artifactRegistrations("report.html"), now); err != nil {
		t.Fatal(err)
	}
	// Real content in the store's blob area, as the capturer leaves it.
	var shas []string
	for _, body := range []string{"<p>one</p>", "<p>two</p>", "<p>three</p>"} {
		sha := sum([]byte(body))
		shas = append(shas, sha)
		if err := os.MkdirAll(filepath.Dir(st.store.blobPath(sha)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.store.blobPath(sha), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, sha := range shas {
		v, pruned, err := st.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{SessionID: sess.ID, Path: "report.html", SHA256: sha, Size: 10, ModTime: now, CreatedAt: now}, 2)
		if err != nil || v.Version != int64(i+1) {
			t.Fatalf("append %s = %+v, %v", sha, v, err)
		}
		// Only the two newest are kept; the oldest is handed back to be cleaned up.
		if want := map[int][]string{2: {shas[0]}}[i]; !slices.Equal(pruned, want) {
			t.Fatalf("pruned after %s = %v, want %v", sha, pruned, want)
		}
	}
	memory, ok, err := st.store.SessionMemory(ctx, sess.ID)
	if err != nil || !ok || memory.OriginSessionID != string(sess.ID) || memory.Folder != SessionFolder(string(sess.ID)) {
		t.Fatalf("session memory = %+v, ok=%v, err=%v", memory, ok, err)
	}
	if got := st.store.memoryDir(memory); got != st.store.SessionDir(string(sess.ID)) {
		t.Fatalf("memory folder = %s, want the session's folder %s", got, st.store.SessionDir(string(sess.ID)))
	}
	latest, err := st.ListLatestSessionArtifactVersions(ctx, sess.ID)
	if err != nil || len(latest) != 1 || latest[0].SHA256 != shas[2] || latest[0].Version != 3 {
		t.Fatalf("latest = %+v, %v", latest, err)
	}
	if n, _ := st.CountSessionArtifactVersionsBySHA(ctx, "another-session", shas[2]); n != 1 {
		t.Fatalf("content in use is counted per session, not across the store: %d", n)
	}

	// The user deletes the session's files: the memory goes to the trash, whole.
	if err := st.ClearSessionArtifacts(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if rows, _ := st.ListSessionArtifacts(ctx, sess.ID); len(rows) != 0 {
		t.Fatalf("a trashed memory still lists files: %+v", rows)
	}
	back, err := st.store.Undelete(ctx, memory.ID)
	if err != nil || back.ID != memory.ID {
		t.Fatalf("Undelete = %+v, %v", back, err)
	}
	if vs, _ := st.ListSessionArtifactVersions(ctx, sess.ID, "report.html"); len(vs) != 2 {
		t.Fatalf("history after taking the memory back = %+v", vs)
	}

	// Files written after the memory was trashed start a new one in the same folder.
	if err := st.ClearSessionArtifacts(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddSessionArtifacts(ctx, sess.ID, artifactRegistrations("fresh.md"), now); err != nil {
		t.Fatal(err)
	}
	fresh, ok, err := st.store.SessionMemory(ctx, sess.ID)
	if err != nil || !ok || fresh.ID == memory.ID {
		t.Fatalf("memory after trash = %+v, ok=%v, err=%v; want a new one", fresh, ok, err)
	}
	if _, err := st.store.Undelete(ctx, memory.ID); err == nil {
		t.Log("the trashed memory was taken back beside the new one")
	}
}

func TestSessionFilesNeedAWritableStore(t *testing.T) {
	st := newSessionRows(t)
	ctx := context.Background()
	sess, _ := st.session()
	unavailable := SessionFiles{Open: func(context.Context) (*Store, error) { return nil, ErrUnavailable }, Ensure: st.Ensure}
	if _, _, err := unavailable.AddSessionArtifacts(ctx, sess.ID, artifactRegistrations("a.md"), time.Now()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("registering with no store = %v, want ErrUnavailable", err)
	}
	if _, _, err := unavailable.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{SessionID: sess.ID, Path: "a.md", SHA256: "sha"}, 50); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("recording a version with no store = %v, want ErrUnavailable", err)
	}
	// Reads of a session that has no memory find nothing, and create nothing.
	if rows, err := st.ListSessionArtifacts(ctx, sess.ID); err != nil || len(rows) != 0 {
		t.Fatalf("rows = %v, %v", rows, err)
	}
	if _, ok, _ := st.store.SessionMemory(ctx, sess.ID); ok {
		t.Fatal("reading a session's files created its memory")
	}
}
