package filehistory

import (
	"context"
	"errors"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// ErrNoStore reports that session files have nowhere to be recorded: the
// Memories store is not wired or cannot be used.
var ErrNoStore = errors.New("session files are unavailable: no Memories store")

// unavailableStore answers reads with nothing and refuses writes. It stands in
// until the daemon wires the Memories catalog; nothing is recorded elsewhere.
type unavailableStore struct{}

func (unavailableStore) AddSessionArtifacts(context.Context, domain.SessionID, []domain.SessionArtifactRegistration, time.Time) ([]string, bool, error) {
	return nil, false, ErrNoStore
}

func (unavailableStore) ListSessionArtifactsForSessions(context.Context, []domain.SessionID) (map[domain.SessionID][]domain.SessionArtifactRecord, error) {
	return map[domain.SessionID][]domain.SessionArtifactRecord{}, nil
}

func (unavailableStore) ClearSessionArtifacts(context.Context, domain.SessionID) error { return nil }

func (unavailableStore) RemoveSessionArtifact(context.Context, domain.SessionID, string) error {
	return nil
}

func (unavailableStore) ListLatestSessionArtifactVersions(context.Context, domain.SessionID) ([]domain.SessionArtifactVersion, error) {
	return nil, nil
}

func (unavailableStore) AppendSessionArtifactVersion(context.Context, domain.SessionArtifactVersion, int) (domain.SessionArtifactVersion, []string, error) {
	return domain.SessionArtifactVersion{}, nil, ErrNoStore
}

func (unavailableStore) ListSessionArtifactVersions(context.Context, domain.SessionID, string) ([]domain.SessionArtifactVersion, error) {
	return nil, nil
}

func (unavailableStore) CountSessionArtifactVersionsBySHA(context.Context, domain.SessionID, string) (int64, error) {
	return 1, nil // unknown: never report content as unused
}

func (unavailableStore) DeleteSessionArtifactVersions(context.Context, domain.SessionID) error {
	return nil
}

func (unavailableStore) DeleteSessionArtifactPathVersions(context.Context, domain.SessionID, string) ([]string, error) {
	return nil, nil
}

func (unavailableStore) ListSessionArtifacts(context.Context, domain.SessionID) ([]domain.SessionArtifactRecord, error) {
	return nil, nil
}

func (unavailableStore) ApplySessionArtifactChanges(context.Context, domain.SessionID, domain.SessionArtifactChanges) ([]string, error) {
	return nil, ErrNoStore
}
