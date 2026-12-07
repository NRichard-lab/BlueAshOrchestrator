package controllers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
)

// localChatFixture stands up the controller with one endpoint added and linked,
// behind a fake OpenAI-compatible server the test controls.
func localChatFixture(t *testing.T, chat http.HandlerFunc) (*chi.Mux, *[]map[string]any) {
	t.Helper()
	var seen []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "coder-v1"}}})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["__authorization"] = r.Header.Get("Authorization")
			seen = append(seen, body)
			chat(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	dir := t.TempDir()
	ctrl := &controllers.LocalProvidersController{DataDir: dir, Client: server.Client()}
	r := chi.NewRouter()
	ctrl.Register(r)

	add := httptest.NewRequest(http.MethodPost, "/local-providers",
		strings.NewReader(`{"name":"lab","baseUrl":"`+server.URL+`","kind":"openai-compatible"}`))
	add.Header.Set("Content-Type", "application/json")
	addRec := httptest.NewRecorder()
	r.ServeHTTP(addRec, add)
	if addRec.Code != http.StatusOK {
		t.Fatalf("add endpoint status = %d body=%s", addRec.Code, addRec.Body.String())
	}
	return r, &seen
}

func linkLocalChat(t *testing.T, r *chi.Mux, body string) {
	t.Helper()
	put := httptest.NewRequest(http.MethodPut, "/local-providers/harness-link", strings.NewReader(body))
	put.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, put)
	if rec.Code != http.StatusOK {
		t.Fatalf("link status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func postLocalChat(t *testing.T, r *chi.Mux, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/local-providers/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestLocalChatAnswersFromTheLinkedEndpointAndModel(t *testing.T) {
	r, seen := localChatFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": " Two workers need you. "}}},
		})
	})
	linkLocalChat(t, r, `{"endpointName":"lab","model":"coder-v1","apiKey":"secret-token"}`)

	rec := postLocalChat(t, r, `{"messages":[
		{"role":"system","content":"Answer from this snapshot."},
		{"role":"user","content":"What needs my attention?"}
	]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Reply    string `json:"reply"`
		Model    string `json:"model"`
		Endpoint string `json:"endpoint"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Reply != "Two workers need you." {
		t.Fatalf("reply = %q", body.Reply)
	}
	if body.Model != "coder-v1" || body.Endpoint != "lab" {
		t.Fatalf("model/endpoint = %q/%q, want the linked pair", body.Model, body.Endpoint)
	}
	if len(*seen) != 1 {
		t.Fatalf("upstream calls = %d, want exactly one", len(*seen))
	}
	// The linked model, the whole conversation, and no streaming.
	sent := (*seen)[0]
	if sent["model"] != "coder-v1" {
		t.Fatalf("sent model = %v", sent["model"])
	}
	if sent["stream"] != false {
		t.Fatalf("sent stream = %v, want false", sent["stream"])
	}
	messages, ok := sent["messages"].([]any)
	if !ok || len(messages) != 2 {
		t.Fatalf("sent messages = %#v, want the system and user turns", sent["messages"])
	}
	// The stored key reaches the endpoint but never the client.
	if sent["__authorization"] != "Bearer secret-token" {
		t.Fatalf("authorization = %v", sent["__authorization"])
	}
	if strings.Contains(rec.Body.String(), "secret-token") {
		t.Fatal("API key must not appear in the chat response")
	}
}

// A keyless local server still gets a bearer, from the non-secret placeholder.
func TestLocalChatSendsPlaceholderKeyWhenNoneIsStored(t *testing.T) {
	r, seen := localChatFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "ok"}}},
		})
	})
	linkLocalChat(t, r, `{"endpointName":"lab","model":"coder-v1"}`)

	if rec := postLocalChat(t, r, `{"messages":[{"role":"user","content":"hi"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := (*seen)[0]["__authorization"]; got != "Bearer local" {
		t.Fatalf("authorization = %v, want the placeholder", got)
	}
}

// Nothing is linked yet: the ordinary first-run state, reported as a missing
// prerequisite rather than a failure, and nothing is called upstream.
func TestLocalChatReportsNotLinked(t *testing.T) {
	r, seen := localChatFixture(t, func(http.ResponseWriter, *http.Request) {
		t.Error("upstream must not be called without a link")
	})

	rec := postLocalChat(t, r, `{"messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Reason != controllers.LocalChatReasonNotLinked {
		t.Fatalf("reason = %q, want %q", body.Reason, controllers.LocalChatReasonNotLinked)
	}
	if body.Error == "" {
		t.Fatal("expected a reason the desktop can show")
	}
	if len(*seen) != 0 {
		t.Fatalf("upstream calls = %d, want none", len(*seen))
	}
}

func TestLocalChatReportsAnEndpointThatWillNotAnswer(t *testing.T) {
	r, _ := localChatFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": "model not loaded"}})
	})
	linkLocalChat(t, r, `{"endpointName":"lab","model":"coder-v1"}`)

	rec := postLocalChat(t, r, `{"messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Reason != controllers.LocalChatReasonFailed {
		t.Fatalf("reason = %q", body.Reason)
	}
	// The server's own reason is kept: it says what to fix.
	if !strings.Contains(body.Error, "model not loaded") {
		t.Fatalf("error = %q, want the endpoint's reason", body.Error)
	}
}

func TestLocalChatReportsAnEmptyReply(t *testing.T) {
	r, _ := localChatFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "   "}}},
		})
	})
	linkLocalChat(t, r, `{"endpointName":"lab","model":"coder-v1"}`)

	rec := postLocalChat(t, r, `{"messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), controllers.LocalChatReasonFailed) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestLocalChatRejectsMalformedConversations(t *testing.T) {
	cases := []struct{ name, body string }{
		{"no messages", `{"messages":[]}`},
		{"empty content", `{"messages":[{"role":"user","content":"   "}]}`},
		{"unsupported role", `{"messages":[{"role":"tool","content":"x"},{"role":"user","content":"hi"}]}`},
		{"not the user's turn", `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"there"}]}`},
		{"oversized message", `{"messages":[{"role":"user","content":"` + strings.Repeat("x", 8001) + `"}]}`},
		{"invalid JSON", `{"messages":`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, seen := localChatFixture(t, func(http.ResponseWriter, *http.Request) {
				t.Error("upstream must not be called for an invalid conversation")
			})
			linkLocalChat(t, r, `{"endpointName":"lab","model":"coder-v1"}`)
			rec := postLocalChat(t, r, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			if len(*seen) != 0 {
				t.Fatalf("upstream calls = %d, want none", len(*seen))
			}
		})
	}
}

// Too many turns is refused before anything is generated.
func TestLocalChatRejectsAnOverlongConversation(t *testing.T) {
	r, _ := localChatFixture(t, func(http.ResponseWriter, *http.Request) {
		t.Error("upstream must not be called for an overlong conversation")
	})
	linkLocalChat(t, r, `{"endpointName":"lab","model":"coder-v1"}`)

	turns := make([]string, 0, 41)
	for i := 0; i < 41; i++ {
		turns = append(turns, `{"role":"user","content":"hi"}`)
	}
	rec := postLocalChat(t, r, `{"messages":[`+strings.Join(turns, ",")+`]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}
