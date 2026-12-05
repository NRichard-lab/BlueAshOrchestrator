package memoriessvc

import (
	"context"
	"testing"
	"time"
)

// A start in flight owns a running server that the service does not name yet.
// Shutting down, or stopping the engine, has to end that start and wait for it,
// or the server and its database outlive the daemon.
func TestCloseEndsAnEngineStartInFlightAndWaitsForIt(t *testing.T) {
	for name, stop := range map[string]func(*Service){
		"close": func(s *Service) { s.Close(context.Background()) },
		"stop":  func(s *Service) { s.EngineStop(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			svc := New(Config{})
			svc.mu.Lock()
			work, finish := svc.beginEngineWorkLocked(context.Background())
			svc.mu.Unlock()
			released := make(chan struct{})
			go func() {
				<-work.Done()
				// Letting go of the server takes a moment.
				time.Sleep(100 * time.Millisecond)
				close(released)
				finish()
			}()

			stop(svc)

			select {
			case <-released:
			default:
				t.Fatal("returned before the start in flight had let go of its processes")
			}
			svc.mu.Lock()
			left := svc.workCancel != nil || svc.workDone != nil
			svc.mu.Unlock()
			if left {
				t.Fatal("the finished work is still registered")
			}
		})
	}
}

func TestStopWithNoEngineWorkReturnsAtOnce(t *testing.T) {
	svc := New(Config{})
	done := make(chan struct{})
	go func() {
		svc.EngineStop(context.Background())
		svc.Close(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stopping an idle engine blocked")
	}
}
