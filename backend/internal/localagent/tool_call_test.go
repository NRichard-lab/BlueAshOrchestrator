package localagent_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/localagent"
	"github.com/aoagents/agent-orchestrator/backend/internal/localproviders"
	"github.com/aoagents/agent-orchestrator/backend/internal/localproviders/localproviderstest"
)

func TestOllamaToolPermission(t *testing.T) {
	for _, tc := range []struct {
		name, option, result string
		fail, write          bool
	}{
		{"allowed", "allow_once", "File saved.", false, true},
		{"denied", "reject_once", "permission denied", false, false},
		{"unknown option", "unoffered", "permission denied", false, false},
		{"RPC failure", "", "permission denied", true, false},
		{"cancelled outcome", "", "permission denied", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t)
			const route = "POST /api/chat"
			fx.server.Handle(route, func(w http.ResponseWriter, _ *http.Request) {
				if len(fx.server.Bodies(route)) == 1 {
					_, _ = io.WriteString(w, `{"message":{"tool_calls":[{"function":{"name":"write_file","arguments":{"path":"created.txt","content":"approved"}}}]},"done":true}`+"\n")
					return
				}
				_, _ = io.WriteString(w, `{"message":{"content":"Done"},"done":true}`+"\n")
			})
			var approvals atomic.Int32
			client := &recordingClient{permission: func(_ context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
				approvals.Add(1)
				if req.ToolCall.Kind == nil || *req.ToolCall.Kind != acp.ToolKindEdit || req.ToolCall.Title == nil || !strings.Contains(*req.ToolCall.Title, "created.txt") {
					t.Errorf("unexpected approval: %+v", req)
				}
				if tc.fail {
					return acp.RequestPermissionResponse{}, errors.New("disconnected")
				}
				outcome := acp.NewRequestPermissionOutcomeCancelled()
				if tc.option != "" {
					outcome = acp.NewRequestPermissionOutcomeSelected(acp.PermissionOptionId(tc.option))
				}
				return acp.RequestPermissionResponse{Outcome: outcome}, nil
			}}
			conn := connectWithClient(t, localagent.Options{DataDir: fx.dataDir, Model: "lab/qwen3.8:27b", Generation: fx.server.OnlyClient(), Metadata: fx.server.OnlyClient()}, client)
			cwd := t.TempDir()
			session, err := conn.NewSession(context.Background(), acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
			if err != nil {
				t.Fatal(err)
			}
			fx.server.RequireNoGeneration(t)
			if _, err := prompt(t, conn, session.SessionId, "Save a note."); err != nil {
				t.Fatal(err)
			}
			bodies := fx.server.Bodies(route)
			if len(bodies) != 2 || !strings.Contains(bodies[0], `"tools":`) || !strings.Contains(bodies[1], `"tool_name":"write_file"`) || !strings.Contains(bodies[1], tc.result) {
				t.Fatalf("unexpected model requests: %v", bodies)
			}
			if approvals.Load() != 1 {
				t.Fatalf("approval count = %d", approvals.Load())
			}
			data, err := os.ReadFile(filepath.Join(cwd, "created.txt"))
			if tc.write && (err != nil || string(data) != "approved") || !tc.write && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("workspace file = %q, %v", data, err)
			}
			var started, finished bool
			for _, update := range client.snapshot() {
				started = started || update.ToolCall != nil
				if tool := update.ToolCallUpdate; tool != nil && tool.Status != nil {
					want := acp.ToolCallStatusFailed
					if tc.write {
						want = acp.ToolCallStatusCompleted
					}
					finished = finished || *tool.Status == want
				}
			}
			if !started || !finished {
				t.Fatal("missing tool updates")
			}
			restart, replay := connect(t, localagent.Options{DataDir: fx.dataDir})
			if _, err := restart.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: session.SessionId, Cwd: cwd, McpServers: []acp.McpServer{}}); err != nil {
				t.Fatal(err)
			}
			if len(fx.server.Bodies(route)) != 2 {
				t.Fatal("load generated output")
			}
			for _, update := range replay.snapshot() {
				if update.ToolCallUpdate != nil {
					return
				}
			}
			t.Fatal("tool output did not replay")
		})
	}
}

func TestOpenAIToolFragmentsAndMalformedArguments(t *testing.T) {
	dir := t.TempDir()
	server := localproviderstest.New(t)
	endpoint := server.Endpoint("lab", localproviders.KindOpenAICompatible)
	if _, err := localproviders.Add(dir, endpoint); err != nil {
		t.Fatal(err)
	}
	if _, err := localproviders.SaveSettings(dir, localproviders.Settings{Models: map[string]localproviders.ModelOverride{"lab/coder": {Tools: acp.Ptr(true)}}}); err != nil {
		t.Fatal(err)
	}
	server.HandleJSON("GET /v1/models", map[string]any{"data": []map[string]string{{"id": "coder"}}})
	const route = "POST /v1/chat/completions"
	server.Handle(route, func(w http.ResponseWriter, _ *http.Request) {
		if len(server.Bodies(route)) == 1 {
			_, _ = fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"bad","function":{"name":"read_file","arguments":"{"}},{"index":0,"id":"good","function":{"name":"read_","arguments":"{\"path\":"}}]}}]}`)
			_, _ = fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"file","arguments":"\"note.txt\"}"}}]},"finish_reason":"tool_calls"}]}`)
		} else {
			_, _ = fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Done"},"finish_reason":"stop"}]}`)
		}
		_, _ = fmt.Fprintln(w, "data: [DONE]")
	})
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "note.txt"), []byte("workspace note"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := &recordingClient{permission: func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		t.Error("read attempted to request permission")
		return acp.RequestPermissionResponse{}, errors.New("unexpected permission")
	}}
	conn := connectWithClient(t, localagent.Options{DataDir: dir, Model: "lab/coder", Generation: server.OnlyClient(), Metadata: server.OnlyClient()}, client)
	session, err := conn.NewSession(context.Background(), acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prompt(t, conn, session.SessionId, "Read the note."); err != nil {
		t.Fatal(err)
	}
	bodies := server.Bodies(route)
	if len(bodies) != 2 || !strings.Contains(bodies[1], `"tool_call_id":"good"`) || !strings.Contains(bodies[1], "workspace note") || !strings.Contains(bodies[1], `"tool_call_id":"bad"`) || !strings.Contains(bodies[1], "arguments must be a JSON object") {
		t.Fatalf("unexpected tool follow-up: %v", bodies)
	}
}

func TestDisabledToolsAndShell(t *testing.T) {
	for _, tc := range []struct {
		model, name         string
		disabled, wantTools bool
	}{
		{"qwen3.8:27b", "write_file", true, false},
		{"plain:1b", "write_file", false, false},
		{"qwen3.8:27b", "shell", false, true},
	} {
		t.Run(tc.model+tc.name, func(t *testing.T) {
			fx := newFixture(t)
			const route = "POST /api/chat"
			fx.server.Handle(route, func(w http.ResponseWriter, _ *http.Request) {
				if len(fx.server.Bodies(route)) == 1 {
					_, _ = fmt.Fprintf(w, `{"message":{"tool_calls":[{"function":{"name":%q,"arguments":{"path":"escape","content":"oops"}}}]},"done":true}`, tc.name)
				} else {
					_, _ = io.WriteString(w, `{"message":{"content":"Done"},"done":true}`)
				}
			})
			client := &recordingClient{permission: func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
				t.Error("unavailable tool requested permission")
				return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected("allow_once")}, nil
			}}
			conn := connectWithClient(t, localagent.Options{DataDir: fx.dataDir, Model: "lab/" + tc.model, DisableTools: tc.disabled}, client)
			if _, err := prompt(t, conn, newSession(t, conn), "Try a tool."); err != nil {
				t.Fatal(err)
			}
			calls := fx.server.Bodies(route)
			if len(calls) == 0 || strings.Contains(calls[0], `"tools":`) != tc.wantTools || strings.Contains(calls[0], `"name":"shell"`) {
				t.Fatalf("bad tool advertisement: %v", calls)
			}
			if tc.wantTools && (len(calls) != 2 || !strings.Contains(calls[1], "tool is unavailable")) || !tc.wantTools && len(calls) != 1 {
				t.Fatalf("bad follow-up for unavailable tool: %v", calls)
			}
		})
	}
}

func TestCancelWhileWaitingForToolApproval(t *testing.T) {
	fx := newFixture(t)
	fx.server.HandleJSON("POST /api/chat", map[string]any{"done": true, "message": map[string]any{
		"tool_calls": []map[string]any{{"function": map[string]any{"name": "write_file", "arguments": map[string]string{"path": "created", "content": "test"}}}},
	}})
	requested := make(chan struct{})
	release := make(chan struct{})
	client := &recordingClient{permission: func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		close(requested)
		<-release
		return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected("allow_once")}, nil
	}}
	conn := connectWithClient(t, localagent.Options{DataDir: fx.dataDir, Model: "lab/qwen3.8:27b"}, client)
	defer close(release)
	cwd := t.TempDir()
	session, err := conn.NewSession(context.Background(), acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	finished := make(chan error, 1)
	go func() {
		reply, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: session.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("Write a file.")}})
		if err == nil && reply.StopReason != acp.StopReasonCancelled {
			err = fmt.Errorf("stop reason = %s", reply.StopReason)
		}
		finished <- err
	}()
	select {
	case <-requested:
	case <-ctx.Done():
		t.Fatal("approval was not requested")
	}
	if err := conn.Cancel(ctx, acp.CancelNotification{SessionId: session.SessionId}); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "created")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled write: %v", err)
	}
	if len(fx.server.GenerationRequests()) != 1 {
		t.Fatal("cancelled turn sent a follow-up")
	}
}

func TestToolRefusalIsObservedWithoutAnExtraTurn(t *testing.T) {
	fx := newFixture(t)
	const route = "POST /api/chat"
	fx.server.Handle(route, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"tools":`) {
			http.Error(w, `{"error":"model does not support tools"}`, http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintln(w, `{"message":{"content":"Text reply"},"done":true}`)
	})
	conn, _ := connect(t, localagent.Options{DataDir: fx.dataDir, Model: "lab/qwen3.8:27b", Generation: fx.server.OnlyClient(), Metadata: fx.server.OnlyClient()})
	id := newSession(t, conn)
	fx.server.RequireNoGeneration(t)
	if _, err := prompt(t, conn, id, "First turn"); err != nil {
		t.Fatal(err)
	}
	endpoint, err := localproviders.Lookup(fx.dataDir, "lab")
	if err != nil {
		t.Fatal(err)
	}
	detected, err := localproviders.Inspect(context.Background(), fx.server.OnlyClient(), endpoint, "qwen3.8:27b")
	if err != nil {
		t.Fatal(err)
	}
	observed := localproviders.ResolveCapabilities(fx.dataDir, endpoint, detected, localproviders.ModelOverride{})
	if !observed.Verified || observed.Tools.Value || observed.Tools.Source != localproviders.SourceObserved || observed.Thinking.Source != localproviders.SourceObserved || observed.Context.Source != localproviders.SourceObserved {
		t.Fatalf("observed = %+v", observed)
	}
	if _, err := prompt(t, conn, id, "Second turn"); err != nil {
		t.Fatal(err)
	}
	bodies := fx.server.Bodies(route)
	if len(bodies) != 3 || !strings.Contains(bodies[0], `"tools":`) || strings.Contains(bodies[1], `"tools":`) || strings.Contains(bodies[2], `"tools":`) {
		t.Fatalf("unexpected requests: %v", bodies)
	}
}

func TestCompactOnlyRunsWhenRequested(t *testing.T) {
	fx := newFixture(t)
	fx.server.OllamaChat("", "Original answer.")
	conn, _ := connect(t, localagent.Options{DataDir: fx.dataDir, Model: "lab/qwen3.8:27b"})
	id := newSession(t, conn)
	if _, err := prompt(t, conn, id, "Old detail."); err != nil {
		t.Fatal(err)
	}
	fx.server.OllamaChat("", "Summary to retain.")
	if _, err := prompt(t, conn, id, "/compact"); err != nil {
		t.Fatal(err)
	}
	fx.server.OllamaChat("", "Next answer.")
	if _, err := prompt(t, conn, id, "Follow up."); err != nil {
		t.Fatal(err)
	}
	bodies := fx.server.Bodies("POST /api/chat")
	if len(bodies) != 3 || !strings.Contains(bodies[1], "Summarize the conversation") || strings.Contains(bodies[1], `"tools":`) || !strings.Contains(bodies[1], "Old detail.") || !strings.Contains(bodies[2], "Summary to retain.") || strings.Contains(bodies[2], "Old detail.") {
		t.Fatalf("unexpected compaction requests: %v", bodies)
	}
}

func TestToolLoopStopsAtRoundLimit(t *testing.T) {
	fx := newFixture(t)
	fx.server.HandleJSON("POST /api/chat", map[string]any{"done": true, "message": map[string]any{
		"tool_calls": []map[string]any{{"function": map[string]any{"name": "list_files", "arguments": map[string]string{"path": "."}}}},
	}})
	conn, client := connect(t, localagent.Options{DataDir: fx.dataDir, Model: "lab/qwen3.8:27b"})
	if _, err := prompt(t, conn, newSession(t, conn), "Try repeatedly."); err != nil {
		t.Fatal(err)
	}
	reply, _, _ := client.text()
	if len(fx.server.GenerationRequests()) != 26 || !strings.Contains(reply, "Stopped after 25 tool rounds.") {
		t.Fatalf("requests = %d, reply = %q", len(fx.server.GenerationRequests()), reply)
	}
}
