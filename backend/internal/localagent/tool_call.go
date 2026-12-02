package localagent

import (
	"context"
	"errors"
	"fmt"
	"os"

	acp "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/localagent/generate"
	"github.com/aoagents/agent-orchestrator/backend/internal/localagent/tools"
)

const maxToolRounds = 25

func toolDefinitions() []generate.Tool {
	definitions := tools.Definitions()
	result := make([]generate.Tool, 0, len(definitions))
	for _, def := range definitions {
		properties := map[string]any{}
		for _, field := range def.Required {
			properties[field] = map[string]string{"type": "string"}
		}
		if def.Name == "list_files" || def.Name == "search_files" {
			properties["pattern"] = map[string]string{"type": "string"}
		}
		result = append(result, generate.Tool{Type: "function", Function: generate.Function{
			Name: def.Name, Description: def.Description,
			Parameters: map[string]any{"type": "object", "properties": properties, "required": def.Required},
		}})
	}
	return result
}

func (a *Agent) executeTool(ctx context.Context, sessionID acp.SessionId, cwd string, call generate.ToolCall, send func(acp.SessionUpdate)) TranscriptMessage {
	result := TranscriptMessage{ID: newMessageID(), Role: generate.RoleTool, ToolID: call.ID, ToolName: call.Name}
	id := acp.ToolCallId(result.ID)
	kind := acp.ToolKindOther
	title := call.Name
	var def tools.Definition
	for _, candidate := range tools.Definitions() {
		if call.Name == candidate.Name {
			def = candidate
			break
		}
	}
	var input tools.Input
	err := errors.New("tool is unavailable")
	if def.Name != "" {
		input, err = def.Parse(call.Arguments)
		if err == nil {
			title = fmt.Sprintf("%s %s", def.Name, input.Path)
		}
		kind = acp.ToolKindRead
		if def.Mutates {
			kind = acp.ToolKindEdit
		} else if def.Name == "search_files" {
			kind = acp.ToolKindSearch
		}
	}
	raw := map[string]any{"path": input.Path}
	if def.Mutates && err == nil {
		raw["content"] = input.Content
		raw["old_text"] = input.OldText
		raw["new_text"] = input.NewText
	}
	send(acp.StartToolCall(id, title, acp.WithStartKind(kind), acp.WithStartStatus(acp.ToolCallStatusPending), acp.WithStartRawInput(raw)))
	var root *os.Root
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil {
		root, err = tools.OpenWorkspace(cwd)
		if root != nil {
			defer func() { _ = root.Close() }()
		}
	}
	if err == nil && def.Mutates {
		err = a.approveTool(ctx, sessionID, acp.ToolCallUpdate{ToolCallId: id, Title: &title, Kind: &kind, RawInput: raw})
	}
	if err == nil {
		send(acp.UpdateToolCall(id, acp.WithUpdateStatus(acp.ToolCallStatusInProgress)))
		result.Content, err = def.Run(ctx, root, input)
	}
	status := acp.ToolCallStatusCompleted
	if err != nil {
		result.Content = "Tool error: " + err.Error()
		status = acp.ToolCallStatusFailed
	}
	result.ToolTitle, result.ToolKind, result.ToolStatus = title, kind, status
	send(acp.UpdateToolCall(id, acp.WithUpdateStatus(status), acp.WithUpdateRawOutput(result.Content)))
	return result
}

func (a *Agent) approveTool(ctx context.Context, sessionID acp.SessionId, tool acp.ToolCallUpdate) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const allow acp.PermissionOptionId = "allow_once"
	response, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
		SessionId: sessionID, ToolCall: tool, Options: []acp.PermissionOption{
			{OptionId: allow, Kind: acp.PermissionOptionKindAllowOnce, Name: "Allow once"},
			{OptionId: "reject_once", Kind: acp.PermissionOptionKindRejectOnce, Name: "Deny"},
		},
	})
	if err != nil || response.Outcome.Cancelled != nil || response.Outcome.Selected == nil || response.Outcome.Selected.OptionId != allow {
		return errors.New("permission denied")
	}
	return ctx.Err()
}
