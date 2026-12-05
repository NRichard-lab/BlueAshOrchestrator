package memoriessvc

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
)

// setupPointer is a file pointer that also carries a folder chosen during setup,
// as the registry pointer does on Windows.
type setupPointer struct {
	memories.FilePointer
	choice  string
	cleared int
}

func (p *setupPointer) SetupChoice() (string, bool) { return p.choice, p.choice != "" }

func (p *setupPointer) ClearSetupChoice() error {
	p.choice = ""
	p.cleared++
	return nil
}

func newTestService(t *testing.T, pointer memories.PointerStore, reserved ...memories.Reserved) *Service {
	t.Helper()
	svc := New(Config{Pointer: pointer, Reserved: reserved, DataDir: filepath.Join(t.TempDir(), "data"), RuntimeRoot: filepath.Join(t.TempDir(), "runtime")})
	t.Cleanup(func() { svc.Close(context.Background()) })
	return svc
}

func TestFolderChosenDuringSetupBecomesTheStoreOnce(t *testing.T) {
	root := t.TempDir()
	chosen := filepath.Join(root, "Chosen", "Memories")
	pointer := &setupPointer{FilePointer: memories.FilePointer{Path: filepath.Join(root, "pointer.json")}, choice: chosen}
	svc := newTestService(t, pointer)

	status := svc.Status(context.Background())
	if status.State != memories.StateReady || status.HomePath != chosen {
		t.Fatalf("status = %+v", status)
	}
	if pointer.choice != "" {
		t.Fatal("the setup choice was not forgotten after use")
	}
	svc.Close(context.Background())

	// The user deletes the folder. It is reported missing, not recreated.
	if err := os.RemoveAll(chosen); err != nil {
		t.Fatal(err)
	}
	again := newTestService(t, pointer)
	if got := again.Status(context.Background()).State; got != memories.StateMissing {
		t.Fatalf("state after the folder was deleted = %s, want missing", got)
	}
	if _, err := os.Stat(chosen); !os.IsNotExist(err) {
		t.Fatal("a deleted store was recreated")
	}
}

func TestFolderChosenDuringSetupAdoptsAnExistingStore(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "Existing")
	first, err := memories.Create(context.Background(), memories.FilePointer{Path: filepath.Join(root, "old-pointer.json")}, existing, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := first.ID()
	_ = first.Close()

	// A reinstall on a profile with no pointer: setup found and offered the store.
	pointer := &setupPointer{FilePointer: memories.FilePointer{Path: filepath.Join(root, "pointer.json")}, choice: existing}
	svc := newTestService(t, pointer)
	status := svc.Status(context.Background())
	if status.State != memories.StateReady || status.StoreID != id {
		t.Fatalf("status = %+v, want the existing store %s", status, id)
	}
}

func TestUnusableSetupChoiceLeavesMemoriesUnconfigured(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "install")
	pointer := &setupPointer{FilePointer: memories.FilePointer{Path: filepath.Join(root, "pointer.json")}, choice: filepath.Join(install, "Memories")}
	svc := newTestService(t, pointer, memories.Reserved{What: "the install folder", Path: install})
	if got := svc.Status(context.Background()).State; got != memories.StateUnconfigured {
		t.Fatalf("state = %s, want unconfigured", got)
	}
	if _, err := os.Stat(install); !os.IsNotExist(err) {
		t.Fatal("a refused setup choice created folders")
	}
	if _, err := svc.Store(context.Background()); err == nil {
		t.Fatal("a store was opened")
	}
}

func TestSetupChoiceDoesNotReplaceAConfiguredStore(t *testing.T) {
	root := t.TempDir()
	pointer := &setupPointer{FilePointer: memories.FilePointer{Path: filepath.Join(root, "pointer.json")}}
	svc := newTestService(t, pointer)
	if _, err := svc.Create(context.Background(), filepath.Join(root, "Mine")); err != nil {
		t.Fatal(err)
	}
	svc.Close(context.Background())

	pointer.choice = filepath.Join(root, "Other")
	again := newTestService(t, pointer)
	status := again.Status(context.Background())
	if status.HomePath != filepath.Join(root, "Mine") || status.State != memories.StateReady {
		t.Fatalf("status = %+v", status)
	}
	if _, err := os.Stat(filepath.Join(root, "Other")); !os.IsNotExist(err) {
		t.Fatal("a second store was created beside the configured one")
	}
}
