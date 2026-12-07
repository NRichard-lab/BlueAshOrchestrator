package controllers

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/localproviders"
)

// LocalProvidersController exposes discovery of local model endpoints to the
// desktop settings UI. It wraps the same store and probes as `ao local-provider`.
type LocalProvidersController struct {
	DataDir string
	Client  *http.Client
	// InvalidateLocalAuth marks the Local harness authentication observation
	// stale in the daemon readiness cache. Link save/clear and removal of a
	// linked provider must call it so display Ensure does not keep serving a
	// warm cached status to New Chat.
	InvalidateLocalAuth func()
}

func (c *LocalProvidersController) client() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return &http.Client{Timeout: localproviders.DefaultTimeout}
}

// Register mounts the routes for managing local provider endpoints and the harness link.
func (c *LocalProvidersController) Register(r chi.Router) {
	r.Get("/local-providers", c.list)
	r.Post("/local-providers", c.add)
	// A plain conversation with the linked endpoint and model, and only with
	// those: see local_chat.go.
	r.Post("/local-providers/chat", c.chat)
	r.Get("/local-providers/harness-link", c.getLink)
	r.Put("/local-providers/harness-link", c.putLink)
	r.Delete("/local-providers/harness-link", c.deleteLink)
	r.Delete("/local-providers/{name}", c.remove)
}

// LocalProvider is one local model endpoint and what probing it found.
type LocalProvider struct {
	Name      string   `json:"name"`
	BaseURL   string   `json:"baseUrl"`
	Kind      string   `json:"kind"`
	Builtin   bool     `json:"builtin"`
	Reachable bool     `json:"reachable"`
	Models    []string `json:"models,omitempty"`
	Error     string   `json:"error,omitempty"`
	// HarnessEnv suggests which variable a harness typically reads for this kind.
	HarnessEnv string `json:"harnessEnv"`
}

func harnessEnvFor(kind localproviders.Kind) string {
	if kind == localproviders.KindOllama {
		return "OLLAMA_API_BASE"
	}
	return "OPENAI_BASE_URL"
}

func (c *LocalProvidersController) list(w http.ResponseWriter, r *http.Request) {
	results := localproviders.ProbeAll(r.Context(), c.client(), localproviders.All(c.DataDir))
	out := make([]LocalProvider, 0, len(results))
	for _, result := range results {
		out = append(out, LocalProvider{
			Name: result.Name, BaseURL: result.BaseURL, Kind: string(result.Kind),
			Builtin: result.Builtin, Reachable: result.Reachable, Models: result.Models,
			Error: result.Error, HarnessEnv: harnessEnvFor(result.Kind),
		})
	}
	envelope.WriteJSON(w, http.StatusOK, LocalProvidersResponse{
		Endpoints: out,
		Presets: []LocalProviderPreset{
			{Name: "ollama", BaseURL: "http://127.0.0.1:11434", Kind: "ollama"},
			{Name: "llama.cpp", BaseURL: "http://127.0.0.1:8080", Kind: "openai-compatible"},
			{Name: "bionic", BaseURL: "http://127.0.0.1:1234", Kind: "openai-compatible"},
		},
		Notes: map[string]string{
			"bionic": "Bionic (LM Studio agent app) is treated as a generic OpenAI-compatible server on :1234. Its protocol is not specially verified; if /v1/models answers, discovery lists its models.",
			"lan":    "Non-loopback addresses are only probed after you add them. Use a network you trust.",
			"local":  "Link an endpoint and model here under Settings → Harness → Local (OpenCode 2 required) to use Local alongside Claude and Cursor in project and new Chat pickers. Local issues real chat/completions to that endpoint; discovery alone does not.",
		},
		HarnessLink: c.linkDTO(),
		ProbedAt:    time.Now().UTC().Format(time.RFC3339),
	})
}

// LocalProvidersResponse lists the local model endpoints with what probing
// each one found, the presets offered for adding one, and the harness link.
type LocalProvidersResponse struct {
	Endpoints   []LocalProvider       `json:"endpoints"`
	Presets     []LocalProviderPreset `json:"presets"`
	Notes       map[string]string     `json:"notes"`
	HarnessLink LocalHarnessLink      `json:"harnessLink"`
	ProbedAt    string                `json:"probedAt"`
}

// LocalProviderPreset is a well-known local server offered when adding an endpoint.
type LocalProviderPreset struct {
	Name    string `json:"name"`
	BaseURL string `json:"baseUrl"`
	Kind    string `json:"kind"`
}

// LocalProviderNameParam names a local model endpoint in the path.
type LocalProviderNameParam struct {
	Name string `path:"name" description:"Local endpoint name."`
}

// LocalProviderError is the error body these routes answer with.
type LocalProviderError struct {
	Error string `json:"error"`
}

// LocalHarnessLink says which endpoint and model the Local harness runs on.
type LocalHarnessLink struct {
	Linked        bool   `json:"linked"`
	EndpointName  string `json:"endpointName,omitempty"`
	Model         string `json:"model,omitempty"`
	HasAPIKey     bool   `json:"hasApiKey"`
	OpenCodeModel string `json:"openCodeModel,omitempty"`
	Harness       string `json:"harness"`
	Requires      string `json:"requires"`
}

func (c *LocalProvidersController) linkDTO() LocalHarnessLink {
	dto := LocalHarnessLink{
		Harness:  "local",
		Requires: "OpenCode 2 plus a linked endpoint and model",
	}
	link, ok, err := localproviders.LoadLink(c.DataDir)
	if err != nil || !ok {
		return dto
	}
	dto.Linked = true
	dto.EndpointName = link.EndpointName
	dto.Model = link.Model
	dto.HasAPIKey = strings.TrimSpace(link.APIKey) != ""
	dto.OpenCodeModel = localproviders.OpenCodeModelID(link.Model)
	return dto
}

func (c *LocalProvidersController) getLink(w http.ResponseWriter, _ *http.Request) {
	envelope.WriteJSON(w, http.StatusOK, c.linkDTO())
}

// PutLocalHarnessLinkRequest links the Local harness to an endpoint and model.
type PutLocalHarnessLinkRequest struct {
	EndpointName string `json:"endpointName"`
	Model        string `json:"model"`
	APIKey       string `json:"apiKey"`
}

func (c *LocalProvidersController) putLink(w http.ResponseWriter, r *http.Request) {
	var body PutLocalHarnessLinkRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		envelope.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	saved, err := localproviders.SaveLink(c.DataDir, localproviders.Link{
		EndpointName: body.EndpointName,
		Model:        body.Model,
		APIKey:       body.APIKey,
	})
	if err != nil {
		envelope.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	c.invalidateLocalAuth()
	// Never echo the API key back.
	envelope.WriteJSON(w, http.StatusOK, LocalHarnessLink{
		Linked: true, EndpointName: saved.EndpointName, Model: saved.Model,
		HasAPIKey: strings.TrimSpace(saved.APIKey) != "", OpenCodeModel: localproviders.OpenCodeModelID(saved.Model),
		Harness: "local", Requires: "OpenCode 2 plus a linked endpoint and model",
	})
}

func (c *LocalProvidersController) deleteLink(w http.ResponseWriter, _ *http.Request) {
	if err := localproviders.ClearLink(c.DataDir); err != nil {
		envelope.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	c.invalidateLocalAuth()
	w.WriteHeader(http.StatusNoContent)
}

func (c *LocalProvidersController) invalidateLocalAuth() {
	if c.InvalidateLocalAuth != nil {
		c.InvalidateLocalAuth()
	}
}

// AddLocalProviderRequest adds a local model endpoint.
type AddLocalProviderRequest struct {
	Name    string `json:"name"`
	BaseURL string `json:"baseUrl"`
	Kind    string `json:"kind"`
}

func (c *LocalProvidersController) add(w http.ResponseWriter, r *http.Request) {
	var body AddLocalProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		envelope.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	kind, err := localproviders.ValidateKind(body.Kind)
	if err != nil {
		envelope.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	added, err := localproviders.Add(c.DataDir, localproviders.Endpoint{
		Name: body.Name, BaseURL: body.BaseURL, Kind: kind,
	})
	if err != nil {
		envelope.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	// Removing a linked endpoint leaves the saved link on disk. Re-adding that
	// same endpoint makes ResolveLink succeed again; bust the warm unauthorized cache.
	if link, linked, _ := localproviders.LoadLink(c.DataDir); linked && strings.EqualFold(link.EndpointName, added.Name) {
		if _, _, _, resolveErr := localproviders.ResolveLink(c.DataDir); resolveErr == nil {
			c.invalidateLocalAuth()
		}
	}
	result := localproviders.Probe(r.Context(), c.client(), added)
	envelope.WriteJSON(w, http.StatusOK, LocalProvider{
		Name: result.Name, BaseURL: result.BaseURL, Kind: string(result.Kind),
		Builtin: false, Reachable: result.Reachable, Models: result.Models,
		Error: result.Error, HarnessEnv: harnessEnvFor(result.Kind),
	})
}

func (c *LocalProvidersController) remove(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(chi.URLParam(r, "name"))
	link, linked, _ := localproviders.LoadLink(c.DataDir)
	if err := localproviders.Remove(c.DataDir, name); err != nil {
		envelope.WriteJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	if linked && strings.EqualFold(link.EndpointName, name) {
		c.invalidateLocalAuth()
	}
	w.WriteHeader(http.StatusNoContent)
}
