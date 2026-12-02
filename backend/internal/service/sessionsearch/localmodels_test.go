package sessionsearch_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/sessionsearch"
)

func TestLocalModelsSearchFallsBackToTheRunnerSnapshot(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	f := newFixture(t, sessionsearch.TranscriptRoots{AOStateDir: root})
	seedTUIProject(t, f.store, "proj")
	const nativeID = "lm-0123456789abcdef01234567"
	session, err := f.store.CreateSession(ctx, domain.SessionRecord{
		ID: "local-session", ProjectID: "proj", Harness: domain.HarnessLocalModels, Mode: domain.SessionModeChat, Kind: domain.KindWorker,
		Metadata:  domain.SessionMetadata{ProviderConversationID: nativeID, ControllerGeneration: "generation-local-session"},
		Activity:  domain.Activity{State: domain.ActivityIdle, LastActivityAt: testNow},
		CreatedAt: testNow, UpdatedAt: testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := writeTranscript(t, root, filepath.Join("local-models", "sessions", nativeID+".json"),
		`{"version":1,"messages":[{"id":"u","role":"user","content":"hydrogenseed"},`+
			`{"id":"a","role":"assistant","thinking":"hiddenreasoning","content":"initialreply","toolCalls":[{"Name":"read_file","Arguments":"{\"path\":\"seedfile.txt\"}"}]},`+
			`{"id":"tool","role":"tool","content":"toolresultseed"}]}`)
	if _, err := f.svc.IndexAll(ctx); err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"hydrogenseed", "initialreply", "toolresultseed", "seedfile.txt"} {
		if got := search(t, f.svc, needle).Results; len(got) != 1 || got[0].SessionID != string(session.ID) {
			t.Fatalf("search %q: %+v", needle, got)
		}
	}
	if got := search(t, f.svc, "hiddenreasoning").Results; len(got) != 0 {
		t.Fatalf("reasoning indexed: %+v", got)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"messages":[{"id":"a","role":"assistant","content":"rewrittenreply"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := search(t, f.svc, "initialreply").Results; len(got) != 0 {
		t.Fatalf("stale snapshot indexed: %+v", got)
	}
	if got := search(t, f.svc, "rewrittenreply").Results; len(got) != 1 {
		t.Fatalf("replacement not indexed: %+v", got)
	}
	const conversation = "local-conversation"
	if _, err := f.store.CreateConversation(ctx, conversation, domain.ConversationScopeSession, session.ProjectID, session.ID, testNow); err != nil {
		t.Fatal(err)
	}
	appendUserMessage(t, f.store, session, conversation, "message", "turn", "canonicalchatreply")
	if _, err := f.svc.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := search(t, f.svc, "rewrittenreply").Results; len(got) != 0 {
		t.Fatalf("superseded snapshot indexed: %+v", got)
	}
	if got := search(t, f.svc, "canonicalchatreply").Results; len(got) != 1 || got[0].MessageID != "message" {
		t.Fatalf("canonical chat row not indexed: %+v", got)
	}
}
