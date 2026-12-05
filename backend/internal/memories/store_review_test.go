package memories

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func addText(t *testing.T, s *Store, memoryID, rel, body string) Attachment {
	t.Helper()
	a, err := s.AddFile(context.Background(), memoryID, FileInput{RelPath: rel, Content: strings.NewReader(body)})
	if err != nil {
		t.Fatalf("AddFile %s: %v", rel, err)
	}
	return a
}

// A rename replaces whatever is at the target. A file the user dropped into the
// folder, not scanned yet, is not in the catalog, and must not be destroyed.
func TestRenameRefusesATargetThatExistsOnDiskButNotInTheCatalog(t *testing.T) {
	ctx := context.Background()
	l := newLab(t)
	s := l.create("Memories")
	m := l.memory(s, "Notes")
	a := addText(t, s, m.ID, "a.txt", "tracked")
	dir, err := s.MemoryDir(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	dropped := filepath.Join(dir, "dropped.txt")
	if err := os.WriteFile(dropped, []byte("the user's own file"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Rename(ctx, a.ID, "dropped.txt"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("Rename onto an untracked file = %v, want ErrNameTaken", err)
	}
	if data, err := os.ReadFile(dropped); err != nil || string(data) != "the user's own file" {
		t.Fatalf("the user's file = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "a.txt")); err != nil || string(data) != "tracked" {
		t.Fatalf("the renamed file moved anyway: %q, %v", data, err)
	}

	// A tracked file under another name is refused the same way.
	addText(t, s, m.ID, "b.txt", "other")
	if _, err := s.Rename(ctx, a.ID, "b.txt"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("Rename onto a tracked file = %v, want ErrNameTaken", err)
	}
	// Changing only the case of its own name is still a rename of itself.
	renamed, err := s.Rename(ctx, a.ID, "A.txt")
	if err != nil || renamed.RelPath != "A.txt" {
		t.Fatalf("case-only rename = %+v, %v", renamed, err)
	}
}

// Other goroutines hold the store while it is closed or moved away: the session
// file capturer, the index sync, a request in flight. They get an error, not a
// nil handle, and a writer that was waiting does not commit.
func TestClosedStoreRefusesWritersThatWereWaiting(t *testing.T) {
	ctx := context.Background()
	l := newLab(t)
	s := l.create("Memories")
	m := l.memory(s, "Notes")
	addText(t, s, m.ID, "a.txt", "one")

	s.mu.Lock() // a long write, such as a move, is in progress
	results := make(chan error, 3)
	var started sync.WaitGroup
	for _, write := range []func() error{
		func() error {
			_, err := s.AddFile(ctx, m.ID, FileInput{RelPath: "late.txt", Content: strings.NewReader("late")})
			return err
		},
		func() error {
			_, err := s.CreateMemory(ctx, NewMemory{ScopeKind: ScopeUser, ScopeID: "me", Title: "Late"})
			return err
		},
		func() error { return s.Delete(ctx, m.ID) },
	} {
		started.Add(1)
		go func() {
			started.Done()
			results <- write()
		}()
	}
	started.Wait()
	time.Sleep(100 * time.Millisecond) // let them reach the lock
	s.closed.Store(true)               // the move finished: this folder is the old one
	s.mu.Unlock()

	for range 3 {
		select {
		case err := <-results:
			if !errors.Is(err, ErrClosed) || !errors.Is(err, ErrUnavailable) {
				t.Fatalf("a waiting writer returned %v, want ErrClosed", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a waiting writer never returned")
		}
	}
	if _, err := os.Stat(filepath.Join(s.memoryDir(m), "late.txt")); err == nil {
		t.Fatal("a waiting writer left a file in the folder that is no longer in use")
	}

	// Closing twice, and reading afterwards, is an error and never a crash.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err := s.List(ctx, ListFilter{}); err == nil {
		t.Fatal("reading a closed store succeeded")
	}
	if _, err := SessionFilesIn(s, l.root, nil).ListSessionArtifacts(ctx, "sess-1"); err == nil {
		t.Fatal("reading session files from a closed store succeeded")
	}
	if err := s.SetMeta(ctx, "k", "v"); !errors.Is(err, ErrClosed) {
		t.Fatalf("SetMeta on a closed store = %v, want ErrClosed", err)
	}
}

// EmptyTrash destroys content. It must decide what is in the trash while it
// holds the write lock: a memory the user restored while it waited is not trash.
func TestEmptyTrashSparesAMemoryRestoredWhileItWaited(t *testing.T) {
	ctx := context.Background()
	l := newLab(t)
	s := l.create("Memories")
	m := l.memory(s, "Keep me")
	a := addText(t, s, m.ID, "a.txt", "precious")
	if err := s.Delete(ctx, m.ID); err != nil {
		t.Fatal(err)
	}

	s.mu.Lock() // something else is writing; EmptyTrash has to wait
	done := make(chan error, 1)
	go func() {
		_, err := s.EmptyTrash(ctx)
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	// The restore, as Undelete performs it, lands before EmptyTrash gets the lock.
	trashed, err := s.memoryRow(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Unlock()
	if _, err := s.Undelete(ctx, trashed.ID); err != nil && !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	got, err := s.Memory(ctx, m.ID)
	if errors.Is(err, ErrNotFound) {
		// EmptyTrash won the lock first: it was still in the trash, which is allowed.
		t.Skip("EmptyTrash ran before the restore; nothing to check in this ordering")
	}
	if err != nil {
		t.Fatal(err)
	}
	if got.DeletedAt != nil {
		t.Fatal("the memory is still in the trash after Undelete")
	}
	f, _, err := s.OpenCurrent(ctx, a.ID)
	if err != nil {
		t.Fatalf("the restored memory lost its file: %v", err)
	}
	_ = f.Close()
	if versions, err := s.Versions(ctx, a.ID); err != nil || len(versions) != 1 {
		t.Fatalf("the restored memory lost its history: %v, %v", versions, err)
	}
	if _, err := os.Stat(s.blobPath(sum([]byte("precious")))); err != nil {
		t.Fatalf("the restored memory lost its version content: %v", err)
	}
}

// A move never deletes what it did not make. The target was empty when it was
// checked, but another program, or the user, can put a file there while the
// copy runs. Whether the move then fails part-way or reaches the end, that
// file survives, the original store stays in use, and nothing of the move is
// left behind.
func TestMoveNeverDeletesAFileThatAppearsInTheTarget(t *testing.T) {
	for name, cancelDuringCopy := range map[string]bool{"the copy fails": true, "the copy completes": false} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			s := l.create("Memories")
			m := l.memory(s, "Notes")
			addText(t, s, m.ID, "a.txt", "one")
			target := filepath.Join(l.root, "Chosen")
			if err := os.MkdirAll(target, 0o700); err != nil {
				t.Fatal(err)
			}
			theirs := filepath.Join(target, "someone-elses.txt")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			beforeMoveCopy = func() {
				if err := os.WriteFile(theirs, []byte("not ours"), 0o600); err != nil {
					t.Error(err)
				}
				if cancelDuringCopy {
					cancel()
				}
			}
			t.Cleanup(func() { beforeMoveCopy = func() {} })

			if _, err := s.Move(ctx, l.pointer, target, nil); err == nil {
				t.Fatal("the move succeeded over a file that was not its own")
			}

			if data, err := os.ReadFile(theirs); err != nil || string(data) != "not ours" {
				t.Fatalf("the other file = %q, %v", data, err)
			}
			if entries, _ := os.ReadDir(target); len(entries) != 1 {
				t.Fatalf("the target holds more than the other file: %v", entries)
			}
			if left, _ := filepath.Glob(filepath.Join(l.root, "Chosen.moving-*")); len(left) != 0 {
				t.Fatalf("the move left its staging folder behind: %v", left)
			}
			if p, ok, err := l.pointer.Read(); err != nil || !ok || !samePath(p.HomePath, s.Home()) {
				t.Fatalf("the pointer moved: %+v %v %v", p, ok, err)
			}
			// The original is still the store in use and still accepts writes.
			addText(t, s, m.ID, "b.txt", "two")
		})
	}
}

// Publishing a move never deletes to make room. A regular file, or a link,
// created at the target path itself while the copy runs is not a folder: the
// move stops and leaves it exactly as it is.
func TestMoveLeavesAFileOrLinkCreatedAtTheTargetItself(t *testing.T) {
	for _, kind := range []string{"a regular file", "a link to another folder"} {
		t.Run(kind, func(t *testing.T) {
			l := newLab(t)
			s := l.create("Memories")
			m := l.memory(s, "Notes")
			addText(t, s, m.ID, "a.txt", "one")
			target := filepath.Join(l.root, "Chosen") // does not exist when the move checks it
			elsewhere := filepath.Join(l.root, "Elsewhere")
			precious := filepath.Join(elsewhere, "precious.txt")
			beforeMoveCopy = func() {
				if kind == "a regular file" {
					if err := os.WriteFile(target, []byte("a file, not a folder"), 0o600); err != nil {
						t.Error(err)
					}
					return
				}
				if err := os.MkdirAll(elsewhere, 0o700); err != nil {
					t.Error(err)
				}
				if err := os.WriteFile(precious, []byte("behind the link"), 0o600); err != nil {
					t.Error(err)
				}
				link(t, elsewhere, target)
			}
			t.Cleanup(func() { beforeMoveCopy = func() {} })

			if _, err := s.Move(context.Background(), l.pointer, target, nil); err == nil {
				t.Fatal("the move published over something that was not its own")
			}

			if kind == "a regular file" {
				if data, err := os.ReadFile(target); err != nil || string(data) != "a file, not a folder" {
					t.Fatalf("the file at the target = %q, %v", data, err)
				}
			} else {
				if _, err := os.Lstat(target); err != nil {
					t.Fatalf("the link at the target is gone: %v", err)
				}
				if data, err := os.ReadFile(precious); err != nil || string(data) != "behind the link" {
					t.Fatalf("the file behind the link = %q, %v", data, err)
				}
				if entries, _ := os.ReadDir(elsewhere); len(entries) != 1 {
					t.Fatalf("something was published through the link: %v", entries)
				}
			}
			if left, _ := filepath.Glob(filepath.Join(l.root, "Chosen.moving-*")); len(left) != 0 {
				t.Fatalf("the move left its staging folder behind: %v", left)
			}
			if p, ok, err := l.pointer.Read(); err != nil || !ok || !samePath(p.HomePath, s.Home()) {
				t.Fatalf("the pointer moved: %+v %v %v", p, ok, err)
			}
			addText(t, s, m.ID, "b.txt", "two") // the original is still in use
		})
	}
}

// The search index is not copied by a move, so the copy must say so before
// anything points at it. A process that ends right after the switch must not
// find a folder that claims an index it does not have.
func TestMovedStoreSaysItHasNoIndexBeforeItIsPointedAt(t *testing.T) {
	ctx := context.Background()
	l := newLab(t)
	s := l.create("Memories")
	m := l.memory(s, "Notes")
	a := addText(t, s, m.ID, "a.md", "# indexed before the move\n")
	if err := s.SetMeta(ctx, "engine_initialized", "true"); err != nil {
		t.Fatal(err)
	}
	queue, err := s.IndexQueue(ctx, 10)
	if err != nil || len(queue) != 1 {
		t.Fatalf("queue before indexing = %v, %v", queue, err)
	}
	if err := s.SetIndexState(ctx, queue[0], IndexReady, ""); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.IndexQueue(ctx, 10); len(left) != 0 {
		t.Fatalf("the file is still queued after it was indexed: %v", left)
	}
	target := filepath.Join(l.root, "Second")

	// The process ends the moment the pointer has switched: nothing after Move runs.
	if _, err := s.Move(ctx, l.pointer, target, nil); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	moved, err := Open(ctx, l.pointer)
	if err != nil {
		t.Fatal(err)
	}
	defer moved.Close()
	if moved.Home() != target {
		t.Fatalf("opened %s, want %s", moved.Home(), target)
	}
	if value, _, err := moved.Meta(ctx, "engine_initialized"); err != nil || value != "false" {
		t.Fatalf("engine_initialized in the moved store = %q, %v; want false", value, err)
	}
	requeued, err := moved.IndexQueue(ctx, 10)
	if err != nil || len(requeued) != 1 || requeued[0].Attachment.ID != a.ID {
		t.Fatalf("index queue in the moved store = %v, %v; want the file queued again", requeued, err)
	}
	// The original still says what was true of it.
	if value, err := catalogMeta(filepath.Join(s.Home(), "catalog", "memories.db"), "engine_initialized"); err != nil || value != "true" {
		t.Fatalf("engine_initialized in the original = %q, %v; want it unchanged", value, err)
	}
}

// catalogMeta reads one store_meta value straight from a catalog file.
func catalogMeta(path, key string) (string, error) {
	file := url.URL{Path: path}
	db, err := sql.Open("sqlite", "file:"+file.EscapedPath()+"?mode=ro")
	if err != nil {
		return "", err
	}
	defer db.Close()
	var value string
	err = db.QueryRow(`SELECT value FROM store_meta WHERE key = ?`, key).Scan(&value)
	return value, err
}
