package memories

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A deleted file whose history is kept leaves a row that names no file. If the
// row went on naming the deleted file, a file renamed onto its path would be
// read as that file changed in place, and the path would keep the old history.
func TestRemovedSessionFileWithHistoryNamesNoFile(t *testing.T) {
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
	if len(rows) != 1 || rows[0].Path != "b.html" || !rows[0].HasVersions {
		t.Fatalf("rows = %+v, want the row kept for its history", rows)
	}
	if rows[0].File != (domain.FileIdentity{}) {
		t.Fatalf("the kept row still names a file: %+v", rows[0].File)
	}
	if history, err := st.ListSessionArtifactVersions(ctx, sess.ID, "b.html"); err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v; want the one version kept", history, err)
	}
}
