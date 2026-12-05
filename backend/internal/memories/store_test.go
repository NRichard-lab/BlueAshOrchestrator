package memories

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// lab is a throwaway user: a pointer file and room for homes, all under the
// test's temp dir. No test here reads or writes the real per-user pointer.
type lab struct {
	t       *testing.T
	root    string
	pointer FilePointer
}

func newLab(t *testing.T) *lab {
	t.Helper()
	root := t.TempDir()
	return &lab{t: t, root: root, pointer: FilePointer{Path: filepath.Join(root, "pointer", "memories-location.json")}}
}

func (l *lab) create(name string) *Store {
	l.t.Helper()
	s, err := Create(context.Background(), l.pointer, filepath.Join(l.root, name), nil)
	if err != nil {
		l.t.Fatalf("Create: %v", err)
	}
	l.t.Cleanup(func() { _ = s.Close() })
	return s
}

func (l *lab) memory(s *Store, title string) Memory {
	l.t.Helper()
	m, err := s.CreateMemory(context.Background(), NewMemory{ScopeKind: ScopeProject, ScopeID: "demo", Title: title, OriginKind: OriginAgent, OriginSessionID: "sess-1"})
	if err != nil {
		l.t.Fatalf("CreateMemory: %v", err)
	}
	return m
}

func sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func add(t *testing.T, s *Store, memoryID, rel string, data []byte) Attachment {
	t.Helper()
	a, err := s.AddFile(context.Background(), memoryID, FileInput{RelPath: rel, Content: bytes.NewReader(data), Source: SourceAgent})
	if err != nil {
		t.Fatalf("AddFile %s: %v", rel, err)
	}
	return a
}

// tree lists every path under dir, so a test can prove nothing was created.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err == nil && p != dir {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func TestUnconfiguredStoreIsOffAndCreatesNothing(t *testing.T) {
	l := newLab(t)
	status := Inspect(l.pointer)
	if status.State != StateUnconfigured {
		t.Fatalf("state = %s, want unconfigured", status.State)
	}
	if _, err := Open(context.Background(), l.pointer); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Open without a pointer = %v, want ErrUnavailable", err)
	}
	if got := tree(t, l.root); len(got) != 0 {
		t.Fatalf("inspecting or opening created %v", got)
	}
}

func TestCreateThenReopenFindsTheSameStore(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	id, home := s.ID(), s.Home()
	m := l.memory(s, "Quarterly report")
	add(t, s, m.ID, "report.md", []byte("# kept\n"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// A new process, as after a reinstall: only the pointer and the folder remain.
	status := Inspect(l.pointer)
	if status.State != StateReady || status.StoreID != id || status.HomePath != home {
		t.Fatalf("status after reopen = %+v", status)
	}
	again, err := Open(context.Background(), l.pointer)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	list, err := again.List(context.Background(), ListFilter{})
	if err != nil || len(list) != 1 || list[0].Title != "Quarterly report" || len(list[0].Attachments) != 1 {
		t.Fatalf("reopened store lists %+v (err %v)", list, err)
	}
	for _, name := range []string{MarkerName, readmeName, "catalog/memories.db", "library", "versions/blobs", "trash", "hindsight", "logs"} {
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(name))); err != nil {
			t.Errorf("home is missing %s: %v", name, err)
		}
	}
}

func TestReservedLocationsAreRejected(t *testing.T) {
	l := newLab(t)
	install := filepath.Join(l.root, "Program Files", "App")
	data := filepath.Join(install, "data")
	temp := filepath.Join(l.root, "Temp")
	reserved := []Reserved{{What: "the install folder", Path: install}, {What: "the app data folder", Path: data}, {What: "the temporary folder", Path: temp}}
	for name, path := range map[string]string{
		"is the install folder":       install,
		"inside the install folder":   filepath.Join(install, "Memories"),
		"inside the data folder":      filepath.Join(data, "memories"),
		"contains the install folder": filepath.Join(l.root, "Program Files"),
		"inside temp":                 filepath.Join(temp, "x", "Memories"),
		"different case, same folder": strings.ToUpper(filepath.Join(install, "Memories")),
	} {
		if name == "different case, same folder" && fold("A") == "A" {
			continue // case-sensitive filesystem: that really is another folder
		}
		if _, err := Create(context.Background(), l.pointer, path, reserved); !errors.Is(err, ErrReservedLocation) {
			t.Errorf("%s: Create(%s) = %v, want ErrReservedLocation", name, path, err)
		}
		if _, err := Locate(l.pointer, path, reserved); !errors.Is(err, ErrReservedLocation) {
			t.Errorf("%s: Locate(%s) = %v, want ErrReservedLocation", name, path, err)
		}
	}
	if _, err := Create(context.Background(), l.pointer, "relative/path", reserved); err == nil {
		t.Error("a relative path was accepted")
	}
	if _, ok, _ := l.pointer.Read(); ok {
		t.Error("a rejected location still wrote the pointer")
	}
	if _, err := os.Stat(install); !os.IsNotExist(err) {
		t.Error("a rejected location created folders")
	}
}

func TestMissingFolderBlocksAndCreatesNothing(t *testing.T) {
	l := newLab(t)
	s := l.create("Drive/Memories")
	home := s.Home()
	_ = s.Close()
	// The drive goes away.
	parked := filepath.Join(l.root, "unplugged")
	if err := os.Rename(filepath.Join(l.root, "Drive"), parked); err != nil {
		t.Fatal(err)
	}
	before, _, _ := l.pointer.Read()

	status := Inspect(l.pointer)
	if status.State != StateMissing {
		t.Fatalf("state = %s (%s), want missing", status.State, status.Reason)
	}
	if _, err := Open(context.Background(), l.pointer); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Open = %v, want ErrUnavailable", err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("a missing store was replaced by a new folder")
	}
	if after, _, _ := l.pointer.Read(); after != before {
		t.Fatalf("pointer changed from %+v to %+v", before, after)
	}
	// Reconnecting the drive restores service with nothing lost.
	if err := os.Rename(parked, filepath.Join(l.root, "Drive")); err != nil {
		t.Fatal(err)
	}
	if got := Inspect(l.pointer).State; got != StateReady {
		t.Fatalf("state after reconnect = %s, want ready", got)
	}
}

func TestEmptyFolderAtThePointerIsNotAdoptedAsAStore(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	home := s.Home()
	_ = s.Close()
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := Inspect(l.pointer).State; got != StateMissing {
		t.Fatalf("state = %s, want missing", got)
	}
	if _, err := Open(context.Background(), l.pointer); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Open = %v, want ErrUnavailable", err)
	}
	if got := tree(t, home); len(got) != 0 {
		t.Fatalf("an empty folder was filled in: %v", got)
	}
}

func TestDifferentStoreAtThePointerIsMismatched(t *testing.T) {
	l := newLab(t)
	first := l.create("First")
	firstID, firstHome := first.ID(), first.Home()
	_ = first.Close()
	other := newLab(t)
	second := other.create("Second")
	secondHome := second.Home()
	_ = second.Close()

	// The first user's folder is replaced by a different store.
	if err := os.RemoveAll(firstHome); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(secondHome, firstHome); err != nil {
		t.Fatal(err)
	}
	before := tree(t, firstHome)
	status := Inspect(l.pointer)
	if status.State != StateMismatched {
		t.Fatalf("state = %s, want mismatched", status.State)
	}
	if _, err := Open(context.Background(), l.pointer); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Open = %v, want ErrUnavailable", err)
	}
	if after := tree(t, firstHome); len(after) != len(before) {
		t.Fatal("a mismatched store was written to")
	}
	// Choosing it on purpose adopts its id.
	located, err := Locate(l.pointer, firstHome, nil)
	if err != nil || located.State != StateReady || located.StoreID == firstID {
		t.Fatalf("Locate = %+v, %v", located, err)
	}
}

func TestCreateRefusesAFolderThatAlreadyHasContent(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	home := s.Home()
	_ = s.Close()
	if _, err := Create(context.Background(), l.pointer, home, nil); err == nil || !strings.Contains(err.Error(), "already holds a Memories store") {
		t.Fatalf("Create over a store = %v", err)
	}
	other := filepath.Join(l.root, "Documents")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "letter.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(context.Background(), l.pointer, other, nil); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("Create in a used folder = %v", err)
	}
}

func TestEveryKindOfFileComesBackByteIdentical(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	m := l.memory(s, "Everything")
	random := make([]byte, 3<<20)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	deep := strings.Repeat("a-rather-long-folder-name/", 12) + "leaf.txt" // well past 260 characters once under the home
	files := map[string][]byte{
		"report.html":                    []byte("<!doctype html><p>hello</p>"),
		"notes.md":                       []byte("# notes\r\nwith CRLF\r\n"),
		"empty.bin":                      {},
		"big.bin":                        random,
		"ümläut 日本語 файл.txt":            []byte("unicode name"),
		"not-utf8.dat":                   {0xff, 0xfe, 0x00, 0x01, 0x80},
		"Icon.icon/assets/layer one.png": {0x89, 'P', 'N', 'G'},
		deep:                             []byte("deep"),
		"no-extension":                   []byte("plain"),
	}
	for rel, data := range files {
		a := add(t, s, m.ID, rel, data)
		if a.SHA256 != sum(data) || a.Size != int64(len(data)) {
			t.Fatalf("%s recorded as %s/%d", rel, a.SHA256, a.Size)
		}
		f, _, err := s.OpenCurrent(context.Background(), a.ID)
		if err != nil {
			t.Fatalf("OpenCurrent %s: %v", rel, err)
		}
		got, _ := io.ReadAll(f)
		f.Close()
		if !bytes.Equal(got, data) {
			t.Fatalf("%s: current file differs from what was stored", rel)
		}
	}
	// The files are ordinary named files the user can browse to.
	dir, err := s.MemoryDir(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "ümläut 日本語 файл.txt")); err != nil || string(got) != "unicode name" {
		t.Fatalf("named file on disk: %q, %v", got, err)
	}

	var archive bytes.Buffer
	manifest, err := s.Export(context.Background(), nil, &archive)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	exported := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		exported[f.Name], _ = io.ReadAll(rc)
		rc.Close()
	}
	folder := manifest.Memories[0].Folder
	for rel, data := range files {
		if got, ok := exported[folder+"/"+rel]; !ok || !bytes.Equal(got, data) {
			t.Errorf("export of %s differs from the source (present: %v)", rel, ok)
		}
		if got := exported["versions/"+sum(data)[:2]+"/"+sum(data)]; !bytes.Equal(got, data) {
			t.Errorf("exported version of %s differs from the source", rel)
		}
	}
	var listed ExportManifest
	if err := json.Unmarshal(exported["manifest.json"], &listed); err != nil || len(listed.Memories[0].Attachments) != len(files) {
		t.Fatalf("manifest lists %d attachments, want %d (err %v)", len(listed.Memories[0].Attachments), len(files), err)
	}
	report, err := s.Verify(context.Background())
	if err != nil || len(report.Problems) != 0 || report.CurrentFiles != len(files) {
		t.Fatalf("Verify = %+v, %v", report, err)
	}
}

func TestHashMismatchStoresNothing(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	m := l.memory(s, "Checked")
	_, err := s.AddFile(context.Background(), m.ID, FileInput{RelPath: "a.txt", Content: strings.NewReader("actual"), ExpectSHA256: sum([]byte("expected"))})
	if !errors.Is(err, ErrVerify) {
		t.Fatalf("AddFile with a wrong hash = %v, want ErrVerify", err)
	}
	got, _ := s.Memory(context.Background(), m.ID)
	if len(got.Attachments) != 0 {
		t.Fatal("content with a wrong hash was recorded")
	}
	if left := tree(t, filepath.Join(s.Home(), versionsDir, incomingDir)); len(left) != 0 {
		t.Fatalf("staged content left behind: %v", left)
	}
}

func TestUnsafePathsAreRefused(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	m := l.memory(s, "Paths")
	for _, rel := range []string{"../escape.txt", "a/../../escape.txt", "/abs.txt", `C:\abs.txt`, "", "con.txt", "trailing.", "bad|name.txt", "a/NUL/b.txt"} {
		if _, err := s.AddFile(context.Background(), m.ID, FileInput{RelPath: rel, Content: strings.NewReader("x")}); err == nil {
			t.Errorf("path %q was accepted", rel)
		}
	}
	if left := tree(t, filepath.Join(l.root, "Memories", libraryDir)); len(left) != 0 {
		t.Fatalf("a refused path wrote files: %v", left)
	}
}

func TestHistoryRestoreEditConflictAndRename(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	ctx := context.Background()
	m := l.memory(s, "Draft")
	a := add(t, s, m.ID, "draft.md", []byte("one"))
	add(t, s, m.ID, "draft.md", []byte("two"))
	if again := add(t, s, m.ID, "draft.md", []byte("two")); again.VersionCount != 2 {
		t.Fatalf("identical content added a version: %d", again.VersionCount)
	}

	// An edit that started from stale content is refused; a current one is accepted.
	if _, err := s.UpdateFile(ctx, a.ID, strings.NewReader("stale edit"), sum([]byte("one")), SourceUser, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale edit = %v, want ErrConflict", err)
	}
	if _, err := s.UpdateFile(ctx, a.ID, strings.NewReader("three"), sum([]byte("two")), SourceUser, ""); err != nil {
		t.Fatal(err)
	}

	restored, err := s.Restore(ctx, a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ID != a.ID || restored.SHA256 != sum([]byte("one")) || restored.VersionCount != 4 {
		t.Fatalf("restore = %+v", restored)
	}
	versions, _ := s.Versions(ctx, a.ID)
	if versions[0].RestoredFrom != 1 || versions[0].Source != SourceUser || versions[3].Source != SourceAgent {
		t.Fatalf("history = %+v", versions)
	}
	for i, want := range []string{"one", "three", "two", "one"} {
		rc, _, err := s.OpenVersion(ctx, a.ID, versions[i].Version)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(rc)
		rc.Close()
		if string(got) != want {
			t.Fatalf("version %d = %q, want %q", versions[i].Version, got, want)
		}
	}

	renamed, err := s.Rename(ctx, a.ID, "final/report.md")
	if err != nil {
		t.Fatal(err)
	}
	if renamed.ID != a.ID || renamed.VersionCount != 4 || len(renamed.PreviousPaths) != 1 || renamed.PreviousPaths[0] != "draft.md" {
		t.Fatalf("rename = %+v", renamed)
	}
}

func TestChangesMadeOutsideTheAppArePickedUp(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	ctx := context.Background()
	m := l.memory(s, "Folder")
	edited := add(t, s, m.ID, "edited.txt", []byte("before"))
	moved := add(t, s, m.ID, "moved.txt", []byte("same bytes"))
	gone := add(t, s, m.ID, "gone.txt", []byte("still in history"))
	dir, _ := s.MemoryDir(ctx, m.ID)

	// The user works in Explorer.
	later := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(filepath.Join(dir, "edited.txt"), []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(filepath.Join(dir, "edited.txt"), later, later)
	if err := os.Rename(filepath.Join(dir, "moved.txt"), filepath.Join(dir, "renamed.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("dropped in"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := s.Rescan(ctx, m.ID); err != nil {
		t.Fatal(err)
	}

	after, _ := s.Attachment(ctx, edited.ID)
	if after.SHA256 != sum([]byte("after")) || after.VersionCount != 2 {
		t.Fatalf("edited file = %+v", after)
	}
	if v, _ := s.Versions(ctx, edited.ID); v[0].Source != SourceUser {
		t.Fatalf("outside edit recorded as %s", v[0].Source)
	}
	if got, _ := s.Attachment(ctx, moved.ID); got.RelPath != "renamed.txt" || got.PreviousPaths[0] != "moved.txt" {
		t.Fatalf("moved file = %+v", got)
	}
	mem, _ := s.Memory(ctx, m.ID)
	var names []string
	for _, a := range mem.Attachments {
		names = append(names, a.RelPath)
	}
	if strings.Join(names, ",") != "edited.txt,gone.txt,new.txt,renamed.txt" {
		t.Fatalf("attachments = %v", names)
	}
	// The removed file's content is still served from its stored version.
	f, _, err := s.OpenCurrent(ctx, gone.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	f.Close()
	if string(got) != "still in history" {
		t.Fatalf("removed file reads %q", got)
	}
}

func TestInterruptedWriteLeavesNoPartialFile(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	m := l.memory(s, "Crash")
	add(t, s, m.ID, "kept.txt", []byte("kept"))
	home := s.Home()
	// A write that died after staging: a file in incoming, nothing in the catalog.
	if err := os.WriteFile(filepath.Join(home, versionsDir, incomingDir, "in-deadbeef"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	again, err := Open(context.Background(), l.pointer)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if left := tree(t, filepath.Join(home, versionsDir, incomingDir)); len(left) != 0 {
		t.Fatalf("interrupted write not swept: %v", left)
	}
	report, err := again.Verify(context.Background())
	if err != nil || len(report.Problems) != 0 {
		t.Fatalf("Verify after crash = %+v, %v", report, err)
	}
}

func TestDeleteGoesToTrashAndOnlyEmptyTrashRemoves(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	ctx := context.Background()
	keep := l.memory(s, "Keep")
	shared := []byte("shared content")
	add(t, s, keep.ID, "shared.txt", shared)
	drop := l.memory(s, "Drop")
	add(t, s, drop.ID, "shared.txt", shared)
	only := add(t, s, drop.ID, "only-here.txt", []byte("unique"))

	if err := s.Delete(ctx, drop.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(ctx, ListFilter{}); len(list) != 1 {
		t.Fatalf("deleted memory still listed: %d", len(list))
	}
	if _, err := os.Stat(s.blobPath(only.SHA256)); err != nil {
		t.Fatal("deleting removed stored content")
	}
	if trashed := tree(t, filepath.Join(s.Home(), trashDir)); len(trashed) == 0 {
		t.Fatal("deleted memory is not in the trash folder")
	}

	back, err := s.Undelete(ctx, drop.ID)
	if err != nil || len(back.Attachments) != 2 {
		t.Fatalf("Undelete = %+v, %v", back, err)
	}
	if hits, _ := s.Search(ctx, "unique", 10); len(hits) != 1 {
		t.Fatalf("restored memory not searchable: %v", hits)
	}

	_ = s.Delete(ctx, drop.ID)
	n, err := s.EmptyTrash(ctx)
	if err != nil || n != 1 {
		t.Fatalf("EmptyTrash = %d, %v", n, err)
	}
	if _, err := os.Stat(s.blobPath(only.SHA256)); !os.IsNotExist(err) {
		t.Error("emptying the trash kept content nothing uses")
	}
	if _, err := os.Stat(s.blobPath(sum(shared))); err != nil {
		t.Error("emptying the trash removed content another memory still uses")
	}
	if report, _ := s.Verify(ctx); len(report.Problems) != 0 {
		t.Fatalf("Verify after emptying trash: %v", report.Problems)
	}
}

func TestKeywordSearchNeedsNoEngine(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	ctx := context.Background()
	m := l.memory(s, "Installer findings")
	add(t, s, m.ID, "findings.md", []byte("The uninstaller must never delete the data directory."))
	add(t, s, m.ID, "photo.png", []byte{0x89, 'P', 'N', 'G', 0x00})
	for query, want := range map[string]string{"uninstaller directory": "findings.md", "photo": "photo.png", "installer": "findings.md", `"quoted" (text)`: ""} {
		hits, err := s.Search(ctx, query, 10)
		if err != nil {
			t.Fatalf("Search(%q): %v", query, err)
		}
		if want == "" {
			if len(hits) != 0 {
				t.Errorf("Search(%q) = %v, want nothing", query, hits)
			}
			continue
		}
		found := false
		for _, h := range hits {
			found = found || h.RelPath == want
		}
		if !found {
			t.Errorf("Search(%q) = %v, want %s", query, hits, want)
		}
	}
}

func TestMoveCopiesVerifiesAndLeavesTheOriginal(t *testing.T) {
	l := newLab(t)
	s := l.create("Old")
	ctx := context.Background()
	m := l.memory(s, "Portable")
	a := add(t, s, m.ID, "a.txt", []byte("v1"))
	add(t, s, m.ID, "a.txt", []byte("v2"))
	oldHome, id := s.Home(), s.ID()
	if err := s.PutShareLink(ctx, ShareLink{ControlPlaneURL: "https://cloud.example", AttachmentID: a.ID, ShareID: "share-1", URL: "https://cloud.example/s/1"}); err != nil {
		t.Fatal(err)
	}
	before := tree(t, filepath.Join(oldHome, libraryDir))

	if _, err := s.Move(ctx, l.pointer, filepath.Join(oldHome, "inside"), nil); !errors.Is(err, ErrReservedLocation) {
		t.Fatalf("Move inside itself = %v", err)
	}
	status, err := s.Move(ctx, l.pointer, filepath.Join(l.root, "New"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != StateReady || status.StoreID != id || status.HomePath != filepath.Join(l.root, "New") {
		t.Fatalf("status after move = %+v", status)
	}
	_ = s.Close()
	if after := tree(t, filepath.Join(oldHome, libraryDir)); len(after) != len(before) {
		t.Fatal("the original folder was changed by the move")
	}
	if _, err := ReadMarker(oldHome); err != nil {
		t.Fatalf("the original is no longer a store: %v", err)
	}

	moved, err := Open(ctx, l.pointer)
	if err != nil {
		t.Fatal(err)
	}
	defer moved.Close()
	report, err := moved.Verify(ctx)
	if err != nil || len(report.Problems) != 0 || report.Versions != 2 {
		t.Fatalf("Verify at new home = %+v, %v", report, err)
	}
	if links, _ := moved.ShareLinks(ctx, ""); len(links) != 1 || links[0].AttachmentID != a.ID {
		t.Fatalf("share links after move = %+v", links)
	}
}

func TestSecondProcessOpensReadOnly(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	m := l.memory(s, "Shared")
	add(t, s, m.ID, "a.txt", []byte("a"))

	second, err := Open(context.Background(), l.pointer)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if !second.ReadOnly() {
		t.Skip("this filesystem has no file locks")
	}
	if list, err := second.List(context.Background(), ListFilter{}); err != nil || len(list) != 1 {
		t.Fatalf("read-only List = %v, %v", list, err)
	}
	if _, err := second.CreateMemory(context.Background(), NewMemory{ScopeKind: ScopeUser, ScopeID: "me", Title: "x"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("write through a read-only store = %v, want ErrReadOnly", err)
	}
}

func TestNewerStoreOpensReadOnly(t *testing.T) {
	l := newLab(t)
	s := l.create("Memories")
	home := s.Home()
	_ = s.Close()
	marker, _ := ReadMarker(home)
	marker.SchemaVersion = SchemaVersion + 1
	data, _ := json.Marshal(marker)
	if err := os.WriteFile(filepath.Join(home, MarkerName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := Open(context.Background(), l.pointer)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if !again.ReadOnly() {
		t.Fatal("a store written by a newer app was opened for writing")
	}
}
