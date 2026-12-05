package memories

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A session's deliverables are a memory: one folder in the library and its
// rows in the catalog. SessionFiles is the row store the session file tracker
// and version capturer write through, so there is exactly one place a session's
// files, their identities and their history are recorded.
//
// It speaks the tracker's vocabulary (a session id and a path) and stores in
// the catalog's (a memory and an attachment). A version belongs to its
// attachment, so a renamed file keeps its history without any row being
// rewritten.

// SessionMemoryID is the id of the memory that holds a session's files. It is
// derived from the app data directory and the session id, so the importer and
// the live session agree on it.
func SessionMemoryID(dataDir string, sessionID domain.SessionID) string {
	return uuid.NewSHA1(importNamespace, []byte(LegacySourceID(dataDir)+"/"+string(sessionID))).String()
}

// SessionFiles stores session file rows in the Memories catalog.
type SessionFiles struct {
	// Open returns the store, or ErrUnavailable when memories cannot be used.
	Open func(ctx context.Context) (*Store, error)
	// Ensure returns the id of the session's memory, creating the memory when
	// create is set. ok is false when it does not exist and was not created.
	Ensure func(ctx context.Context, store *Store, id domain.SessionID, create bool) (memoryID string, ok bool, err error)
}

func (f SessionFiles) resolve(ctx context.Context, id domain.SessionID, create bool) (*Store, string, bool, error) {
	store, err := f.Open(ctx)
	if err != nil {
		return nil, "", false, err
	}
	if create {
		if err := store.writable(); err != nil {
			return nil, "", false, err
		}
	}
	memoryID, ok, err := f.Ensure(ctx, store, id, create)
	return store, memoryID, ok, err
}

// lookup resolves a session's memory for a read. A store that cannot be used
// reads as holding nothing, so sessions start, list and run without Memories;
// the store's own status says why it is unavailable. Nothing is created.
func (f SessionFiles) lookup(ctx context.Context, id domain.SessionID) (*Store, string, bool, error) {
	store, memoryID, ok, err := f.resolve(ctx, id, false)
	if errors.Is(err, ErrUnavailable) {
		return nil, "", false, nil
	}
	return store, memoryID, ok, err
}

// remove resolves a session's memory for a deletion the user asked for. With no
// store chosen there is nothing to delete. A store that exists but cannot be
// reached is an error: saying "deleted" would be false.
func (f SessionFiles) remove(ctx context.Context, id domain.SessionID) (*Store, string, bool, error) {
	store, memoryID, ok, err := f.resolve(ctx, id, false)
	if errors.Is(err, ErrUnconfigured) {
		return nil, "", false, nil
	}
	return store, memoryID, ok, err
}

const sessionFileColumns = `a.id, a.rel_path, a.registered_at, a.file_dev, a.file_ino, a.file_birth, a.file_generation, a.file_mtime, a.previous_paths, a.created_at,
	EXISTS (SELECT 1 FROM attachment_versions v WHERE v.attachment_id = a.id)`

func scanSessionFile(row scanner, id domain.SessionID) (domain.SessionArtifactRecord, error) {
	rec := domain.SessionArtifactRecord{SessionID: id}
	var registered sql.NullString
	var previous, created string
	var dev, ino, generation int64
	if err := row.Scan(&rec.ID, &rec.Path, &registered, &dev, &ino, &rec.File.Birth, &generation, &rec.File.ModTime, &previous, &created, &rec.HasVersions); err != nil {
		return rec, err
	}
	rec.File.Dev, rec.File.Ino, rec.File.Generation = uint64(dev), uint64(ino), uint64(generation) //nolint:gosec // stored as SQLite's signed integer and read back the same way
	if registered.Valid {
		t := parseStamp(registered.String)
		rec.RegisteredAt = &t
	}
	_ = json.Unmarshal([]byte(previous), &rec.PreviousPaths)
	rec.CreatedAt = parseStamp(created)
	return rec, nil
}

// ListSessionArtifacts lists the tracked files of a session.
func (f SessionFiles) ListSessionArtifacts(ctx context.Context, id domain.SessionID) ([]domain.SessionArtifactRecord, error) {
	store, memoryID, ok, err := f.lookup(ctx, id)
	if err != nil || !ok {
		return []domain.SessionArtifactRecord{}, err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT `+sessionFileColumns+` FROM attachments a WHERE a.memory_id = ? AND a.deleted_at IS NULL ORDER BY a.rel_path`, memoryID)
	if err != nil {
		return nil, fmt.Errorf("list session files for %s: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	out := []domain.SessionArtifactRecord{}
	for rows.Next() {
		rec, err := scanSessionFile(rows, id)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ListSessionArtifactsForSessions lists the tracked files of several sessions.
func (f SessionFiles) ListSessionArtifactsForSessions(ctx context.Context, ids []domain.SessionID) (map[domain.SessionID][]domain.SessionArtifactRecord, error) {
	out := make(map[domain.SessionID][]domain.SessionArtifactRecord)
	for _, id := range ids {
		rows, err := f.ListSessionArtifacts(ctx, id)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			out[id] = rows
		}
	}
	return out, nil
}

// AddSessionArtifacts registers files as the session's deliverables. It
// returns every registered path, oldest first.
func (f SessionFiles) AddSessionArtifacts(ctx context.Context, id domain.SessionID, registrations []domain.SessionArtifactRegistration, registeredAt time.Time) ([]string, bool, error) {
	store, memoryID, ok, err := f.resolve(ctx, id, true)
	if err != nil || !ok {
		return nil, false, err
	}
	if err := store.beginWrite(); err != nil {
		return nil, false, err
	}
	defer store.mu.Unlock()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range registrations {
		if err := insertSessionFile(ctx, tx, memoryID, uuid.NewString(), r.Path, r.File, registeredAt); err != nil {
			return nil, false, fmt.Errorf("add session files for %s: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE attachments SET registered = 1, registered_at = COALESCE(registered_at, ?),
			file_dev = ?, file_ino = ?, file_birth = ?, file_generation = ?, file_mtime = ?, deleted_at = NULL
			WHERE memory_id = ? AND rel_path = ?`,
			stamp(registeredAt), int64(r.File.Dev), int64(r.File.Ino), r.File.Birth, int64(r.File.Generation), r.File.ModTime, memoryID, r.Path); err != nil { //nolint:gosec // see scanSessionFile
			return nil, false, fmt.Errorf("add session files for %s: %w", id, err)
		}
	}
	registered, err := collect(ctx, tx, scanString, `SELECT rel_path FROM attachments WHERE memory_id = ? AND registered_at IS NOT NULL AND deleted_at IS NULL ORDER BY registered_at, rel_path`, memoryID)
	if err != nil {
		return nil, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memories SET updated_at = ? WHERE id = ?`, stamp(store.now()), memoryID); err != nil {
		return nil, false, err
	}
	return registered, true, tx.Commit()
}

// insertSessionFile adds a tracked row for a path that has none. A row tracked
// before registration starts unregistered. A path whose file the user removed
// earlier gets its row back, with the history that row kept.
func insertSessionFile(ctx context.Context, tx *sql.Tx, memoryID, id, rel string, file domain.FileIdentity, createdAt time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO attachments
		(id, memory_id, rel_path, is_bundle, kind, content_type, size, sha256, mtime_ns, registered, tracked, file_dev, file_ino, file_birth, file_generation, file_mtime, created_at)
		VALUES (?, ?, ?, ?, ?, ?, 0, '', 0, 0, 1, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (memory_id, rel_path) DO UPDATE SET deleted_at = NULL, tracked = 1,
			file_dev = excluded.file_dev, file_ino = excluded.file_ino, file_birth = excluded.file_birth,
			file_generation = excluded.file_generation, file_mtime = excluded.file_mtime
			WHERE attachments.deleted_at IS NOT NULL`,
		id, memoryID, rel, boolInt(inBundle(rel)), kindOf(rel), contentTypeOf(rel),
		int64(file.Dev), int64(file.Ino), file.Birth, int64(file.Generation), file.ModTime, stamp(createdAt)) //nolint:gosec // see scanSessionFile
	return err
}

// deleteAttachmentVersions removes an attachment's versions and returns their hashes.
func deleteAttachmentVersions(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]string, error) {
	// where is one of two fixed conditions written at the call sites; every value is a bound argument.
	query := `DELETE FROM attachment_versions WHERE attachment_id IN (SELECT id FROM attachments WHERE ` + where + `) RETURNING sha256` //nolint:gosec // G202: no caller text reaches the statement
	return collect(ctx, tx, scanString, query, args...)
}

func one(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return domain.ErrSessionArtifactsChanged
	}
	return nil
}

// ApplySessionArtifactChanges applies what a scan of the session's folder
// found, all or nothing. It returns the hashes of versions it removed. A change
// planned from rows that have since changed applies nothing and returns
// domain.ErrSessionArtifactsChanged.
func (f SessionFiles) ApplySessionArtifactChanges(ctx context.Context, id domain.SessionID, changes domain.SessionArtifactChanges) ([]string, error) {
	if changes.Empty() {
		return nil, nil
	}
	store, memoryID, ok, err := f.resolve(ctx, id, true)
	if err != nil || !ok {
		return nil, err
	}
	if err := store.beginWrite(); err != nil {
		return nil, err
	}
	defer store.mu.Unlock()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	fail := func(err error) ([]string, error) {
		if errors.Is(err, domain.ErrSessionArtifactsChanged) {
			return nil, domain.ErrSessionArtifactsChanged
		}
		return nil, fmt.Errorf("apply session file changes for %s: %w", id, err)
	}
	var freed []string
	dropRow := func(rowID, rel string) error {
		sums, err := deleteAttachmentVersions(ctx, tx, `id = ? AND rel_path = ?`, rowID, rel)
		if err != nil {
			return err
		}
		freed = append(freed, sums...)
		for _, q := range []string{`DELETE FROM memories_fts WHERE attachment_id = ?`, `DELETE FROM index_state WHERE attachment_id = ?`, `DELETE FROM share_links WHERE attachment_id = ?`} {
			if _, err := tx.ExecContext(ctx, q, rowID); err != nil {
				return err
			}
		}
		return one(tx.ExecContext(ctx, `DELETE FROM attachments WHERE id = ? AND memory_id = ? AND rel_path = ?`, rowID, memoryID, rel))
	}
	for _, drop := range changes.Drop {
		if err := dropRow(drop.ID, drop.Path); err != nil {
			return fail(err)
		}
	}
	// Two steps, through a path no file can have, so two artifacts can swap names.
	for _, move := range changes.Move {
		if err := one(tx.ExecContext(ctx, `UPDATE attachments SET rel_path = ? WHERE id = ? AND memory_id = ? AND rel_path = ?`, "\x00moving/"+move.ID, move.ID, memoryID, move.From)); err != nil {
			return fail(err)
		}
	}
	for _, move := range changes.Move {
		// A leftover row at the destination, with any history, makes way.
		var leftover string
		switch err := tx.QueryRowContext(ctx, `SELECT id FROM attachments WHERE memory_id = ? AND rel_path = ?`, memoryID, move.To).Scan(&leftover); {
		case err == nil:
			if err := dropRow(leftover, move.To); err != nil {
				return fail(err)
			}
		case !errors.Is(err, sql.ErrNoRows):
			return fail(err)
		}
		previous, _ := json.Marshal(move.PreviousPaths)
		if move.PreviousPaths == nil {
			previous = []byte("[]")
		}
		if err := one(tx.ExecContext(ctx, `UPDATE attachments SET rel_path = ?, previous_paths = ?, kind = ?, content_type = ?, is_bundle = ?,
			file_dev = ?, file_ino = ?, file_birth = ?, file_generation = ?, file_mtime = ?
			WHERE id = ? AND memory_id = ? AND rel_path = ?`,
			move.To, string(previous), kindOf(move.To), contentTypeOf(move.To), boolInt(inBundle(move.To)),
			int64(move.File.Dev), int64(move.File.Ino), move.File.Birth, int64(move.File.Generation), move.File.ModTime, //nolint:gosec // see scanSessionFile
			move.ID, memoryID, "\x00moving/"+move.ID)); err != nil {
			return fail(err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE memories_fts SET rel_path = ? WHERE attachment_id = ?`, move.To, move.ID); err != nil {
			return fail(err)
		}
	}
	setFile := func(u domain.SessionArtifactFileUpdate) error {
		return one(tx.ExecContext(ctx, `UPDATE attachments SET file_dev = ?, file_ino = ?, file_birth = ?, file_generation = ?, file_mtime = ? WHERE id = ? AND memory_id = ? AND rel_path = ?`,
			int64(u.File.Dev), int64(u.File.Ino), u.File.Birth, int64(u.File.Generation), u.File.ModTime, u.ID, memoryID, u.Path)) //nolint:gosec // see scanSessionFile
	}
	for _, update := range changes.SetFile {
		if err := setFile(update); err != nil {
			return fail(err)
		}
	}
	for _, forget := range changes.Forget {
		// A file that is gone, was never registered and has no history leaves no row.
		res, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE id = ? AND memory_id = ? AND rel_path = ? AND registered_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM attachment_versions v WHERE v.attachment_id = attachments.id)`, forget.ID, memoryID, forget.Path)
		if err != nil {
			return fail(err)
		}
		if n, _ := res.RowsAffected(); n == 1 {
			continue
		}
		if err := setFile(domain.SessionArtifactFileUpdate{ID: forget.ID, Path: forget.Path}); err != nil {
			return fail(err)
		}
	}
	for _, row := range changes.Insert {
		if err := insertSessionFile(ctx, tx, memoryID, row.ID, row.Path, row.File, cmp.Or(row.CreatedAt, store.now())); err != nil {
			return fail(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return freed, nil
}

// ClearSessionArtifacts is what the user's "delete this session's files" does
// to the rows: the memory goes to the trash, with its files and history. Nothing
// is destroyed; emptying the trash is a separate action.
func (f SessionFiles) ClearSessionArtifacts(ctx context.Context, id domain.SessionID) error {
	store, memoryID, ok, err := f.remove(ctx, id)
	if err != nil || !ok {
		return err
	}
	return store.Delete(ctx, memoryID)
}

// ---- versions

const sessionVersionColumns = `a.rel_path, v.version, v.sha256, v.size, v.content_type, v.mtime_ns, v.created_at, v.source, v.harness, v.restored_from`

func scanSessionVersion(row scanner, id domain.SessionID) (domain.SessionArtifactVersion, error) {
	v := domain.SessionArtifactVersion{SessionID: id}
	var mtime int64
	var created, source, harness string
	if err := row.Scan(&v.Path, &v.Version, &v.SHA256, &v.Size, &v.ContentType, &mtime, &created, &source, &harness, &v.RestoredFrom); err != nil {
		return v, err
	}
	v.ModTime, v.CreatedAt = time.Unix(0, mtime).UTC(), parseStamp(created)
	v.Source, v.Harness = domain.ArtifactVersionSource(source), domain.AgentHarness(harness)
	if source == SourceImport {
		// An imported version was written by an agent in an earlier session.
		v.Source = domain.ArtifactVersionSourceAgent
	}
	return v, nil
}

func (f SessionFiles) versions(ctx context.Context, id domain.SessionID, query string, args func(memoryID string) []any) ([]domain.SessionArtifactVersion, error) {
	store, memoryID, ok, err := f.lookup(ctx, id)
	if err != nil || !ok {
		return []domain.SessionArtifactVersion{}, err
	}
	rows, err := store.db.QueryContext(ctx, query, args(memoryID)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []domain.SessionArtifactVersion{}
	for rows.Next() {
		v, err := scanSessionVersion(rows, id)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ListLatestSessionArtifactVersions returns the newest version of each file.
func (f SessionFiles) ListLatestSessionArtifactVersions(ctx context.Context, id domain.SessionID) ([]domain.SessionArtifactVersion, error) {
	return f.versions(ctx, id, `SELECT `+sessionVersionColumns+` FROM attachment_versions v JOIN attachments a ON a.id = v.attachment_id
		WHERE a.memory_id = ? AND v.version = (SELECT MAX(m.version) FROM attachment_versions m WHERE m.attachment_id = v.attachment_id)
		ORDER BY a.rel_path`, func(memoryID string) []any { return []any{memoryID} })
}

// ListSessionArtifactVersions returns a file's versions, newest first.
func (f SessionFiles) ListSessionArtifactVersions(ctx context.Context, id domain.SessionID, path string) ([]domain.SessionArtifactVersion, error) {
	return f.versions(ctx, id, `SELECT `+sessionVersionColumns+` FROM attachment_versions v JOIN attachments a ON a.id = v.attachment_id
		WHERE a.memory_id = ? AND a.rel_path = ? ORDER BY v.version DESC`, func(memoryID string) []any { return []any{memoryID, path} })
}

// AppendSessionArtifactVersion records v as the file's next version and its
// current content. With keep > 0 only the newest keep versions stay; the hashes
// of the removed ones are returned.
func (f SessionFiles) AppendSessionArtifactVersion(ctx context.Context, v domain.SessionArtifactVersion, keep int) (domain.SessionArtifactVersion, []string, error) {
	store, memoryID, ok, err := f.resolve(ctx, v.SessionID, true)
	if err != nil {
		return domain.SessionArtifactVersion{}, nil, err
	}
	if !ok {
		return domain.SessionArtifactVersion{}, nil, fmt.Errorf("%s %q: %w", v.SessionID, v.Path, ErrNotFound)
	}
	if err := store.beginWrite(); err != nil {
		return domain.SessionArtifactVersion{}, nil, err
	}
	defer store.mu.Unlock()
	mem, err := store.memoryRow(ctx, memoryID)
	if err != nil {
		return domain.SessionArtifactVersion{}, nil, err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SessionArtifactVersion{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	fail := func(err error) (domain.SessionArtifactVersion, []string, error) {
		return domain.SessionArtifactVersion{}, nil, fmt.Errorf("%s %q: %w", v.SessionID, v.Path, err)
	}
	created := cmp.Or(v.CreatedAt, store.now())
	if err := insertSessionFile(ctx, tx, memoryID, uuid.NewString(), v.Path, domain.FileIdentity{}, created); err != nil {
		return fail(err)
	}
	var attachmentID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM attachments WHERE memory_id = ? AND rel_path = ?`, memoryID, v.Path).Scan(&attachmentID); err != nil {
		return fail(err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM attachment_versions WHERE attachment_id = ?`, attachmentID).Scan(&v.Version); err != nil {
		return fail(err)
	}
	v.Source = cmp.Or(v.Source, domain.ArtifactVersionSourceAgent)
	v.CreatedAt = created
	if _, err := tx.ExecContext(ctx, `INSERT INTO attachment_versions (attachment_id, version, sha256, size, content_type, mtime_ns, created_at, source, harness, restored_from)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		attachmentID, v.Version, v.SHA256, v.Size, v.ContentType, v.ModTime.UnixNano(), stamp(created), string(v.Source), string(v.Harness), v.RestoredFrom); err != nil {
		return fail(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE attachments SET size = ?, sha256 = ?, mtime_ns = ?, content_type = ?, deleted_at = NULL WHERE id = ?`,
		v.Size, v.SHA256, v.ModTime.UnixNano(), contentTypeOf(v.Path), attachmentID); err != nil {
		return fail(err)
	}
	var pruned []string
	if keep > 0 && v.Version > int64(keep) {
		var err error
		if pruned, err = collect(ctx, tx, scanString, `DELETE FROM attachment_versions WHERE attachment_id = ? AND version < ? RETURNING sha256`, attachmentID, v.Version-int64(keep)+1); err != nil {
			return fail(err)
		}
	}
	if err := store.indexText(ctx, tx, mem, attachmentID, v.Path, v.SHA256, v.Size); err != nil {
		return fail(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE index_state SET status = 'pending', updated_at = ? WHERE attachment_id = ?`, stamp(store.now()), attachmentID); err != nil {
		return fail(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memories SET updated_at = ? WHERE id = ?`, stamp(store.now()), memoryID); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return v, pruned, nil
}

// CountSessionArtifactVersionsBySHA counts the versions that hold this content
// anywhere in the store. Version content is shared by every memory, so content
// one session no longer uses may still be another's.
func (f SessionFiles) CountSessionArtifactVersionsBySHA(ctx context.Context, _ domain.SessionID, sha string) (int64, error) {
	store, err := f.Open(ctx)
	if errors.Is(err, ErrUnavailable) {
		// Unknown, so never report content as unused.
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	var n int64
	err = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachment_versions WHERE sha256 = ?`, sha).Scan(&n)
	return n, err
}

// DeleteSessionArtifactPathVersions removes the versions of a file the user
// deleted and returns their hashes.
func (f SessionFiles) DeleteSessionArtifactPathVersions(ctx context.Context, id domain.SessionID, path string) ([]string, error) {
	store, memoryID, ok, err := f.remove(ctx, id)
	if err != nil || !ok {
		return nil, err
	}
	if err := store.beginWrite(); err != nil {
		return nil, err
	}
	defer store.mu.Unlock()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	sums, err := deleteAttachmentVersions(ctx, tx, `memory_id = ? AND rel_path = ?`, memoryID, path)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE attachments SET size = 0, sha256 = '', mtime_ns = 0 WHERE memory_id = ? AND rel_path = ?`, memoryID, path); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memories_fts WHERE attachment_id IN (SELECT id FROM attachments WHERE memory_id = ? AND rel_path = ?)`, memoryID, path); err != nil {
		return nil, err
	}
	return sums, tx.Commit()
}

// DeleteSessionArtifactVersions is kept for the tracker's interface. Deleting a
// session's files moves its memory to the trash with its history intact
// (ClearSessionArtifacts), so there are no version rows to remove here.
func (f SessionFiles) DeleteSessionArtifactVersions(context.Context, domain.SessionID) error {
	return nil
}

// SessionMemory returns the live memory that holds a session's files. A memory
// the user moved to the trash is not it: files the session writes afterwards
// start a new memory in the same folder.
func (s *Store) SessionMemory(ctx context.Context, sessionID domain.SessionID) (Memory, bool, error) {
	m, err := scanMemory(s.db.QueryRowContext(ctx, `SELECT `+memoryColumns+` FROM memories WHERE folder = ? AND deleted_at IS NULL`, SessionFolder(string(sessionID))))
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, false, nil
	}
	return m, err == nil, err
}

// CreateSessionMemory creates the memory for a session's files. Its id is the
// one the importer derives for that session, unless a trashed memory already
// has it.
func (s *Store) CreateSessionMemory(ctx context.Context, dataDir string, session LegacySession) (Memory, error) {
	in := NewMemory{
		ID:              SessionMemoryID(dataDir, domain.SessionID(session.ID)),
		Title:           legacyTitle(session),
		OriginKind:      OriginAgent,
		OriginSessionID: session.ID,
		OriginHarness:   session.Harness,
		Folder:          SessionFolder(session.ID),
	}
	if session.ProjectID != "" {
		in.ScopeKind, in.ScopeID = ScopeProject, session.ProjectID
	} else {
		in.ScopeKind, in.ScopeID = ScopeScratchpad, session.ID
	}
	if _, err := s.memoryRow(ctx, in.ID); err == nil {
		in.ID = newID()
	}
	m, err := s.CreateMemory(ctx, in)
	if err != nil {
		// Two writers raced to create it: the other one's memory is the one to use.
		if existing, ok, lookupErr := s.SessionMemory(ctx, domain.SessionID(session.ID)); lookupErr == nil && ok {
			return existing, nil
		}
		return Memory{}, err
	}
	return m, nil
}

// RemoveSessionArtifact forgets one path after the user deleted its file. A
// row that still has history stays, unregistered, so the history has an owner.
func (f SessionFiles) RemoveSessionArtifact(ctx context.Context, id domain.SessionID, path string) error {
	store, memoryID, ok, err := f.remove(ctx, id)
	if err != nil || !ok {
		return err
	}
	if err := store.beginWrite(); err != nil {
		return err
	}
	defer store.mu.Unlock()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		`DELETE FROM memories_fts WHERE attachment_id IN (SELECT id FROM attachments WHERE memory_id = ? AND rel_path = ?)`,
		`DELETE FROM index_state WHERE attachment_id IN (SELECT id FROM attachments WHERE memory_id = ? AND rel_path = ?) AND status <> 'ready'`,
		// The user removed the file. A row that owns history stays only to own it: it
		// names no file and is no longer one of the session's files, so a file later
		// renamed onto this path is a rename, and takes the path with its own history.
		`UPDATE attachments SET registered = 0, registered_at = NULL, file_dev = 0, file_ino = 0, file_birth = 0, file_generation = 0, file_mtime = 0,
			deleted_at = COALESCE(deleted_at, CURRENT_TIMESTAMP) WHERE memory_id = ? AND rel_path = ?`,
		`DELETE FROM attachments WHERE memory_id = ? AND rel_path = ?
			AND NOT EXISTS (SELECT 1 FROM attachment_versions v WHERE v.attachment_id = attachments.id)
			AND NOT EXISTS (SELECT 1 FROM share_links l WHERE l.attachment_id = attachments.id)
			AND NOT EXISTS (SELECT 1 FROM index_state i WHERE i.attachment_id = attachments.id)`,
	} {
		if _, err := tx.ExecContext(ctx, q, memoryID, path); err != nil {
			return fmt.Errorf("remove session file for %s: %w", id, err)
		}
	}
	return tx.Commit()
}

// SessionFilesIn returns the row store for session files bound to one open
// store. A session's memory is created on its first write, titled from what is
// known about the session at that point.
func SessionFilesIn(store *Store, dataDir string, describe func(ctx context.Context, id domain.SessionID) LegacySession) SessionFiles {
	return SessionFiles{
		Open: func(context.Context) (*Store, error) { return store, nil },
		Ensure: func(ctx context.Context, store *Store, id domain.SessionID, create bool) (string, bool, error) {
			m, ok, err := store.SessionMemory(ctx, id)
			if err != nil || ok || !create {
				return m.ID, ok, err
			}
			session := LegacySession{ID: string(id)}
			if describe != nil {
				session = describe(ctx, id)
				session.ID = string(id)
			}
			m, err = store.CreateSessionMemory(ctx, dataDir, session)
			if err != nil {
				return "", false, err
			}
			return m.ID, true, nil
		},
	}
}
