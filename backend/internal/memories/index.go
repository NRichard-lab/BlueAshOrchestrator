package memories

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"unicode/utf8"
)

// Index states. The search engine's index is derived from the library; these
// rows only remember what has been sent to it.
const (
	IndexPending            = "pending"
	IndexReady              = "ready"
	IndexFailed             = "failed"
	IndexSkippedUnsupported = "skipped_unsupported"
	IndexSkippedTooLarge    = "skipped_too_large"
)

// IndexItem is an attachment whose text the engine does not have yet.
type IndexItem struct {
	Attachment Attachment
	Title      string
	BankID     string
	DocumentID string
	// Tags mark the document with its memory and scope, for filtering.
	Tags []string
}

// IndexRemoval is a document the engine still has for content that is gone.
type IndexRemoval struct {
	AttachmentID string
	BankID       string
	DocumentID   string
}

// IndexBank is the engine's one knowledge bank for a store. One bank, not one
// per project: the engine ranks passages within a bank and returns no scores,
// so results from several banks could not be put in one order. Scope is a tag.
// Knowledge and memory banks share one id space in the engine, hence the prefix.
const IndexBank = "ba-kb-memories"

// ScopeTag is the tag that marks a document with its memory's scope.
func ScopeTag(scopeKind, scopeID string) string { return "scope:" + scopeKind + ":" + scopeID }

// DocumentID is the engine's document id for an attachment.
func DocumentID(attachmentID string) string { return "att:" + attachmentID }

// IndexQueue lists attachments of live memories whose current content has not
// been sent to the engine, oldest first.
func (s *Store) IndexQueue(ctx context.Context, limit int) ([]IndexItem, error) {
	type row struct{ id, title, kind, scope string }
	pending, err := collect(ctx, s.db, func(rows *sql.Rows) (row, error) {
		var r row
		err := rows.Scan(&r.id, &r.title, &r.kind, &r.scope)
		return r, err
	}, `SELECT a.id, m.title, m.scope_kind, m.scope_id
		FROM attachments a JOIN memories m ON m.id = a.memory_id
		LEFT JOIN index_state i ON i.attachment_id = a.id
		WHERE m.deleted_at IS NULL AND a.deleted_at IS NULL AND a.sha256 <> ''
		  AND (i.attachment_id IS NULL OR i.status = 'pending' OR i.indexed_sha256 <> a.sha256)
		ORDER BY a.created_at, a.id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	out := make([]IndexItem, 0, len(pending))
	for _, r := range pending {
		a, err := s.attachmentByID(ctx, r.id)
		if err != nil {
			return nil, err
		}
		out = append(out, IndexItem{Attachment: a, Title: r.title, BankID: IndexBank, DocumentID: DocumentID(r.id),
			Tags: []string{"memory:" + a.MemoryID, ScopeTag(r.kind, r.scope)}})
	}
	return out, nil
}

// IndexRemovals lists indexed documents whose memory is in the trash or gone.
func (s *Store) IndexRemovals(ctx context.Context) ([]IndexRemoval, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.attachment_id, i.bank_id, i.document_id FROM index_state i
		LEFT JOIN attachments a ON a.id = i.attachment_id LEFT JOIN memories m ON m.id = a.memory_id
		WHERE i.status = 'ready' AND (a.id IS NULL OR a.deleted_at IS NOT NULL OR m.deleted_at IS NOT NULL)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []IndexRemoval
	for rows.Next() {
		var r IndexRemoval
		if err := rows.Scan(&r.AttachmentID, &r.BankID, &r.DocumentID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// IndexText returns the text to index for an attachment's current content, or
// the state that says why there is none. Only text is sent to the engine; a
// file that is not text stays stored and findable by name.
func (s *Store) IndexText(a Attachment) (text, state string) {
	if a.Size > maxIndexedText {
		return "", IndexSkippedTooLarge
	}
	data, err := os.ReadFile(s.blobPath(a.SHA256))
	if err != nil || len(data) == 0 || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", IndexSkippedUnsupported
	}
	return string(data), IndexPending
}

// SetIndexState records what the engine has for an attachment.
func (s *Store) SetIndexState(ctx context.Context, item IndexItem, state, errText string) error {
	if err := s.writable(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO index_state (attachment_id, bank_id, document_id, indexed_sha256, status, error, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(attachment_id, bank_id) DO UPDATE SET document_id = excluded.document_id, indexed_sha256 = excluded.indexed_sha256,
			status = excluded.status, error = excluded.error, updated_at = excluded.updated_at`,
		item.Attachment.ID, item.BankID, item.DocumentID, item.Attachment.SHA256, state, errText, stamp(s.now()))
	return err
}

// RetryFailedIndexing puts files whose indexing failed back in the queue. A
// failure is recorded against the content that failed, so without this a file
// that failed once would never be sent again unless it changed.
func (s *Store) RetryFailedIndexing(ctx context.Context) error {
	if err := s.writable(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE index_state SET status = 'pending', error = '' WHERE status = ?`, IndexFailed)
	return err
}

// ClearIndexState forgets one document, or with attachmentID "" everything, so
// the next sync sends it all again (a rebuild).
func (s *Store) ClearIndexState(ctx context.Context, attachmentID string) error {
	if err := s.writable(); err != nil {
		return err
	}
	if attachmentID == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM index_state`)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM index_state WHERE attachment_id = ?`, attachmentID)
	return err
}

// IndexCounts counts index rows by state.
func (s *Store) IndexCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM index_state GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		out[state] = n
	}
	return out, rows.Err()
}

// AttachmentForDocument resolves an engine document id back to an attachment.
func (s *Store) AttachmentForDocument(ctx context.Context, documentID string) (Attachment, string, error) {
	id := strings.TrimPrefix(documentID, "att:")
	a, err := s.attachmentByID(ctx, id)
	if err != nil {
		return Attachment{}, "", err
	}
	var title string
	var deleted sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT title, deleted_at FROM memories WHERE id = ?`, a.MemoryID).Scan(&title, &deleted); err != nil {
		return Attachment{}, "", err
	}
	if deleted.Valid {
		return Attachment{}, "", ErrNotFound
	}
	return a, title, nil
}
