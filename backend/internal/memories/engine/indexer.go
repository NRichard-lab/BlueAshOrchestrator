package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
)

// SyncReport counts what one Sync did.
type SyncReport struct {
	Indexed   int `json:"indexed"`
	Unchanged int `json:"unchanged"`
	Skipped   int `json:"skipped"`
	Removed   int `json:"removed"`
	Failed    int `json:"failed"`
}

// Sync brings the engine's index in line with the library: text of new and
// changed files is sent, documents of deleted memories are removed. A file that
// fails is recorded and does not stop the rest; nothing here can change a
// stored file.
func Sync(ctx context.Context, store *memories.Store, e *Engine) (SyncReport, error) {
	var report SyncReport
	removals, err := store.IndexRemovals(ctx)
	if err != nil {
		return report, err
	}
	for _, r := range removals {
		if err := e.Remove(ctx, r.BankID, r.DocumentID); err != nil {
			report.Failed++
			continue
		}
		if err := store.ClearIndexState(ctx, r.AttachmentID); err != nil {
			return report, err
		}
		report.Removed++
	}
	ensured := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		queue, err := store.IndexQueue(ctx, 32)
		if err != nil {
			return report, err
		}
		if len(queue) == 0 {
			return report, nil
		}
		progressed := false
		for _, item := range queue {
			text, state := store.IndexText(item.Attachment)
			if state != memories.IndexPending {
				if err := store.SetIndexState(ctx, item, state, ""); err != nil {
					return report, err
				}
				report.Skipped++
				progressed = true
				continue
			}
			if !ensured[item.BankID] {
				if err := e.EnsureBank(ctx, item.BankID); err != nil {
					return report, err
				}
				ensured[item.BankID] = true
			}
			unchanged, err := e.Ingest(ctx, item.BankID, []Document{{ID: item.DocumentID, Text: text, Filename: item.Attachment.RelPath, Tags: item.Tags}})
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return report, ctxErr
				}
				// The engine went away: this file did not fail, nothing could be sent.
				// Recording it as failed would keep it out of the index for good.
				if !e.Running() {
					return report, fmt.Errorf("the search engine stopped during indexing: %w", err)
				}
				if setErr := store.SetIndexState(ctx, item, memories.IndexFailed, err.Error()); setErr != nil {
					return report, setErr
				}
				report.Failed++
				progressed = true
				continue
			}
			if err := store.SetIndexState(ctx, item, memories.IndexReady, ""); err != nil {
				return report, err
			}
			if len(unchanged) > 0 {
				report.Unchanged++
			} else {
				report.Indexed++
			}
			progressed = true
		}
		if !progressed {
			return report, errors.New("search index sync made no progress")
		}
	}
}

// Hit is a passage found by meaning, resolved back to its attachment.
type Hit struct {
	MemoryID     string `json:"memoryId"`
	AttachmentID string `json:"attachmentId"`
	Title        string `json:"title"`
	RelPath      string `json:"relPath"`
	Snippet      string `json:"snippet"`
}

// Search finds passages by meaning, best first. scopeTags, when given, limits
// the search to memories with any of those scope tags. Results for content
// that has since been deleted are dropped.
func Search(ctx context.Context, store *memories.Store, e *Engine, query string, limit int, scopeTags ...string) ([]Hit, error) {
	if limit <= 0 {
		limit = 20
	}
	hits := []Hit{}
	seen := map[string]bool{}
	{
		results, err := e.Search(ctx, memories.IndexBank, query, scopeTags)
		if err != nil {
			return hits, err
		}
		for _, r := range results {
			if seen[r.DocumentID] {
				continue
			}
			seen[r.DocumentID] = true
			a, title, err := store.AttachmentForDocument(ctx, r.DocumentID)
			if err != nil {
				continue
			}
			snippet := r.Text
			if rs := []rune(snippet); len(rs) > 240 {
				snippet = string(rs[:240]) + "…"
			}
			hits = append(hits, Hit{MemoryID: a.MemoryID, AttachmentID: a.ID, Title: title, RelPath: a.RelPath, Snippet: snippet})
			if len(hits) >= limit {
				return hits, nil
			}
		}
	}
	return hits, nil
}
