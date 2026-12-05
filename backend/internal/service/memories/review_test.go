package memoriessvc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories/engine"
)

// A session records its folder as a full path inside the store. After the store
// moves, its files must be served and tracked from the new place: the layout
// resolves from the store in use, the row store reads the moved catalog, and
// the owner of the recorded paths is told where they went.
func TestMoveKeepsSessionFilesServedAndTrackedFromTheNewFolder(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	var movedFrom, movedTo string
	svc := New(Config{
		Pointer: memories.FilePointer{Path: filepath.Join(root, "pointer.json")}, DataDir: filepath.Join(root, "data"), RuntimeRoot: filepath.Join(root, "runtime"),
		OnMoved: func(_ context.Context, oldHome, newHome string) { movedFrom, movedTo = oldHome, newHome },
	})
	t.Cleanup(func() { svc.Close(ctx) })
	oldHome, newHome := filepath.Join(root, "First"), filepath.Join(root, "Second")
	if _, err := svc.Create(ctx, oldHome); err != nil {
		t.Fatal(err)
	}

	// A session keeps a file, and it gets a version.
	const session = domain.SessionID("sess-1")
	files := svc.SessionFiles()
	dir := svc.SessionLayout().Dir(session)
	if !strings.HasPrefix(dir, oldHome) {
		t.Fatalf("session folder %s is not in the store at %s", dir, oldHome)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.html"), []byte("<p>kept</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, _, err := files.AddSessionArtifacts(ctx, session, []domain.SessionArtifactRegistration{{Path: "report.html"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := files.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{
		SessionID: session, Path: "report.html", SHA256: "sha-1", ContentType: "text/html", ModTime: now, CreatedAt: now,
	}, 50); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Move(ctx, newHome); err != nil {
		t.Fatal(err)
	}

	if movedFrom != oldHome || movedTo != newHome {
		t.Fatalf("the move was reported as %q -> %q, want %q -> %q", movedFrom, movedTo, oldHome, newHome)
	}
	moved := svc.SessionLayout().Dir(session)
	if want := filepath.Join(newHome, strings.TrimPrefix(dir, oldHome)); moved != want {
		t.Fatalf("session folder after the move = %s, want %s", moved, want)
	}
	if data, err := os.ReadFile(filepath.Join(moved, "report.html")); err != nil || string(data) != "<p>kept</p>" {
		t.Fatalf("the session's file at the new place = %q, %v", data, err)
	}
	// The row store handed out before the move follows the store in use.
	rows, err := files.ListSessionArtifacts(ctx, session)
	if err != nil || len(rows) != 1 || rows[0].Path != "report.html" || rows[0].RegisteredAt == nil {
		t.Fatalf("session files after the move = %+v, %v", rows, err)
	}
	if history, err := files.ListSessionArtifactVersions(ctx, session, "report.html"); err != nil || len(history) != 1 {
		t.Fatalf("history after the move = %+v, %v", history, err)
	}
	// Tracking goes on: a new version is recorded in the new folder's catalog.
	if _, _, err := files.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{
		SessionID: session, Path: "report.html", SHA256: "sha-2", ContentType: "text/html", ModTime: now, CreatedAt: now,
	}, 50); err != nil {
		t.Fatalf("recording a version after the move: %v", err)
	}
	if history, _ := files.ListSessionArtifactVersions(ctx, session, "report.html"); len(history) != 2 {
		t.Fatalf("history after a version at the new place = %+v", history)
	}
	if status := svc.Status(ctx); status.State != memories.StateReady || status.HomePath != newHome {
		t.Fatalf("status after the move = %+v", status)
	}
}

// A move that fails leaves the store where it was, usable, and takes its
// partial copy away so that trying again is not refused for finding leftovers.
func TestFailedMoveLeavesTheStoreInUseAndNoPartialCopy(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	svc := newTestService(t, memories.FilePointer{Path: filepath.Join(root, "pointer.json")})
	oldHome, target := filepath.Join(root, "First"), filepath.Join(root, "Second")
	if _, err := svc.Create(ctx, oldHome); err != nil {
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
	if _, err := store.AddFile(ctx, m.ID, memories.FileInput{RelPath: "a.txt", Content: strings.NewReader("one")}); err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel() // the copy stops at its first file
	if _, err := svc.Move(cancelled, target); err == nil {
		t.Fatal("a cancelled move succeeded")
	}

	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the partial copy is still at %s (%v)", target, err)
	}
	if status := svc.Status(ctx); status.State != memories.StateReady || status.HomePath != oldHome {
		t.Fatalf("status after the failed move = %+v", status)
	}
	again, err := svc.Store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.AddFile(ctx, m.ID, memories.FileInput{RelPath: "b.txt", Content: strings.NewReader("two")}); err != nil {
		t.Fatalf("the store refuses writes after a failed move: %v", err)
	}
	// And the move works when tried again.
	if _, err := svc.Move(ctx, target); err != nil {
		t.Fatalf("second attempt: %v", err)
	}
}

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
