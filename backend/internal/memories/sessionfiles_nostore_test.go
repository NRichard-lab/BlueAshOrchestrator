package memories

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func sessionFilesWithout(reason error) SessionFiles {
	return SessionFiles{
		Open: func(context.Context) (*Store, error) { return nil, reason },
		Ensure: func(context.Context, *Store, domain.SessionID, bool) (string, bool, error) {
			return "", false, errors.New("Ensure must not be reached without a store")
		},
	}
}

// Sessions are created, listed and run on a machine where no Memories folder
// has been chosen, or where the folder cannot be reached. Reading a session's
// files then finds none; it must not fail the session.
func TestSessionFilesReadAsEmptyWithoutAStore(t *testing.T) {
	ctx := context.Background()
	for name, reason := range map[string]error{
		"no folder chosen":   ErrUnconfigured,
		"folder unreachable": fmt.Errorf("%w: the folder is not there", ErrUnavailable),
	} {
		t.Run(name, func(t *testing.T) {
			files := sessionFilesWithout(reason)
			if rows, err := files.ListSessionArtifacts(ctx, "s-1"); err != nil || len(rows) != 0 {
				t.Fatalf("ListSessionArtifacts = %v, %v; want none and no error", rows, err)
			}
			if byID, err := files.ListSessionArtifactsForSessions(ctx, []domain.SessionID{"s-1", "s-2"}); err != nil || len(byID) != 0 {
				t.Fatalf("ListSessionArtifactsForSessions = %v, %v; want none and no error", byID, err)
			}
			if latest, err := files.ListLatestSessionArtifactVersions(ctx, "s-1"); err != nil || len(latest) != 0 {
				t.Fatalf("ListLatestSessionArtifactVersions = %v, %v; want none and no error", latest, err)
			}
			if history, err := files.ListSessionArtifactVersions(ctx, "s-1", "a.html"); err != nil || len(history) != 0 {
				t.Fatalf("ListSessionArtifactVersions = %v, %v; want none and no error", history, err)
			}
			// Unknown is never reported as unused, or content could be deleted on a guess.
			if n, err := files.CountSessionArtifactVersionsBySHA(ctx, "s-1", "abc"); err != nil || n == 0 {
				t.Fatalf("CountSessionArtifactVersionsBySHA = %d, %v; want a non-zero count and no error", n, err)
			}
		})
	}
}

// Writing has nowhere to go without a store, and says so: nothing is recorded
// somewhere else instead.
func TestSessionFilesRefuseWritesWithoutAStore(t *testing.T) {
	ctx := context.Background()
	files := sessionFilesWithout(ErrUnconfigured)
	if _, _, err := files.AddSessionArtifacts(ctx, "s-1", []domain.SessionArtifactRegistration{{Path: "a.html"}}, time.Now()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("AddSessionArtifacts error = %v, want ErrUnavailable", err)
	}
	if _, _, err := files.AppendSessionArtifactVersion(ctx, domain.SessionArtifactVersion{SessionID: "s-1", Path: "a.html"}, 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("AppendSessionArtifactVersion error = %v, want ErrUnavailable", err)
	}
}

// Deleting a session's files when no folder was ever chosen has nothing to do.
// When the folder exists but cannot be reached, "deleted" would be false.
func TestSessionFileDeletesTellNothingToDeleteFromCannotReach(t *testing.T) {
	ctx := context.Background()
	none := sessionFilesWithout(ErrUnconfigured)
	if err := none.ClearSessionArtifacts(ctx, "s-1"); err != nil {
		t.Fatalf("ClearSessionArtifacts with no folder chosen = %v, want nil", err)
	}
	if err := none.RemoveSessionArtifact(ctx, "s-1", "a.html"); err != nil {
		t.Fatalf("RemoveSessionArtifact with no folder chosen = %v, want nil", err)
	}
	if _, err := none.DeleteSessionArtifactPathVersions(ctx, "s-1", "a.html"); err != nil {
		t.Fatalf("DeleteSessionArtifactPathVersions with no folder chosen = %v, want nil", err)
	}

	gone := sessionFilesWithout(fmt.Errorf("%w: the folder is not there", ErrUnavailable))
	if err := gone.ClearSessionArtifacts(ctx, "s-1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ClearSessionArtifacts with the folder unreachable = %v, want ErrUnavailable", err)
	}
	if err := gone.RemoveSessionArtifact(ctx, "s-1", "a.html"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("RemoveSessionArtifact with the folder unreachable = %v, want ErrUnavailable", err)
	}
}
