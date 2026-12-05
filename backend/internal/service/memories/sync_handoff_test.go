package memoriessvc

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories/engine"
)

// The engine is stopped and started again while the old engine's sync pass is
// still unwinding from its cancellation. The new engine's start asks for a
// sync and finds the worker busy. The old pass must not throw that request
// away on its way out: the index of the new engine would never be filled.
func TestSyncRequestedForANewEngineSurvivesTheOldPassUnwinding(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	svc := newTestService(t, memories.FilePointer{Path: filepath.Join(root, "pointer.json")})
	if _, err := svc.Create(ctx, filepath.Join(root, "Memories")); err != nil {
		t.Fatal(err)
	}
	first, second := &engine.Engine{}, &engine.Engine{}

	var mu sync.Mutex
	var served []*engine.Engine
	firstStarted, unwind, secondServed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	svc.mu.Lock()
	svc.syncFn = func(ctx context.Context, _ *memories.Store, eng *engine.Engine) (engine.SyncReport, error) {
		mu.Lock()
		served = append(served, eng)
		mu.Unlock()
		if eng == first {
			close(firstStarted)
			<-ctx.Done() // cancelled with its engine
			<-unwind     // and slow to let go
			return engine.SyncReport{}, ctx.Err()
		}
		close(secondServed)
		return engine.SyncReport{Indexed: 1}, nil
	}
	svc.eng, svc.engineState = first, EngineRunning
	svc.mu.Unlock()
	t.Cleanup(func() {
		svc.mu.Lock()
		svc.eng = nil // stand-ins with no process to stop
		svc.mu.Unlock()
	})

	svc.Changed()
	<-firstStarted

	// What stopEngine and the next start do, without real processes.
	svc.mu.Lock()
	cancelSync := svc.syncCancel
	svc.eng = nil
	svc.mu.Unlock()
	cancelSync()
	svc.mu.Lock()
	svc.eng = second
	svc.mu.Unlock()
	svc.Changed() // the new engine's start asks; the old pass is still unwinding

	close(unwind)
	select {
	case <-secondServed:
	case <-time.After(10 * time.Second):
		t.Fatal("the new engine never got its sync pass")
	}
	// The worker leaves once there is nothing more to do, and reports no error
	// for the pass that was cancelled.
	deadline := time.Now().Add(5 * time.Second)
	for {
		svc.mu.Lock()
		busy, errText, last := svc.syncing, svc.engineErr, svc.lastSync
		svc.mu.Unlock()
		if !busy {
			if errText != "" {
				t.Fatalf("the cancelled pass was reported as an error: %s", errText)
			}
			if last == nil {
				t.Fatal("the completed pass was not recorded")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sync worker never finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(served) != 2 || served[0] != first || served[1] != second {
		t.Fatalf("passes served = %d, want one for each engine in order", len(served))
	}
}

// With no engine left, a worker that was cancelled leaves without running
// another pass, and a later start can begin a new worker.
func TestSyncWorkerStopsWhenItsEngineIsGoneAndCanStartAgain(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	svc := newTestService(t, memories.FilePointer{Path: filepath.Join(root, "pointer.json")})
	if _, err := svc.Create(ctx, filepath.Join(root, "Memories")); err != nil {
		t.Fatal(err)
	}
	eng := &engine.Engine{}
	started, passes := make(chan struct{}, 4), 0
	svc.mu.Lock()
	svc.syncFn = func(ctx context.Context, _ *memories.Store, _ *engine.Engine) (engine.SyncReport, error) {
		passes++
		started <- struct{}{}
		if passes == 1 {
			<-ctx.Done()
			return engine.SyncReport{}, ctx.Err()
		}
		return engine.SyncReport{}, nil
	}
	svc.eng = eng
	svc.mu.Unlock()
	t.Cleanup(func() {
		svc.mu.Lock()
		svc.eng = nil
		svc.mu.Unlock()
	})

	svc.Changed()
	<-started
	svc.mu.Lock()
	cancelSync := svc.syncCancel
	svc.eng = nil
	svc.mu.Unlock()
	cancelSync()
	waitIdle := func() {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			svc.mu.Lock()
			busy := svc.syncing
			svc.mu.Unlock()
			if !busy {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the sync worker never finished")
			}
		}
	}
	waitIdle()

	svc.mu.Lock()
	svc.eng = eng
	svc.mu.Unlock()
	svc.Changed()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("a new worker did not start after the old one left")
	}
	waitIdle()
}
