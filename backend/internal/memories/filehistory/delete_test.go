package filehistory

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeletingASessionKeepsItsFilesAndHistory(t *testing.T) {
	h := newHarness(t)
	h.write("report.html", "<h1>v1</h1>")
	h.tick()
	h.tick()
	if len(h.versions("report.html")) != 1 || h.blobCount() != 1 {
		t.Fatalf("setup: versions=%d blobs=%d, want one captured version", len(h.versions("report.html")), h.blobCount())
	}

	if err := h.cap.DeleteSession(h.ctx, h.sess.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(h.dir, "report.html")); err != nil {
		t.Fatalf("the session's file is gone after the session was deleted: %v", err)
	}
	if vs := h.versions("report.html"); len(vs) != 1 {
		t.Fatalf("versions after the session was deleted = %+v, want the one recorded", vs)
	}
	memory, ok, err := h.mem.SessionMemory(h.ctx, h.sess.ID)
	if err != nil || !ok || len(memory.ID) == 0 {
		t.Fatalf("the session's memory is gone: ok=%v err=%v", ok, err)
	}
}

func TestTheUsersDeleteMovesTheMemoryToTheTrashAndDestroysNothing(t *testing.T) {
	h := newHarness(t)
	h.write("report.html", "<h1>v1</h1>")
	h.tick()
	h.tick()
	sum := h.versions("report.html")[0].SHA256
	memory, _, _ := h.mem.SessionMemory(h.ctx, h.sess.ID)

	if err := h.cap.DeleteSession(h.ctx, h.sess.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.rows.ClearSessionArtifacts(h.ctx, h.sess.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(h.dir); !os.IsNotExist(err) {
		t.Fatalf("the session folder is still in the library: %v", err)
	}
	if vs := h.versions("report.html"); len(vs) != 0 {
		t.Fatalf("a trashed memory still lists versions: %+v", vs)
	}
	if _, ok := h.blob(sum); !ok {
		t.Fatal("moving to the trash removed stored content")
	}
	// It is in the trash, whole, and comes back with its history.
	back, err := h.mem.Undelete(h.ctx, memory.ID)
	if err != nil || len(back.Attachments) != 1 || back.Attachments[0].VersionCount != 1 {
		t.Fatalf("Undelete = %+v, %v", back, err)
	}
	if data, err := os.ReadFile(filepath.Join(h.dir, "report.html")); err != nil || string(data) != "<h1>v1</h1>" {
		t.Fatalf("file after undelete = %q, %v", data, err)
	}
}

func TestDeleteVersionsRemovesOnePathAndKeepsSharedBlobs(t *testing.T) {
	h := newHarness(t)
	h.write("report.html", "<h1>v1</h1>")
	h.write("copy.html", "<h1>v1</h1>")
	h.tick()
	h.tick()
	h.write("report.html", "<h1>v2</h1>")
	h.tick()
	h.tick()
	if len(h.versions("report.html")) != 2 || h.blobCount() != 2 {
		t.Fatalf("setup: versions=%d blobs=%d, want 2 and 2", len(h.versions("report.html")), h.blobCount())
	}
	shared := h.versions("copy.html")[0].SHA256
	own := h.versions("report.html")[0].SHA256

	if err := os.Remove(filepath.Join(h.dir, "report.html")); err != nil {
		t.Fatal(err)
	}
	if err := h.cap.DeleteVersions(h.ctx, h.sess, "report.html"); err != nil {
		t.Fatal(err)
	}

	if vs := h.versions("report.html"); len(vs) != 0 {
		t.Fatalf("versions after delete = %+v, want none", vs)
	}
	if _, ok := h.blob(own); ok {
		t.Fatal("blob only report.html used is still stored")
	}
	if _, ok := h.blob(shared); !ok {
		t.Fatal("blob copy.html still uses was removed")
	}
	if vs := h.versions("copy.html"); len(vs) != 1 {
		t.Fatalf("copy.html versions = %d, want 1", len(vs))
	}
	h.tick()
	h.tick()
	if vs := h.versions("report.html"); len(vs) != 0 {
		t.Fatalf("versions after a later capture = %+v, want none", vs)
	}
}
