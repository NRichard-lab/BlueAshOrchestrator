package localagent

import (
	"errors"
	"net/http"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/localagent/generate"
)

func emptyReply(message generate.Message) bool {
	return message.Content == "" && message.Thinking == "" && len(message.Calls) == 0
}

func toolsRefused(err error) bool {
	var server *generate.ServerError
	if !errors.As(err, &server) || server.Status != http.StatusBadRequest {
		return false
	}
	message := strings.ToLower(server.Message)
	return strings.Contains(message, "tool") && (strings.Contains(message, "support") || strings.Contains(message, "not allowed"))
}

func plainHistory(messages []generate.Message) []generate.Message {
	var plain []generate.Message
	for _, message := range messages {
		if message.Role == generate.RoleTool {
			continue
		}
		message.Calls = nil
		plain = append(plain, message)
	}
	return plain
}

// Preserve call/result structure while shedding the oldest result bodies.
// Token counts from the previous request inform the estimate when available.
func trimToolResults(messages []generate.Message, contextSize int, previous generate.Usage) bool {
	if contextSize <= 0 {
		return false
	}
	bytesPerToken := 4
	total := 0
	for _, message := range messages {
		total += messageSize(message)
	}
	limit := contextSize * bytesPerToken * 3 / 4
	if previous.PromptTokens+previous.CompletionTokens >= contextSize*3/4 {
		limit = min(limit, total*3/4)
	}
	const omitted = "[Older tool output trimmed]"
	trimmed := false
	for i := range messages {
		if total <= limit {
			break
		}
		message := &messages[i]
		if message.Role != generate.RoleTool || len(message.Content) <= len(omitted) {
			continue
		}
		total -= len(message.Content) - len(omitted)
		message.Content = omitted
		trimmed = true
	}
	return trimmed
}

func messageSize(message generate.Message) int {
	size := len(message.Content) + 16
	for _, call := range message.Calls {
		size += len(call.ID) + len(call.Name) + len(call.Arguments)
	}
	return size
}
