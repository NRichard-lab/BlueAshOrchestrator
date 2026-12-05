package memoriessvc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories/engine"
)

// Asking to set the engine up while it is running must change nothing. It used
// to leave the state at "installing" for good, after which every setup and
// every start did nothing.
func TestEngineSetupWhileRunningLeavesItRunning(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	svc := newTestService(t, memories.FilePointer{Path: filepath.Join(root, "pointer.json")})
	if _, err := svc.Create(ctx, filepath.Join(root, "Memories")); err != nil {
		t.Fatal(err)
	}
	running := &engine.Engine{}
	svc.mu.Lock()
	svc.eng, svc.engineState = running, EngineRunning
	svc.mu.Unlock()
	t.Cleanup(func() {
		svc.mu.Lock()
		svc.eng = nil // a stand-in with no process to stop
		svc.mu.Unlock()
	})

	if err := svc.EngineSetup(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	svc.mu.Lock()
	state, eng := svc.engineState, svc.eng
	svc.mu.Unlock()
	if state != EngineRunning || eng != running {
		t.Fatalf("after setup while running: state %q, engine replaced %v", state, eng != running)
	}
}

// A start that finds nothing to start must not leave a finished setup's
// "installing" behind.
func TestStartWithNothingToStartLeavesATrueState(t *testing.T) {
	ctx := context.Background()
	svc := New(Config{Pointer: memories.FilePointer{Path: filepath.Join(t.TempDir(), "pointer.json")}})
	t.Cleanup(func() { svc.Close(ctx) })
	svc.mu.Lock()
	svc.engineState = EngineInstalling // setup finished; the store is gone by now
	svc.mu.Unlock()

	svc.startEngine(ctx, false)

	svc.mu.Lock()
	state := svc.engineState
	svc.mu.Unlock()
	if state != EngineStopped {
		t.Fatalf("state = %q, want %q", state, EngineStopped)
	}
}

// The app does not move a store; the user can. They close the app, move the
// folder, and point the app at it with Locate (or reinstall and locate it on
// another drive). A session's files must then be served and tracked from where
// the folder is now, with their history, and nothing new is created.
func TestSessionFilesFollowAStoreTheUserRelocatedByHand(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	pointer := memories.FilePointer{Path: filepath.Join(root, "pointer.json")}
	oldHome, newHome := filepath.Join(root, "First"), filepath.Join(root, "Second")
	const session = domain.SessionID("sess-1")
	now := time.Now().UTC()

	first := New(Config{Pointer: pointer, DataDir: filepath.Join(root, "data"), RuntimeRoot: filepath.Join(root, "runtime")})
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
	if _, _, err := first.SessionFiles().AddSessionArtifacts(ctx, session, []domain.SessionArtifactRegistration{{Path: "report.html"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.SessionFiles().AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{
		SessionID: session, Path: "report.html", SHA256: "sha-1", ContentType: "text/html", ModTime: now, CreatedAt: now,
	}, 50); err != nil {
		t.Fatal(err)
	}
	storeID := first.Status(ctx).StoreID
	first.Close(ctx)

	// The user moves the folder while the app is closed.
	if err := os.Rename(oldHome, newHome); err != nil {
		t.Fatal(err)
	}

	var opened []string // written under the service's lock, read after its calls return
	svc := New(Config{
		Pointer: pointer, DataDir: filepath.Join(root, "data"), RuntimeRoot: filepath.Join(root, "runtime"),
		OnOpened: func(_ context.Context, store *memories.Store) { opened = append(opened, store.Home()) },
	})
	t.Cleanup(func() { svc.Close(ctx) })
	svc.Open(ctx)
	// The folder is reported missing, and nothing is made in its place.
	if status := svc.Status(ctx); status.State != memories.StateMissing || status.HomePath != oldHome {
		t.Fatalf("status before locate = %+v", status)
	}
	if _, err := os.Stat(oldHome); !os.IsNotExist(err) {
		t.Fatalf("something was created where the folder used to be: %v", err)
	}
	if rows, err := svc.SessionFiles().ListSessionArtifacts(ctx, session); err != nil || len(rows) != 0 {
		t.Fatalf("session files while the folder is missing = %v, %v; want none and no error", rows, err)
	}

	status, err := svc.Locate(ctx, newHome)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != memories.StateReady || status.HomePath != newHome || status.StoreID != storeID {
		t.Fatalf("status after locate = %+v, want the same store at %s", status, newHome)
	}
	// No waiting: by the time Locate returns, the located store has been handed
	// over for repair, and the very next request for a session's files is served
	// from it.
	if len(opened) != 1 || opened[0] != newHome {
		t.Fatalf("the located store was not handed over for repair before Locate returned: %v", opened)
	}
	moved := svc.SessionLayout().Dir(session)
	if !strings.HasPrefix(moved, newHome) {
		t.Fatalf("session folder = %s, want it under %s", moved, newHome)
	}
	if data, err := os.ReadFile(filepath.Join(moved, "report.html")); err != nil || string(data) != "<p>kept</p>" {
		t.Fatalf("the session's file = %q, %v", data, err)
	}
	files := svc.SessionFiles()
	rows, err := files.ListSessionArtifacts(ctx, session)
	if err != nil || len(rows) != 1 || rows[0].Path != "report.html" || rows[0].RegisteredAt == nil {
		t.Fatalf("session files after locate = %+v, %v", rows, err)
	}
	if _, _, err := files.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{
		SessionID: session, Path: "report.html", SHA256: "sha-2", ContentType: "text/html", ModTime: now, CreatedAt: now,
	}, 50); err != nil {
		t.Fatalf("recording a version at the new place: %v", err)
	}
	if history, _ := files.ListSessionArtifactVersions(ctx, session, "report.html"); len(history) != 2 {
		t.Fatalf("history at the new place = %+v, want both versions", history)
	}
}

// Locating a copy of the store while other callers ask for the store and its
// status. Closing the old store, switching the pointer and opening the located
// one are one step: nobody arriving in between may reopen the old store from
// the old pointer, or the service would go on using the folder the user just
// pointed away from.
func TestLocateIsOneStepForConcurrentCallers(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	pointer := memories.FilePointer{Path: filepath.Join(root, "pointer.json")}
	first, second := filepath.Join(root, "First"), filepath.Join(root, "Second")
	svc := newTestService(t, pointer)
	if _, err := svc.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	// The user copies the folder; both copies are complete stores with one id.
	svc.Close(ctx)
	if err := os.CopyFS(second, os.DirFS(first)); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(second, "datadir.lock"))
	svc = newTestService(t, pointer)
	svc.Open(ctx)

	var located atomic.Bool
	stop := make(chan struct{})
	problems := make(chan string, 64)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				after := located.Load() // read before asking, so "after" is certain
				store, err := svc.Store(ctx)
				status := svc.Status(ctx)
				switch {
				case err != nil:
					// Between the two stores there may be none; that is not a wrong one.
				case store.Home() != first && store.Home() != second:
					problems <- "an unknown store: " + store.Home()
				case after && store.Home() != second:
					problems <- "the old store after Locate returned: " + store.Home()
				}
				if after && status.State == memories.StateReady && status.HomePath != second {
					problems <- "status names the old folder after Locate returned: " + status.HomePath
				}
			}
		}()
	}

	status, err := svc.Locate(ctx, second)
	located.Store(true)
	if err != nil || status.State != memories.StateReady || status.HomePath != second {
		t.Fatalf("Locate = %+v, %v", status, err)
	}
	for range 200 {
		store, err := svc.Store(ctx)
		if err != nil || store.Home() != second {
			t.Fatalf("after Locate the store in use is %v, %v; want %s", store, err, second)
		}
	}
	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
	close(problems)
	for problem := range problems {
		t.Error(problem)
	}
}

// A folder that is refused leaves the store that was in use, in use.
func TestLocateOfAFolderThatIsNotAStoreKeepsTheStoreInUse(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	svc := newTestService(t, memories.FilePointer{Path: filepath.Join(root, "pointer.json")})
	home := filepath.Join(root, "Memories")
	if _, err := svc.Create(ctx, home); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(root, "Empty")
	if err := os.MkdirAll(empty, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Locate(ctx, empty); err == nil {
		t.Fatal("a folder with no store in it was located")
	}
	store, err := svc.Store(ctx)
	if err != nil || store.Home() != home {
		t.Fatalf("the store in use after a refused Locate = %v, %v; want %s", store, err, home)
	}
	if status := svc.Status(ctx); status.State != memories.StateReady || status.HomePath != home {
		t.Fatalf("status after a refused Locate = %+v", status)
	}
}

// A marker is not a store. A folder with a valid marker whose catalog is
// missing, or is not a catalog, must not become the store: the pointer stays
// where it was, the store that was in use stays usable, and nothing is created
// in the candidate, least of all a new, empty catalog.
func TestLocateRefusesAFolderWhoseCatalogIsMissingOrCorrupt(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, catalog string){
		"the catalog is missing": func(t *testing.T, catalog string) {
			for _, suffix := range []string{"", "-wal", "-shm"} {
				if err := os.Remove(catalog + suffix); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
		},
		"the catalog is not a catalog": func(t *testing.T, catalog string) {
			for _, suffix := range []string{"-wal", "-shm"} {
				_ = os.Remove(catalog + suffix)
			}
			if err := os.WriteFile(catalog, []byte("this is not a database, however it is named"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			pointer := memories.FilePointer{Path: filepath.Join(root, "pointer.json")}
			home, candidate := filepath.Join(root, "Working"), filepath.Join(root, "Candidate")

			// The candidate: a real store, then damaged. Its marker stays valid.
			other := New(Config{Pointer: memories.FilePointer{Path: filepath.Join(root, "other-pointer.json")}})
			if _, err := other.Create(ctx, candidate); err != nil {
				t.Fatal(err)
			}
			other.Close(ctx)
			catalog := filepath.Join(candidate, "catalog", "memories.db")
			damage(t, catalog)
			if _, err := memories.ReadMarker(candidate); err != nil {
				t.Fatalf("the candidate's marker should still be valid: %v", err)
			}
			before, _ := os.ReadFile(catalog)

			// The store in use, with something in it.
			svc := newTestService(t, pointer)
			if _, err := svc.Create(ctx, home); err != nil {
				t.Fatal(err)
			}
			store, err := svc.Store(ctx)
			if err != nil {
				t.Fatal(err)
			}
			m, err := store.CreateMemory(ctx, memories.NewMemory{ScopeKind: memories.ScopeUser, ScopeID: "me", Title: "Notes"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.AddFile(ctx, m.ID, memories.FileInput{RelPath: "a.txt", Content: strings.NewReader("kept")}); err != nil {
				t.Fatal(err)
			}
			storeID := svc.Status(ctx).StoreID

			if status, err := svc.Locate(ctx, candidate); err == nil {
				t.Fatalf("the damaged folder was located: %+v", status)
			}

			// The pointer and the store that was in use are as they were.
			if p, ok, err := pointer.Read(); err != nil || !ok || p.HomePath != home || p.StoreID != storeID {
				t.Fatalf("pointer after the refused Locate = %+v, %v, %v", p, ok, err)
			}
			if status := svc.Status(ctx); status.State != memories.StateReady || status.HomePath != home || status.StoreID != storeID {
				t.Fatalf("status after the refused Locate = %+v", status)
			}
			again, err := svc.Store(ctx)
			if err != nil || again.Home() != home {
				t.Fatalf("the store in use = %v, %v", again, err)
			}
			if got, err := again.Memory(ctx, m.ID); err != nil || len(got.Attachments) != 1 {
				t.Fatalf("the working store's content = %+v, %v", got, err)
			}
			if _, err := again.AddFile(ctx, m.ID, memories.FileInput{RelPath: "b.txt", Content: strings.NewReader("still writable")}); err != nil {
				t.Fatalf("the working store refuses writes after a refused Locate: %v", err)
			}
			// The candidate was not made into an empty store.
			after, err := os.ReadFile(catalog)
			switch {
			case before == nil && !os.IsNotExist(err):
				t.Fatalf("a catalog was created in the candidate: %d bytes, %v", len(after), err)
			case before != nil && string(after) != string(before):
				t.Fatal("the candidate's catalog was rewritten")
			}
		})
	}
}
