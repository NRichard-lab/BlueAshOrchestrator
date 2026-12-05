package memories

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Scope and origin vocabularies.
const (
	ScopeProject    = "project"
	ScopeScratchpad = "scratchpad"
	ScopeUser       = "user"

	OriginAgent  = "agent"
	OriginUser   = "user"
	OriginRender = "render"
	OriginImport = "import_artifact"

	SourceAgent  = "agent"
	SourceUser   = "user"
	SourceImport = "import"

	KindHTML     = "html"
	KindMarkdown = "markdown"
	KindGeneric  = "generic"
)

// maxIndexedText bounds how much of a text file goes into keyword search. The
// file itself is stored whole whatever its size.
const maxIndexedText = 2 << 20

// maxPreviousPaths bounds the remembered earlier names of an attachment.
const maxPreviousPaths = 20

// ErrConflict reports an edit made against content that has since changed.
var ErrConflict = errors.New("the file changed since it was read")

// ErrNameTaken is returned when a rename would land on something already there.
var ErrNameTaken = errors.New("that name is taken")

// ErrVerify reports stored bytes that do not match their recorded hash.
var ErrVerify = errors.New("stored content does not match its hash")

// Memory is one remembered thing: a title, a note and its files.
type Memory struct {
	ID              string       `json:"id"`
	ScopeKind       string       `json:"scopeKind"`
	ScopeID         string       `json:"scopeId"`
	Title           string       `json:"title"`
	Note            string       `json:"note"`
	OriginKind      string       `json:"originKind"`
	OriginSessionID string       `json:"originSessionId,omitempty"`
	OriginTurnID    string       `json:"originTurnId,omitempty"`
	OriginHarness   string       `json:"originHarness,omitempty"`
	Pinned          bool         `json:"pinned"`
	CreatedAt       time.Time    `json:"createdAt"`
	UpdatedAt       time.Time    `json:"updatedAt"`
	DeletedAt       *time.Time   `json:"deletedAt,omitempty"`
	Attachments     []Attachment `json:"attachments"`
	// Folder is where the memory's files are, relative to the library. Empty means the default.
	Folder string `json:"-"`
}

// Attachment is one file of a memory. Its id is stable across renames.
type Attachment struct {
	ID            string    `json:"id"`
	MemoryID      string    `json:"memoryId"`
	RelPath       string    `json:"relPath"`
	IsBundle      bool      `json:"isBundle"`
	Kind          string    `json:"kind"`
	ContentType   string    `json:"contentType"`
	Size          int64     `json:"size"`
	SHA256        string    `json:"sha256"`
	ModTime       time.Time `json:"modTime"`
	PreviousPaths []string  `json:"previousPaths"`
	Registered    bool      `json:"registered"`
	CreatedAt     time.Time `json:"createdAt"`
	VersionCount  int       `json:"versionCount"`
}

// Version is one recorded state of an attachment.
type Version struct {
	AttachmentID string    `json:"attachmentId"`
	Version      int       `json:"version"`
	SHA256       string    `json:"sha256"`
	Size         int64     `json:"size"`
	ContentType  string    `json:"contentType"`
	ModTime      time.Time `json:"modTime"`
	CreatedAt    time.Time `json:"createdAt"`
	Source       string    `json:"source"`
	Harness      string    `json:"harness,omitempty"`
	RestoredFrom int       `json:"restoredFrom,omitempty"`
}

// NewMemory describes a memory to create.
type NewMemory struct {
	// ID is optional; importers pass one so a re-run finds the same memory.
	ID              string
	ScopeKind       string
	ScopeID         string
	Title           string
	Note            string
	OriginKind      string
	OriginSessionID string
	OriginTurnID    string
	OriginHarness   string
	CreatedAt       time.Time
	// Folder places the memory's files at library/<Folder> instead of the default.
	Folder string
}

// FileInput is content to store under a memory.
type FileInput struct {
	// RelPath is the file's path inside the memory, slash separated.
	RelPath string
	Content io.Reader
	// ExpectSHA256, when set, must equal the hash of Content or nothing is stored.
	ExpectSHA256 string
	// AttachmentID is optional; importers pass the legacy id so share links keep resolving.
	AttachmentID string
	Source       string
	Harness      string
	ModTime      time.Time
	// RestoredFrom records the version this content was restored from.
	RestoredFrom int
	// Unregistered marks a file that sits in the memory without being a named deliverable.
	Unregistered bool
	// IsBundle marks a file that belongs to a bundle directory (.app, .icon, ...).
	IsBundle bool
	// CreatedAt overrides the version's timestamp (importers keep the original).
	CreatedAt time.Time
	// HistoryOnly records the version without making it the current file.
	HistoryOnly bool
	// Version, when set, is the version number to record (importers keep the
	// original numbering). A version with that number already recorded is left as it is.
	Version int
}

// CreateMemory records a new memory with no files.
func (s *Store) CreateMemory(ctx context.Context, in NewMemory) (Memory, error) {
	if err := s.writable(); err != nil {
		return Memory{}, err
	}
	if in.ScopeKind != ScopeProject && in.ScopeKind != ScopeScratchpad && in.ScopeKind != ScopeUser {
		return Memory{}, fmt.Errorf("memory scope must be project, scratchpad or user, got %q", in.ScopeKind)
	}
	if strings.TrimSpace(in.ScopeID) == "" {
		return Memory{}, errors.New("memory scope id is required")
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return Memory{}, errors.New("memory title is required")
	}
	origin := in.OriginKind
	if origin == "" {
		origin = OriginUser
	}
	id := in.ID
	if id == "" {
		id = newID()
	}
	now := s.now()
	created := in.CreatedAt
	if created.IsZero() {
		created = now
	}
	if err := s.beginWrite(); err != nil {
		return Memory{}, err
	}
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT INTO memories
		(id, scope_kind, scope_id, title, note, origin_kind, origin_session_id, origin_turn_id, origin_harness, created_at, updated_at, folder)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, in.ScopeKind, in.ScopeID, title, in.Note, origin, in.OriginSessionID, in.OriginTurnID, in.OriginHarness, stamp(created), stamp(now), filepath.ToSlash(in.Folder))
	if err != nil {
		return Memory{}, fmt.Errorf("create memory: %w", err)
	}
	return s.Memory(ctx, id)
}

// AddFile stores content as the current file at RelPath and as a new version.
// Content already current at that path is a no-op. The bytes are hashed while
// they are copied and again after they are written; a mismatch stores nothing.
func (s *Store) AddFile(ctx context.Context, memoryID string, in FileInput) (Attachment, error) {
	if err := s.writable(); err != nil {
		return Attachment{}, err
	}
	rel, err := cleanRel(in.RelPath)
	if err != nil {
		return Attachment{}, err
	}
	source := in.Source
	if source == "" {
		source = SourceUser
	}
	if err := s.beginWrite(); err != nil {
		return Attachment{}, err
	}
	defer s.mu.Unlock()
	mem, err := s.memoryRow(ctx, memoryID)
	if err != nil {
		return Attachment{}, err
	}
	if mem.DeletedAt != nil {
		return Attachment{}, fmt.Errorf("memory %s is in the trash", memoryID)
	}
	staged, err := s.stage(in.Content)
	if err != nil {
		return Attachment{}, err
	}
	if in.ExpectSHA256 != "" && !strings.EqualFold(in.ExpectSHA256, staged.sum) {
		s.discard(staged)
		return Attachment{}, fmt.Errorf("%w: %s has hash %s, expected %s", ErrVerify, rel, staged.sum, in.ExpectSHA256)
	}
	if err := s.commitBlob(staged); err != nil {
		return Attachment{}, err
	}
	modTime := in.ModTime
	if modTime.IsZero() {
		modTime = s.now()
	}
	existing, err := s.attachmentAt(ctx, memoryID, rel)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Attachment{}, err
	}
	found := err == nil
	if found && existing.SHA256 == staged.sum && !in.HistoryOnly {
		// Same content: make sure the current file is really there, then stop.
		if err := s.placeCurrent(mem, rel, staged.sum, existing.ModTime); err != nil {
			return Attachment{}, err
		}
		return existing, nil
	}
	if !in.HistoryOnly {
		if err := s.placeCurrent(mem, rel, staged.sum, modTime); err != nil {
			return Attachment{}, err
		}
	}
	contentType := contentTypeOf(rel)
	created := in.CreatedAt
	if created.IsZero() {
		created = s.now()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Attachment{}, err
	}
	defer func() { _ = tx.Rollback() }()
	attachmentID := existing.ID
	if !found {
		attachmentID = in.AttachmentID
		if attachmentID == "" {
			attachmentID = newID()
		}
		size, sum, mtime := staged.size, staged.sum, modTime
		if in.HistoryOnly {
			// A history entry for a file that is not current yet: the row exists so the
			// version has an owner; the current content arrives with a later AddFile.
			size, sum, mtime = 0, "", time.Time{}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO attachments
			(id, memory_id, rel_path, is_bundle, kind, content_type, size, sha256, mtime_ns, registered, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			attachmentID, memoryID, rel, boolInt(in.IsBundle), kindOf(rel), contentType, size, sum, mtime.UnixNano(), boolInt(!in.Unregistered), stamp(created)); err != nil {
			return Attachment{}, fmt.Errorf("record attachment: %w", err)
		}
	} else if !in.HistoryOnly {
		if _, err := tx.ExecContext(ctx, `UPDATE attachments SET size = ?, sha256 = ?, mtime_ns = ?, content_type = ?, deleted_at = NULL WHERE id = ?`,
			staged.size, staged.sum, modTime.UnixNano(), contentType, attachmentID); err != nil {
			return Attachment{}, fmt.Errorf("record attachment: %w", err)
		}
	}
	var next int
	var latest sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1,
		(SELECT sha256 FROM attachment_versions WHERE attachment_id = ? ORDER BY version DESC LIMIT 1)
		FROM attachment_versions WHERE attachment_id = ?`, attachmentID, attachmentID).Scan(&next, &latest); err != nil {
		return Attachment{}, err
	}
	record := true
	switch {
	case in.Version > 0:
		var have int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachment_versions WHERE attachment_id = ? AND version = ?`, attachmentID, in.Version).Scan(&have); err != nil {
			return Attachment{}, err
		}
		next, record = in.Version, have == 0
	case !in.HistoryOnly && latest.Valid && latest.String == staged.sum:
		// The newest recorded version already is this content (history was
		// imported first): it becomes current without a duplicate entry.
		record = false
	}
	if record {
		if _, err := tx.ExecContext(ctx, `INSERT INTO attachment_versions
			(attachment_id, version, sha256, size, content_type, mtime_ns, created_at, source, harness, restored_from)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			attachmentID, next, staged.sum, staged.size, contentType, modTime.UnixNano(), stamp(created), source, in.Harness, in.RestoredFrom); err != nil {
			return Attachment{}, fmt.Errorf("record version: %w", err)
		}
	}
	if !in.HistoryOnly {
		if err := s.indexText(ctx, tx, mem, attachmentID, rel, staged.sum, staged.size); err != nil {
			return Attachment{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE index_state SET status = 'pending', updated_at = ? WHERE attachment_id = ?`, stamp(s.now()), attachmentID); err != nil {
			return Attachment{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memories SET updated_at = ? WHERE id = ?`, stamp(s.now()), memoryID); err != nil {
		return Attachment{}, err
	}
	if err := tx.Commit(); err != nil {
		return Attachment{}, err
	}
	return s.attachmentByID(ctx, attachmentID)
}

// AddPath stores a file, or every file under a directory, from outside the
// store. A directory keeps its own name as the first path element.
func (s *Store) AddPath(ctx context.Context, memoryID, sourcePath, source, harness string) ([]Attachment, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(sourcePath)
	var files []string
	if info.IsDir() {
		err = filepath.WalkDir(sourcePath, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.Type().IsRegular() {
				files = append(files, p)
			}
			return ctx.Err()
		})
		if err != nil {
			return nil, err
		}
	} else if info.Mode().IsRegular() {
		files = []string{sourcePath}
	} else {
		return nil, fmt.Errorf("%s is not a file or a folder", sourcePath)
	}
	sort.Strings(files)
	bundle := info.IsDir() && isBundleDir(info.Name())
	var out []Attachment
	for _, file := range files {
		rel, err := filepath.Rel(base, file)
		if err != nil {
			return out, err
		}
		a, err := s.addFromDisk(ctx, memoryID, file, filepath.ToSlash(rel), source, harness, bundle)
		if err != nil {
			return out, fmt.Errorf("add %s: %w", file, err)
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *Store) addFromDisk(ctx context.Context, memoryID, file, rel, source, harness string, bundle bool) (Attachment, error) {
	f, err := os.Open(file)
	if err != nil {
		return Attachment{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return Attachment{}, err
	}
	return s.AddFile(ctx, memoryID, FileInput{RelPath: rel, Content: f, Source: source, Harness: harness, ModTime: info.ModTime(), IsBundle: bundle})
}

// UpdateFile replaces an attachment's content. When expectSHA256 is set it
// must be the hash of the content the edit started from.
func (s *Store) UpdateFile(ctx context.Context, attachmentID string, content io.Reader, expectSHA256, source, harness string) (Attachment, error) {
	current, err := s.Attachment(ctx, attachmentID)
	if err != nil {
		return Attachment{}, err
	}
	if expectSHA256 != "" && !strings.EqualFold(expectSHA256, current.SHA256) {
		return Attachment{}, ErrConflict
	}
	return s.AddFile(ctx, current.MemoryID, FileInput{RelPath: current.RelPath, Content: content, Source: source, Harness: harness})
}

// Restore makes an earlier version current again, recorded as a new version.
func (s *Store) Restore(ctx context.Context, attachmentID string, version int) (Attachment, error) {
	current, err := s.Attachment(ctx, attachmentID)
	if err != nil {
		return Attachment{}, err
	}
	rc, v, err := s.OpenVersion(ctx, attachmentID, version)
	if err != nil {
		return Attachment{}, err
	}
	defer func() { _ = rc.Close() }()
	return s.AddFile(ctx, current.MemoryID, FileInput{RelPath: current.RelPath, Content: rc, ExpectSHA256: v.SHA256, Source: SourceUser, RestoredFrom: version})
}

// Rename moves an attachment to a new path inside its memory. Its id, history
// and share link stay with it.
func (s *Store) Rename(ctx context.Context, attachmentID, newRel string) (Attachment, error) {
	if err := s.writable(); err != nil {
		return Attachment{}, err
	}
	rel, err := cleanRel(newRel)
	if err != nil {
		return Attachment{}, err
	}
	if err := s.beginWrite(); err != nil {
		return Attachment{}, err
	}
	defer s.mu.Unlock()
	a, err := s.attachmentByID(ctx, attachmentID)
	if err != nil {
		return Attachment{}, err
	}
	if a.RelPath == rel {
		return a, nil
	}
	if _, err := s.attachmentAt(ctx, a.MemoryID, rel); err == nil {
		return Attachment{}, fmt.Errorf("%w: %s already exists in this memory", ErrNameTaken, rel)
	}
	mem, err := s.memoryRow(ctx, a.MemoryID)
	if err != nil {
		return Attachment{}, err
	}
	dir := s.memoryDir(mem)
	from, to := filepath.Join(dir, filepath.FromSlash(a.RelPath)), filepath.Join(dir, filepath.FromSlash(rel))
	// The catalog is not the whole truth about the folder: the user may have
	// dropped a file there that has not been scanned yet, and on a volume that
	// ignores case another tracked file can answer to this name. A rename replaces
	// whatever is at the target, with no version kept, so anything there refuses
	// it. The file itself under a different case is the one exception.
	if target, err := os.Lstat(to); err == nil {
		source, statErr := os.Stat(from)
		if statErr != nil || !os.SameFile(source, target) {
			return Attachment{}, fmt.Errorf("%w: a file named %s is already in this memory's folder", ErrNameTaken, rel)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Attachment{}, err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return Attachment{}, err
	}
	if err := os.Rename(from, to); err != nil {
		return Attachment{}, err
	}
	if err := s.recordRename(ctx, a, rel); err != nil {
		return Attachment{}, err
	}
	return s.attachmentByID(ctx, attachmentID)
}

func (s *Store) recordRename(ctx context.Context, a Attachment, rel string) error {
	previous := append([]string{a.RelPath}, a.PreviousPaths...)
	if len(previous) > maxPreviousPaths {
		previous = previous[:maxPreviousPaths]
	}
	encoded, _ := json.Marshal(previous)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE attachments SET rel_path = ?, previous_paths = ?, kind = ?, content_type = ? WHERE id = ?`,
		rel, string(encoded), kindOf(rel), contentTypeOf(rel), a.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memories_fts SET rel_path = ? WHERE attachment_id = ?`, rel, a.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// Rescan compares a memory's folder with the catalog and records what changed
// outside the app: an edited file becomes a new user version, a moved file
// keeps its identity, a new file becomes a new attachment. Files that are gone
// keep their history.
func (s *Store) Rescan(ctx context.Context, memoryID string) error {
	if err := s.writable(); err != nil {
		return err
	}
	mem, err := s.Memory(ctx, memoryID)
	if err != nil {
		return err
	}
	dir := s.memoryDir(mem)
	onDisk := map[string]fs.FileInfo{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) && p == dir {
				return filepath.SkipAll
			}
			return walkErr
		}
		if d.IsDir() && d.Name() == ".versions" && filepath.Dir(p) == dir {
			return filepath.SkipDir // per-turn snapshots kept by the session tracker, not the user's files
		}
		if !d.Type().IsRegular() {
			return ctx.Err()
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		onDisk[filepath.ToSlash(rel)] = info
		return ctx.Err()
	})
	if err != nil {
		return err
	}
	known := map[string]Attachment{}
	for _, a := range mem.Attachments {
		known[a.RelPath] = a
	}
	// Tracked files that are no longer at their path, by content, for move detection.
	goneBySum := map[string]Attachment{}
	for rel, a := range known {
		if _, ok := onDisk[rel]; !ok {
			goneBySum[a.SHA256] = a
		}
	}
	rels := make([]string, 0, len(onDisk))
	for rel := range onDisk {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		info := onDisk[rel]
		file := filepath.Join(dir, filepath.FromSlash(rel))
		if a, ok := known[rel]; ok {
			if info.Size() == a.Size && info.ModTime().UnixNano() == a.ModTime.UnixNano() {
				continue
			}
			if _, err := s.addFromDisk(ctx, memoryID, file, rel, SourceUser, "", a.IsBundle); err != nil {
				return err
			}
			continue
		}
		sum, err := hashFile(file)
		if err != nil {
			return err
		}
		if moved, ok := goneBySum[sum]; ok {
			delete(goneBySum, sum)
			if err := s.beginWrite(); err != nil {
				return err
			}
			err := s.recordRename(ctx, moved, rel)
			s.mu.Unlock()
			if err != nil {
				return err
			}
			continue
		}
		if _, err := s.addFromDisk(ctx, memoryID, file, rel, SourceUser, "", false); err != nil {
			return err
		}
	}
	return nil
}

// OpenCurrent opens an attachment's current file.
func (s *Store) OpenCurrent(ctx context.Context, attachmentID string) (*os.File, Attachment, error) {
	a, err := s.Attachment(ctx, attachmentID)
	if err != nil {
		return nil, Attachment{}, err
	}
	mem, err := s.memoryRow(ctx, a.MemoryID)
	if err != nil {
		return nil, Attachment{}, err
	}
	f, err := os.Open(filepath.Join(s.memoryDir(mem), filepath.FromSlash(a.RelPath)))
	if errors.Is(err, fs.ErrNotExist) && a.SHA256 != "" {
		// The named file was removed outside the app; the stored version still has it.
		f, err = os.Open(s.blobPath(a.SHA256))
	}
	if err != nil {
		return nil, Attachment{}, err
	}
	return f, a, nil
}

// CurrentPath is where an attachment's current file is on disk.
func (s *Store) CurrentPath(ctx context.Context, attachmentID string) (string, error) {
	a, err := s.Attachment(ctx, attachmentID)
	if err != nil {
		return "", err
	}
	mem, err := s.memoryRow(ctx, a.MemoryID)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.memoryDir(mem), filepath.FromSlash(a.RelPath)), nil
}

// MemoryDir is the folder that holds a memory's current files.
func (s *Store) MemoryDir(ctx context.Context, memoryID string) (string, error) {
	mem, err := s.memoryRow(ctx, memoryID)
	if err != nil {
		return "", err
	}
	return s.memoryDir(mem), nil
}

// Versions lists an attachment's history, newest first.
func (s *Store) Versions(ctx context.Context, attachmentID string) ([]Version, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT attachment_id, version, sha256, size, content_type, mtime_ns, created_at, source, harness, restored_from
		FROM attachment_versions WHERE attachment_id = ? ORDER BY version DESC`, attachmentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Version
	for rows.Next() {
		var v Version
		var mtime int64
		var created string
		if err := rows.Scan(&v.AttachmentID, &v.Version, &v.SHA256, &v.Size, &v.ContentType, &mtime, &created, &v.Source, &v.Harness, &v.RestoredFrom); err != nil {
			return nil, err
		}
		v.ModTime, v.CreatedAt = time.Unix(0, mtime).UTC(), parseStamp(created)
		out = append(out, v)
	}
	return out, rows.Err()
}

// OpenVersion opens the stored bytes of one version.
func (s *Store) OpenVersion(ctx context.Context, attachmentID string, version int) (io.ReadCloser, Version, error) {
	versions, err := s.Versions(ctx, attachmentID)
	if err != nil {
		return nil, Version{}, err
	}
	for _, v := range versions {
		if v.Version == version {
			f, err := os.Open(s.blobPath(v.SHA256))
			if err != nil {
				return nil, Version{}, fmt.Errorf("version %d of %s: %w", version, attachmentID, err)
			}
			return f, v, nil
		}
	}
	return nil, Version{}, fmt.Errorf("version %d of %s: %w", version, attachmentID, ErrNotFound)
}

// ---- reads

// ListFilter narrows List.
type ListFilter struct {
	ScopeKind      string
	ScopeID        string
	SessionID      string
	IncludeDeleted bool
	OnlyDeleted    bool
}

// List returns memories, newest first, with their attachments.
func (s *Store) List(ctx context.Context, f ListFilter) ([]Memory, error) {
	where, args := []string{"1 = 1"}, []any{}
	if f.ScopeKind != "" {
		where, args = append(where, "scope_kind = ?"), append(args, f.ScopeKind)
	}
	if f.ScopeID != "" {
		where, args = append(where, "scope_id = ?"), append(args, f.ScopeID)
	}
	if f.SessionID != "" {
		where, args = append(where, "origin_session_id = ?"), append(args, f.SessionID)
	}
	switch {
	case f.OnlyDeleted:
		where = append(where, "deleted_at IS NOT NULL")
	case !f.IncludeDeleted:
		where = append(where, "deleted_at IS NULL")
	}
	// The conditions are fixed text chosen above; every value is a bound argument.
	query := `SELECT ` + memoryColumns + ` FROM memories WHERE ` + strings.Join(where, " AND ") + ` ORDER BY pinned DESC, updated_at DESC, id` //nolint:gosec // G202: no caller text reaches the statement
	out, err := collect(ctx, s.db, func(rows *sql.Rows) (Memory, error) { return scanMemory(rows) }, query, args...)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Attachments, err = s.attachments(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Memory returns one memory with its attachments.
func (s *Store) Memory(ctx context.Context, id string) (Memory, error) {
	m, err := s.memoryRow(ctx, id)
	if err != nil {
		return Memory{}, err
	}
	m.Attachments, err = s.attachments(ctx, id)
	return m, err
}

// Attachment returns one attachment.
func (s *Store) Attachment(ctx context.Context, id string) (Attachment, error) {
	return s.attachmentByID(ctx, id)
}

// UpdateMemory changes a memory's title, note or pin.
func (s *Store) UpdateMemory(ctx context.Context, id string, title, note *string, pinned *bool) (Memory, error) {
	if err := s.writable(); err != nil {
		return Memory{}, err
	}
	if err := s.beginWrite(); err != nil {
		return Memory{}, err
	}
	defer s.mu.Unlock()
	m, err := s.memoryRow(ctx, id)
	if err != nil {
		return Memory{}, err
	}
	if title != nil {
		if strings.TrimSpace(*title) == "" {
			return Memory{}, errors.New("memory title is required")
		}
		m.Title = strings.TrimSpace(*title)
	}
	if note != nil {
		m.Note = *note
	}
	if pinned != nil {
		m.Pinned = *pinned
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE memories SET title = ?, note = ?, pinned = ?, updated_at = ? WHERE id = ?`, m.Title, m.Note, boolInt(m.Pinned), stamp(s.now()), id); err != nil {
		return Memory{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memories_fts SET title = ?, note = ? WHERE memory_id = ?`, m.Title, m.Note, id); err != nil {
		return Memory{}, err
	}
	if err := tx.Commit(); err != nil {
		return Memory{}, err
	}
	return s.Memory(ctx, id)
}

const memoryColumns = `id, scope_kind, scope_id, title, note, origin_kind, origin_session_id, origin_turn_id, origin_harness, pinned, created_at, updated_at, deleted_at, folder`

type scanner interface{ Scan(...any) error }

func scanMemory(row scanner) (Memory, error) {
	var m Memory
	var pinned int
	var created, updated string
	var deleted sql.NullString
	if err := row.Scan(&m.ID, &m.ScopeKind, &m.ScopeID, &m.Title, &m.Note, &m.OriginKind, &m.OriginSessionID, &m.OriginTurnID, &m.OriginHarness, &pinned, &created, &updated, &deleted, &m.Folder); err != nil {
		return Memory{}, err
	}
	m.Pinned, m.CreatedAt, m.UpdatedAt = pinned != 0, parseStamp(created), parseStamp(updated)
	if deleted.Valid {
		t := parseStamp(deleted.String)
		m.DeletedAt = &t
	}
	m.Attachments = []Attachment{}
	return m, nil
}

func (s *Store) memoryRow(ctx context.Context, id string) (Memory, error) {
	m, err := scanMemory(s.db.QueryRowContext(ctx, `SELECT `+memoryColumns+` FROM memories WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, fmt.Errorf("memory %s: %w", id, ErrNotFound)
	}
	return m, err
}

const attachmentColumns = `a.id, a.memory_id, a.rel_path, a.is_bundle, a.kind, a.content_type, a.size, a.sha256, a.mtime_ns, a.previous_paths, a.registered, a.created_at,
	(SELECT COUNT(*) FROM attachment_versions v WHERE v.attachment_id = a.id)`

func scanAttachment(row scanner) (Attachment, error) {
	var a Attachment
	var bundle, registered int
	var mtime int64
	var previous, created string
	if err := row.Scan(&a.ID, &a.MemoryID, &a.RelPath, &bundle, &a.Kind, &a.ContentType, &a.Size, &a.SHA256, &mtime, &previous, &registered, &created, &a.VersionCount); err != nil {
		return Attachment{}, err
	}
	a.IsBundle, a.Registered, a.ModTime, a.CreatedAt = bundle != 0, registered != 0, time.Unix(0, mtime).UTC(), parseStamp(created)
	a.PreviousPaths = []string{}
	_ = json.Unmarshal([]byte(previous), &a.PreviousPaths)
	return a, nil
}

func (s *Store) attachments(ctx context.Context, memoryID string) ([]Attachment, error) {
	out, err := collect(ctx, s.db, func(rows *sql.Rows) (Attachment, error) { return scanAttachment(rows) },
		`SELECT `+attachmentColumns+` FROM attachments a WHERE a.memory_id = ? AND a.deleted_at IS NULL AND (a.sha256 <> '' OR a.tracked = 1) ORDER BY a.rel_path`, memoryID)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []Attachment{}
	}
	// A file tracked in a session's folder is listed before its content has been
	// recorded as a version (and a file too large to version never is): its size
	// and time come from the file itself.
	var mem *Memory
	kept := out[:0]
	for _, a := range out {
		if a.SHA256 != "" {
			kept = append(kept, a)
			continue
		}
		if mem == nil {
			m, err := s.memoryRow(ctx, memoryID)
			if err != nil {
				return nil, err
			}
			mem = &m
		}
		info, err := os.Stat(filepath.Join(s.memoryDir(*mem), filepath.FromSlash(a.RelPath)))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		a.Size, a.ModTime = info.Size(), info.ModTime().UTC()
		kept = append(kept, a)
	}
	return kept, nil
}

func (s *Store) attachmentByID(ctx context.Context, id string) (Attachment, error) {
	a, err := scanAttachment(s.db.QueryRowContext(ctx, `SELECT `+attachmentColumns+` FROM attachments a WHERE a.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Attachment{}, fmt.Errorf("attachment %s: %w", id, ErrNotFound)
	}
	return a, err
}

func (s *Store) attachmentAt(ctx context.Context, memoryID, rel string) (Attachment, error) {
	a, err := scanAttachment(s.db.QueryRowContext(ctx, `SELECT `+attachmentColumns+` FROM attachments a WHERE a.memory_id = ? AND a.rel_path = ?`, memoryID, rel))
	if errors.Is(err, sql.ErrNoRows) {
		return Attachment{}, fmt.Errorf("%s in memory %s: %w", rel, memoryID, ErrNotFound)
	}
	return a, err
}

// ---- files

type stagedBlob struct {
	tmp  string
	sum  string
	size int64
}

func (s *Store) incoming() string { return filepath.Join(s.home, versionsDir, incomingDir) }

func (s *Store) blobPath(sum string) string {
	if len(sum) < 2 {
		// No content recorded: a name that cannot exist, so opens fail cleanly.
		return filepath.Join(s.home, versionsDir, blobsDir, "none")
	}
	return filepath.Join(s.home, versionsDir, blobsDir, sum[:2], sum)
}

func (s *Store) memoryDir(m Memory) string {
	if m.Folder != "" {
		return filepath.Join(s.home, libraryDir, filepath.FromSlash(m.Folder))
	}
	return filepath.Join(s.home, libraryDir, scopeDirName(m.ScopeKind, m.ScopeID), m.ID)
}

// SessionFolder is the library folder of a session's memory.
func SessionFolder(sessionID string) string { return "sessions/" + sessionID }

// SessionDir is where a session's files are in this store. It is a path
// computation only: nothing is created or looked up.
func (s *Store) SessionDir(sessionID string) string {
	return filepath.Join(s.home, libraryDir, "sessions", sessionID)
}

// BlobRoot is the directory that holds blobs/<aa>/<sha256>.
func (s *Store) BlobRoot() string { return filepath.Join(s.home, versionsDir) }

// MemoryInfo returns a memory without its attachments.
func (s *Store) MemoryInfo(ctx context.Context, id string) (Memory, error) {
	return s.memoryRow(ctx, id)
}

// stage copies src into the incoming folder while hashing it, then reads the
// written file back and hashes it again. Only bytes that read back identical
// are ever given a name in the store.
func (s *Store) stage(src io.Reader) (stagedBlob, error) {
	if err := os.MkdirAll(s.incoming(), 0o700); err != nil {
		return stagedBlob{}, err
	}
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return stagedBlob{}, err
	}
	tmp := filepath.Join(s.incoming(), "in-"+hex.EncodeToString(suffix[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return stagedBlob{}, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(h, f), src)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return stagedBlob{}, fmt.Errorf("store content: %w", err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	written, err := hashFile(tmp)
	if err != nil || written != sum {
		_ = os.Remove(tmp)
		if err == nil {
			err = fmt.Errorf("%w: wrote %s, read back %s", ErrVerify, sum, written)
		}
		return stagedBlob{}, err
	}
	return stagedBlob{tmp: tmp, sum: sum, size: n}, nil
}

func (s *Store) discard(b stagedBlob) { _ = os.Remove(b.tmp) }

// commitBlob gives staged content its permanent, content-addressed name.
func (s *Store) commitBlob(b stagedBlob) error {
	target := s.blobPath(b.sum)
	if info, err := os.Stat(target); err == nil && info.Size() == b.size {
		return os.Remove(b.tmp)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		_ = os.Remove(b.tmp)
		return err
	}
	if err := os.Rename(b.tmp, target); err != nil {
		_ = os.Remove(b.tmp)
		return err
	}
	return nil
}

// placeCurrent makes the blob named sum the current file at rel. The copy is
// written beside its destination and renamed over it, so the named file is
// never seen half written.
func (s *Store) placeCurrent(m Memory, rel, sum string, modTime time.Time) error {
	target := filepath.Join(s.memoryDir(m), filepath.FromSlash(rel))
	if !within(target, s.memoryDir(m)) {
		return fmt.Errorf("%s is outside the memory", rel)
	}
	if have, err := hashFile(target); err == nil && have == sum {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	src, err := os.Open(s.blobPath(sum))
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	tmp, err := os.CreateTemp(filepath.Dir(target), ".placing-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(h, tmp), src)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != sum {
		err = fmt.Errorf("%w: version %s is damaged", ErrVerify, sum)
	}
	if err == nil && !modTime.IsZero() {
		err = os.Chtimes(name, modTime, modTime)
	}
	if err == nil {
		err = os.Rename(name, target)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}

// sweepIncoming removes what interrupted writes left behind. Nothing in the
// incoming folder was ever recorded in the catalog.
func (s *Store) sweepIncoming() error {
	entries, err := os.ReadDir(s.incoming())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			_ = os.Remove(filepath.Join(s.incoming(), e.Name()))
		}
	}
	return nil
}

func (s *Store) indexText(ctx context.Context, tx *sql.Tx, m Memory, attachmentID, rel, sum string, size int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM memories_fts WHERE attachment_id = ?`, attachmentID); err != nil {
		return err
	}
	body := ""
	if size <= maxIndexedText {
		if data, err := os.ReadFile(s.blobPath(sum)); err == nil && utf8.Valid(data) && !strings.ContainsRune(string(data), 0) {
			body = string(data)
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO memories_fts (attachment_id, memory_id, title, note, rel_path, body) VALUES (?, ?, ?, ?, ?, ?)`,
		attachmentID, m.ID, m.Title, m.Note, rel, body)
	return err
}

func hashFile(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ---- small helpers

var reservedWindowsNames = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true}

// cleanRel validates a path inside a memory: relative, slash separated, no
// parent steps, and no element Windows cannot store, so a store stays portable
// between machines.
func cleanRel(rel string) (string, error) {
	rel = strings.ReplaceAll(strings.TrimSpace(rel), `\`, "/")
	if rel == "" {
		return "", errors.New("file path is required")
	}
	if strings.HasPrefix(rel, "/") || filepath.VolumeName(filepath.FromSlash(rel)) != "" {
		return "", fmt.Errorf("file path must be relative, got %q", rel)
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("file path %q leaves the memory", rel)
	}
	for _, part := range strings.Split(cleaned, "/") {
		stem := strings.ToLower(strings.TrimRight(strings.SplitN(part, ".", 2)[0], " "))
		switch {
		case strings.ContainsAny(part, `<>:"|?*`) || strings.ContainsFunc(part, func(r rune) bool { return r < 0x20 }):
			return "", fmt.Errorf("file name %q contains a character that cannot be stored", part)
		case strings.HasSuffix(part, ".") || strings.HasSuffix(part, " "):
			return "", fmt.Errorf("file name %q cannot end with a dot or a space", part)
		case reservedWindowsNames[stem]:
			return "", fmt.Errorf("file name %q is reserved by Windows", part)
		case strings.HasPrefix(part, ".placing-"):
			return "", fmt.Errorf("file name %q is reserved", part)
		}
	}
	return cleaned, nil
}

func scopeDirName(kind, id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	name := b.String()
	if len(name) > 60 {
		// Long or lossy ids stay distinct through a short hash of the original.
		sum := sha256.Sum256([]byte(id))
		name = name[:48] + "-" + hex.EncodeToString(sum[:5])
	} else if name != id {
		sum := sha256.Sum256([]byte(id))
		name += "-" + hex.EncodeToString(sum[:3])
	}
	return kind + "-" + name
}

func kindOf(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html", ".htm":
		return KindHTML
	case ".md", ".markdown", ".mdx":
		return KindMarkdown
	}
	return KindGeneric
}

func contentTypeOf(rel string) string {
	ext := strings.ToLower(path.Ext(rel))
	switch ext {
	case ".md", ".markdown", ".mdx":
		return "text/markdown; charset=utf-8"
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

func isBundleDir(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".icon", ".app", ".bundle", ".xcassets":
		return true
	}
	return false
}

func newID() string {
	if id, err := uuid.NewV7(); err == nil {
		return id.String()
	}
	return uuid.NewString()
}

// stamp formats a time with a fixed number of digits, so that sorting the
// stored text sorts by time.
func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00") }

func parseStamp(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func newHash() hash.Hash { return sha256.New() }

func hashSum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }
