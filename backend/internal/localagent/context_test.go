package localagent

import (
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/localagent/generate"
)

func TestTrimToolResultsKeepsHistoryStructure(t *testing.T) {
	messages := []generate.Message{
		{Role: generate.RoleUser, Content: "Read the files"},
		{Role: generate.RoleAssistant, Calls: []generate.ToolCall{{ID: "first", Name: "read_file", Arguments: `{"path":"first"}`}}},
		{Role: generate.RoleTool, ToolID: "first", Content: strings.Repeat("a", 150)},
		{Role: generate.RoleAssistant, Calls: []generate.ToolCall{{ID: "second", Name: "read_file", Arguments: `{"path":"second"}`}}},
		{Role: generate.RoleTool, ToolID: "second", Content: strings.Repeat("b", 150)},
	}
	if !trimToolResults(messages, 120, generate.Usage{}) {
		t.Fatal("tool output over budget was retained")
	}
	if messages[2].ToolID != "first" || messages[2].Content != "[Older tool output trimmed]" || len(messages[4].Content) != 150 {
		t.Fatalf("trimmed history = %+v", messages)
	}
}
