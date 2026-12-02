package chat_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/localmodels"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/localmodelsacp"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/localproviders"
	"github.com/aoagents/agent-orchestrator/backend/internal/localproviders/localproviderstest"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

type localModelsSwitchRegistry struct {
	fakeRegistry
	local ports.ChatDriver
}

func (r localModelsSwitchRegistry) Driver(h domain.AgentHarness) (ports.ChatDriver, error) {
	if h == domain.HarnessLocalModels {
		return r.local, nil
	}
	return r.fakeRegistry.Driver(h)
}

func TestProviderSwitchToBuiltInLocalModels(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	defer stop()
	dir := t.TempDir()
	t.Setenv(localproviders.DataDirEnv, dir)
	server := localproviderstest.NewOllama(t, localproviderstest.OllamaModel{
		Name: "tiny", Capabilities: []string{"completion"}, MaxContext: 8192,
	})
	server.OllamaChat("", "local response")
	if _, err := localproviders.Add(dir, server.Endpoint("lab", localproviders.KindOllama)); err != nil {
		t.Fatal(err)
	}
	st := openStore(t)
	source := newFakeConversation()
	registry := localModelsSwitchRegistry{
		fakeRegistry: fakeRegistry{driver: fakeDriver{conv: source}},
		local:        localmodelsacp.New(localmodels.New(), nil),
	}
	var ids atomic.Uint64
	svc := chatsvc.New(chatsvc.Options{
		Store: st, Sessions: st, Reader: fullSnapshotReader(st), Drivers: registry, DataDir: dir,
		Activity: &recordingActivity{}, NewID: func() string { return fmt.Sprintf("local-switch-%d", ids.Add(1)) },
	})
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		svc.StopAll(closeCtx)
		if err := persistenthost.Shutdown(closeCtx, dir, string(testSession)); err != nil {
			t.Errorf("stop local ACP host: %v", err)
		}
	})
	ctrl, err := svc.Start(ctx, chatsvc.StartConfig{
		SessionID: testSession, ProjectID: testProject, Kind: domain.KindWorker, Harness: domain.HarnessCodex,
		DataDir: dir, WorkspacePath: t.TempDir(), SystemPrompt: "full instructions omitted by compact",
	})
	if err != nil {
		t.Fatal(err)
	}
	session, found, err := st.GetSession(ctx, testSession)
	if err != nil || !found {
		t.Fatalf("source session found=%v err=%v", found, err)
	}
	session.Metadata.ProviderConversationID = source.ProviderConversationID()
	session.Metadata.ControllerGeneration = ctrl.Generation()
	if err := st.UpdateSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	h := &harness{st: st, svc: svc, ctrl: ctrl, conv: source}
	completeTurn(t, h, "remember tundra", "provider-turn-1")
	h.awaitSnapshot(t, func(snapshot store.ConversationSnapshot) bool {
		return len(snapshot.Turns) == 1 && snapshot.Turns[0].State == domain.TurnStateCompleted
	})
	if err := svc.SwitchProvider(ctx, testSession, domain.ProviderSwitchRequest{TargetHarness: domain.HarnessLocalModels, Model: "lab/tiny"}); err != nil {
		t.Fatal(err)
	}
	server.RequireNoGeneration(t)
	if _, err := svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "Automated update", Origin: domain.MessageOriginAutomation}); !errors.Is(err, ports.ErrBackgroundPromptsDisabled) {
		t.Fatalf("automation = %v", err)
	}
	session, found, err = st.GetSession(ctx, testSession)
	if err != nil || !found || session.Harness != domain.HarnessLocalModels || !strings.HasPrefix(session.Metadata.ProviderConversationID, "lm-") {
		t.Fatalf("switch owner = %+v, found=%v err=%v", session, found, err)
	}
	if _, err := svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "What did I ask you to remember?", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	awaitACPReplay(ctx, t, "local model answer", func() bool {
		snapshot, err := st.LoadConversationSnapshot(ctx, ctrl.ConversationID())
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range snapshot.Messages {
			if message.Role == domain.MessageRoleAssistant && message.Text == "local response" {
				return true
			}
		}
		return false
	})
	requests := server.Bodies("POST /api/chat")
	if len(requests) != 1 || !strings.Contains(requests[0], "remember tundra") ||
		!strings.Contains(requests[0], "What did I ask you to remember?") ||
		strings.Contains(requests[0], "full instructions omitted by compact") {
		t.Fatalf("unexpected generation requests: %v", requests)
	}
}
