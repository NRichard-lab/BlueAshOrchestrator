package memories

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A file the user removed is no longer one of the session's files, even when
// its history is kept. If it stayed listed, a file renamed onto its path would
// be read as that file changed in place, and the path would keep the old
// history. A file that later appears at the path gets the row, and its history,
// back.
func TestRemovedSessionFileWithHistoryIsNotListedAndComesBackWithItsHistory(t *testing.T) {
	st := newSessionRows(t)
	ctx := context.Background()
	sess, err := st.session()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	if _, err := st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{Insert: []domain.SessionArtifactRecord{
		{ID: "id-b", Path: "b.html", File: domain.FileIdentity{Dev: 1, Ino: 2, Birth: 2, Generation: 7, ModTime: 99}, CreatedAt: now},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{
		SessionID: sess.ID, Path: "b.html", SHA256: "sha-b1", ContentType: "text/html", ModTime: now, CreatedAt: now,
	}, 50); err != nil {
		t.Fatal(err)
	}

	if err := st.RemoveSessionArtifact(ctx, sess.ID, "b.html"); err != nil {
		t.Fatal(err)
	}

	rows, err := st.ListSessionArtifacts(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("rows = %+v, want the removed file not listed", rows)
	}
	if history, err := st.ListSessionArtifactVersions(ctx, sess.ID, "b.html"); err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v; want the one version kept", history, err)
	}

	// A file appears at the path again.
	again := domain.FileIdentity{Dev: 1, Ino: 9, Birth: 9}
	if _, err := st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{Insert: []domain.SessionArtifactRecord{
		{ID: "id-new", Path: "b.html", File: again, CreatedAt: now},
	}}); err != nil {
		t.Fatal(err)
	}
	rows, err = st.ListSessionArtifacts(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "id-b" || rows[0].File != again || !rows[0].HasVersions || rows[0].RegisteredAt != nil {
		t.Fatalf("rows after the file came back = %+v, want the earlier row, its history, the new file, unregistered", rows)
	}
}

// The sequence the Linux file-history test walks through, without needing a
// file system that reports file identity: b.html is removed by the user and
// keeps its history, then a.html is renamed to b.html. The path must carry
// a.html's history, and b.html's old content is handed back for cleanup.
func TestRenameOntoARemovedFilesPathTakesThePathWithItsOwnHistory(t *testing.T) {
	st := newSessionRows(t)
	ctx := context.Background()
	sess, err := st.session()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	fileA, fileB := domain.FileIdentity{Dev: 1, Ino: 1, Birth: 1}, domain.FileIdentity{Dev: 1, Ino: 2, Birth: 2}
	if _, err := st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{Insert: []domain.SessionArtifactRecord{
		{ID: "id-a", Path: "a.html", File: fileA, CreatedAt: now},
		{ID: "id-b", Path: "b.html", File: fileB, CreatedAt: now},
	}}); err != nil {
		t.Fatal(err)
	}
	for path, sha := range map[string]string{"a.html": "sha-a", "b.html": "sha-b"} {
		if _, _, err := st.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{
			SessionID: sess.ID, Path: path, SHA256: sha, ContentType: "text/html", ModTime: now, CreatedAt: now,
		}, 50); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RemoveSessionArtifact(ctx, sess.ID, "b.html"); err != nil {
		t.Fatal(err)
	}

	// What rename detection sees: only a.html is a session file, and its file is
	// now at b.html, where no listed row holds the path.
	rows, err := st.ListSessionArtifacts(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Path != "a.html" {
		t.Fatalf("listed rows = %+v, want a.html only", rows)
	}
	freed, err := st.ApplySessionArtifactChanges(ctx, sess.ID, domain.SessionArtifactChanges{Move: []domain.SessionArtifactMove{
		{ID: "id-a", From: "a.html", To: "b.html", File: fileA, PreviousPaths: []string{"a.html"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(freed) != 1 || freed[0] != "sha-b" {
		t.Fatalf("freed content = %v, want the removed file's", freed)
	}
	history, err := st.ListSessionArtifactVersions(ctx, sess.ID, "b.html")
	if err != nil || len(history) != 1 || history[0].SHA256 != "sha-a" {
		t.Fatalf("b.html history = %+v, %v; want a.html's", history, err)
	}
	rows, err = st.ListSessionArtifacts(ctx, sess.ID)
	if err != nil || len(rows) != 1 || rows[0].ID != "id-a" || rows[0].Path != "b.html" {
		t.Fatalf("rows after the rename = %+v, %v", rows, err)
	}
}
