package session

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

type fakeArtifactKeeper struct {
	kept []domain.SessionID
	err  error
}

func (k *fakeArtifactKeeper) KeepSession(_ context.Context, id domain.SessionID) error {
	k.kept = append(k.kept, id)
	return k.err
}

func TestDeleteKeepsArtifactsBeforeTheSessionGoes(t *testing.T) {
	mgr := &deletingCommander{fakeCommander: &fakeCommander{}, refuse: map[domain.SessionID]error{}}
	keeper := &fakeArtifactKeeper{}
	svc := NewWithDeps(Deps{Manager: mgr, Store: newFakeStore()})
	svc.SetArtifactKeeper(keeper)

	if err := svc.Delete(context.Background(), "mer-1", false); err != nil {
		t.Fatal(err)
	}
	if len(keeper.kept) != 1 || keeper.kept[0] != "mer-1" || len(mgr.deleted) != 1 {
		t.Fatalf("kept=%v deleted=%v", keeper.kept, mgr.deleted)
	}
}

func TestDeleteIsRefusedWhenArtifactsCannotBeKept(t *testing.T) {
	mgr := &deletingCommander{fakeCommander: &fakeCommander{}, refuse: map[domain.SessionID]error{}}
	keeper := &fakeArtifactKeeper{err: errors.New("the Memories folder D:\\Memories is not there")}
	svc := NewWithDeps(Deps{Manager: mgr, Store: newFakeStore()})
	svc.SetArtifactKeeper(keeper)

	err := svc.Delete(context.Background(), "mer-1", false)
	var apiErr *apierr.Error
	if !errors.As(err, &apiErr) || apiErr.Kind != apierr.KindConflict || apiErr.Code != "SESSION_ARTIFACTS_NOT_KEPT" || !strings.Contains(err.Error(), "is not there") {
		t.Fatalf("err = %v, want a SESSION_ARTIFACTS_NOT_KEPT conflict naming the cause", err)
	}
	if len(mgr.deleted) != 0 {
		t.Fatalf("the session was deleted although its files were not kept: %v", mgr.deleted)
	}
}

func TestDeleteArtifactsIsRefusedWhenTheyCannotBeKept(t *testing.T) {
	st := newFakeStore()
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, IsTerminated: true}
	deleter := &fakeArtifactDeleter{}
	svc := NewWithDeps(Deps{Store: st, DataDir: t.TempDir(), ArtifactDeleter: deleter})
	svc.SetArtifactKeeper(&fakeArtifactKeeper{err: errors.New("copy failed")})

	if err := svc.DeleteArtifacts(context.Background(), "mer-1"); err == nil {
		t.Fatal("artifacts were deleted although they were not kept")
	}
	if len(deleter.deleted) != 0 {
		t.Fatalf("deleted = %v, want nothing", deleter.deleted)
	}
}
