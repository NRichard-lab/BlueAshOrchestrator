package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/localproviders"
)

// Local chat is a plain conversation with the endpoint and model already linked
// to the Local harness in Settings → Harness → Local. It is deliberately the
// only model this route will talk to: there is no provider argument, no account
// lookup, and no hosted fallback, so a conversation that starts here cannot
// leave the machine the linked endpoint runs on. It runs no tools and opens no
// worktree, which is why it does not go through OpenCode the way a Local coding
// worker does; the endpoint and model are the same ones that worker would use.

const (
	// localChatMaxMessages bounds one turn's history. A dashboard conversation is
	// short by design, and the bound keeps a runaway client from filling a local
	// model's context.
	localChatMaxMessages = 40
	// localChatMaxMessageChars bounds one message.
	localChatMaxMessageChars = 8000
	// localChatMaxTotalChars bounds the whole conversation.
	localChatMaxTotalChars = 60000
	// localChatTimeout bounds one generation. Local models answer far slower than
	// the probe budget allows, and a small machine loading weights on the first
	// turn is the normal case, not a failure.
	localChatTimeout = 4 * time.Minute
)

// LocalChatRoute is the route pattern the chat answers on. The REST timeout
// group reads it to give generation a longer budget than an ordinary call.
const LocalChatRoute = "/api/v1/local-providers/chat"

// Unavailable reasons, so the desktop can say which prerequisite is missing
// instead of showing one opaque failure.
const (
	// LocalChatReasonNotLinked means no endpoint and model are linked yet.
	LocalChatReasonNotLinked = "not_linked"
	// LocalChatReasonUnreachable means the linked endpoint did not answer.
	LocalChatReasonUnreachable = "unreachable"
	// LocalChatReasonFailed means the endpoint answered, but not with a reply.
	LocalChatReasonFailed = "failed"
)

// LocalChatMessage is one turn of the conversation sent to the linked model.
type LocalChatMessage struct {
	// Role is system, user or assistant.
	Role string `json:"role"`
	// Content is the message text. Plain text only; this route carries no
	// attachments, images or tool calls.
	Content string `json:"content"`
}

// LocalChatRequest is one conversation to continue. The caller owns the whole
// prompt, including any system message: this route adds no instructions of its
// own and reads none of the user's projects, sessions or files.
type LocalChatRequest struct {
	Messages []LocalChatMessage `json:"messages"`
}

// LocalChatResponse is the linked model's reply, with the endpoint and model
// that produced it so the desktop can name what answered.
type LocalChatResponse struct {
	Reply    string `json:"reply"`
	Model    string `json:"model"`
	Endpoint string `json:"endpoint"`
}

// LocalChatUnavailable says the linked Local model could not answer, and which
// prerequisite is missing. Reason is one of the LocalChatReason constants.
type LocalChatUnavailable struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
}

func (c *LocalProvidersController) chat(w http.ResponseWriter, r *http.Request) {
	var body LocalChatRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		envelope.WriteJSON(w, http.StatusBadRequest, LocalProviderError{Error: "invalid JSON body"})
		return
	}
	messages, err := validateLocalChatMessages(body.Messages)
	if err != nil {
		envelope.WriteJSON(w, http.StatusBadRequest, LocalProviderError{Error: err.Error()})
		return
	}
	endpoint, link, baseURL, err := localproviders.ResolveLink(c.DataDir)
	if err != nil {
		// Not linked is the ordinary first-run state, not a server fault: the
		// desktop turns it into "link an endpoint" rather than an error.
		reason := LocalChatReasonFailed
		if errors.Is(err, localproviders.ErrNotLinked) {
			reason = LocalChatReasonNotLinked
		}
		envelope.WriteJSON(w, http.StatusConflict, LocalChatUnavailable{Error: err.Error(), Reason: reason})
		return
	}
	reply, reason, err := c.completeLocalChat(r.Context(), baseURL, link, messages)
	if err != nil {
		envelope.WriteJSON(w, http.StatusBadGateway, LocalChatUnavailable{Error: err.Error(), Reason: reason})
		return
	}
	envelope.WriteJSON(w, http.StatusOK, LocalChatResponse{
		Reply:    reply,
		Model:    localproviders.ModelIDFromOpenCode(link.Model),
		Endpoint: endpoint.Name,
	})
}

// validateLocalChatMessages keeps a conversation to plain text in the three
// roles an OpenAI-compatible endpoint understands, bounded in count and size,
// and ending on the person's own message so there is something to answer.
func validateLocalChatMessages(in []LocalChatMessage) ([]LocalChatMessage, error) {
	out := make([]LocalChatMessage, 0, len(in))
	total := 0
	for _, message := range in {
		role := strings.TrimSpace(message.Role)
		switch role {
		case "system", "user", "assistant":
		default:
			return nil, fmt.Errorf("unsupported message role %q", message.Role)
		}
		content := strings.TrimSpace(message.Content)
		if content == "" {
			return nil, errors.New("a message may not be empty")
		}
		if len(content) > localChatMaxMessageChars {
			return nil, fmt.Errorf("a message may not exceed %d characters", localChatMaxMessageChars)
		}
		total += len(content)
		out = append(out, LocalChatMessage{Role: role, Content: content})
	}
	if len(out) == 0 {
		return nil, errors.New("messages is required")
	}
	if len(out) > localChatMaxMessages {
		return nil, fmt.Errorf("a conversation may not exceed %d messages", localChatMaxMessages)
	}
	if total > localChatMaxTotalChars {
		return nil, fmt.Errorf("a conversation may not exceed %d characters", localChatMaxTotalChars)
	}
	if out[len(out)-1].Role != "user" {
		return nil, errors.New("the last message must be the user's")
	}
	return out, nil
}

// openAIChatRequest is the OpenAI-compatible body both Ollama's /v1 surface and
// llama.cpp-style servers accept. Streaming is off: one reply per request keeps
// this route inside the ordinary REST shape.
type openAIChatRequest struct {
	Model    string             `json:"model"`
	Messages []LocalChatMessage `json:"messages"`
	Stream   bool               `json:"stream"`
}

type openAIChatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// completeLocalChat asks the linked endpoint for one reply. The returned reason
// is a LocalChatReason constant describing the failure for the desktop.
func (c *LocalProvidersController) completeLocalChat(
	ctx context.Context,
	baseURL string,
	link localproviders.Link,
	messages []LocalChatMessage,
) (reply string, reason string, err error) {
	model := localproviders.ModelIDFromOpenCode(link.Model)
	payload, err := json.Marshal(openAIChatRequest{Model: model, Messages: messages, Stream: false})
	if err != nil {
		return "", LocalChatReasonFailed, err
	}
	ctx, cancel := context.WithTimeout(ctx, localChatTimeout)
	defer cancel()
	url := strings.TrimRight(baseURL, "/") + "/chat/completions"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "", LocalChatReasonFailed, err
	}
	request.Header.Set("Content-Type", "application/json")
	// Keyless local servers still need a bearer the OpenAI client shape accepts;
	// EffectiveAPIKey supplies a non-secret placeholder. Never logged.
	request.Header.Set("Authorization", "Bearer "+localproviders.EffectiveAPIKey(link))

	// The probe client this controller builds elsewhere is deliberately
	// impatient (two seconds); generation is not. An injected client is used as
	// given, and the context deadline above bounds either one.
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: localChatTimeout}
	}
	response, err := client.Do(request)
	if err != nil {
		return "", LocalChatReasonUnreachable, fmt.Errorf("linked endpoint did not answer: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	// Bounded read: a misaddressed URL may answer with a whole web page.
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return "", LocalChatReasonUnreachable, fmt.Errorf("linked endpoint did not answer: %w", err)
	}
	var decoded openAIChatResponse
	// A non-2xx answer carries the server's own reason often enough to decode first.
	decodeErr := json.Unmarshal(raw, &decoded)
	if response.StatusCode < 200 || response.StatusCode > 299 {
		if decodeErr == nil && decoded.Error != nil && strings.TrimSpace(decoded.Error.Message) != "" {
			return "", LocalChatReasonFailed, fmt.Errorf("linked endpoint answered %s: %s", response.Status, decoded.Error.Message)
		}
		return "", LocalChatReasonFailed, fmt.Errorf("linked endpoint answered %s", response.Status)
	}
	if decodeErr != nil {
		return "", LocalChatReasonFailed, fmt.Errorf("linked endpoint did not answer with a chat completion: %w", decodeErr)
	}
	if decoded.Error != nil && strings.TrimSpace(decoded.Error.Message) != "" {
		return "", LocalChatReasonFailed, errors.New(decoded.Error.Message)
	}
	for _, choice := range decoded.Choices {
		if text := strings.TrimSpace(choice.Message.Content); text != "" {
			return text, "", nil
		}
	}
	return "", LocalChatReasonFailed, fmt.Errorf("model %q returned an empty reply", model)
}
