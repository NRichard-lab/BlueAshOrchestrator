package sessionsearch

import (
	"context"
	"errors"
	"io/fs"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/localagent"
)

const localModelsFormat = "local-models-v1"

func (s *Service) planLocalModels(ctx context.Context, plan nativePlan) nativePlan {
	if plan.target.HasChatTranscript {
		// The daemon's active branch is authoritative once it has messages.
		// Keeping a second copy would inflate match counts and surface edits or
		// rollbacks from a branch the UI no longer shows.
		if plan.previous.DocCount != 0 {
			plan.outcome, plan.reset = nativeMissing, true
		}
		return plan
	}
	file, err := localagent.OpenTranscript(s.roots.AOStateDir, plan.target.NativeSessionID)
	if errors.Is(err, fs.ErrNotExist) {
		plan.outcome, plan.reset = nativeMissing, plan.previous.DocCount > 0
		return plan
	}
	if err != nil {
		plan.outcome, plan.err = nativeFailed, err
		return plan
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = errors.New("transcript is not a regular file")
		}
		plan.outcome, plan.err = nativeFailed, err
		return plan
	}
	plan.path, plan.info, plan.format = file.Name(), info, localModelsFormat
	plan.outcome = nativeRead
	if prev := plan.previous; prev.State == domain.SessionSearchSourceActive && prev.Path == plan.path &&
		prev.Fingerprint == plan.format && prev.FileSize == info.Size() && prev.FileMtime == info.ModTime().UnixNano() {
		plan.upToDate = true
		return plan
	}
	entries, err := localagent.ReadTranscript(file)
	if err != nil {
		plan.outcome, plan.err = nativeFailed, err
		return plan
	}
	plan.now = s.now()
	for index, entry := range entries {
		if err := ctx.Err(); err != nil {
			plan.outcome, plan.err = nativeFailed, err
			return plan
		}
		for _, line := range localModelLines(entry, int64(index)) {
			plan.docs = append(plan.docs, nativeDocs(plan.sourceKey, plan.target, line, plan.now)...)
		}
	}
	if doc, ok := s.sessionTitleDoc(plan.sourceKey, plan.target); ok {
		plan.docs = append(plan.docs, doc)
	}
	return plan
}

func localModelLines(message localagent.TranscriptMessage, offset int64) []nativeLine {
	switch message.Role {
	case "user":
		return []nativeLine{{kind: domain.SessionSearchKindUser, text: message.Content, offset: offset}}
	case "assistant":
		lines := make([]nativeLine, 0, len(message.Calls)+1)
		if message.Content != "" {
			lines = append(lines, nativeLine{kind: domain.SessionSearchKindAssistant, text: message.Content, offset: offset})
		}
		for i, call := range message.Calls {
			lines = append(lines, nativeLine{kind: domain.SessionSearchKindTool, text: toolCallText(call.Name, toolArgument([]byte(call.Arguments))), offset: offset, ordinal: i + 1})
		}
		return lines
	case "tool":
		return []nativeLine{{kind: domain.SessionSearchKindTool, text: toolOutputText(message.Content), offset: offset}}
	default:
		return nil
	}
}
