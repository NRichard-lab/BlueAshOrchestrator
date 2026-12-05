package memoriessvc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

	var openedMu sync.Mutex
	var opened []string
	lastOpened := func() string {
		openedMu.Lock()
		defer openedMu.Unlock()
		if len(opened) == 0 {
			return ""
		}
		return opened[len(opened)-1]
	}
	svc := New(Config{
		Pointer: pointer, DataDir: filepath.Join(root, "data"), RuntimeRoot: filepath.Join(root, "runtime"),
		OnReady: func(_ context.Context, store *memories.Store) {
			openedMu.Lock()
			defer openedMu.Unlock()
			opened = append(opened, store.Home())
		},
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
	deadline := time.Now().Add(5 * time.Second)
	for lastOpened() != newHome && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := lastOpened(); got != newHome {
		t.Fatalf("the located store was not announced for repair: last opened %q", got)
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
