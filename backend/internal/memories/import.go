package memories

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Importing the artifacts an earlier version kept under the app data directory.
//
// The import only ever reads its source: files are opened for reading, and the
// app database is read from a private copy. It is idempotent: every imported
// file is recorded in legacy_artifact_map, so running it again, or resuming
// after an interruption, copies only what is not there yet. Every file is
// hashed at its source and again after it is stored; a mismatch is reported
// and that file is left for the next run.

const (
	legacyArtifactsDir = "artifacts"
	legacyVersionsDir  = ".versions"
	legacyShareLinks   = "share-links.json"
	// recoveredScope holds files whose session is no longer in the app database.
	recoveredScope = "recovered"
)

// importNamespace makes a session's memory id the same on every run.
var importNamespace = uuid.MustParse("6f0c5f3e-9c1d-4b55-8d6e-2a8f0b7c4e11")

// LegacySession is a session row as far as the import needs it.
type LegacySession struct {
	ID          string
	ProjectID   string
	Harness     string
	DisplayName string
	Prompt      string
	ArtifactDir string
}

// LegacyArtifact is a session_artifacts row.
type LegacyArtifact struct {
	ID         string
	SessionID  string
	Path       string
	Registered bool
	// RegisteredAt is when the agent marked the file as a deliverable; zero when it never did.
	RegisteredAt  time.Time
	PreviousPaths []string
	CreatedAt     time.Time
}

// LegacyVersion is a session_artifact_versions row.
type LegacyVersion struct {
	SessionID    string
	Path         string
	Version      int
	SHA256       string
	Size         int64
	ContentType  string
	ModTime      time.Time
	CreatedAt    time.Time
	Source       string
	Harness      string
	RestoredFrom int
}

// LegacyCatalog is what the app database knew about artifacts. It may be
// empty: files are imported from the folders either way.
type LegacyCatalog struct {
	Sessions  map[string]LegacySession
	Artifacts []LegacyArtifact
	Versions  []LegacyVersion
	// Note says how the catalog was read, for the report.
	Note string
}

// ImportOptions describes one import.
type ImportOptions struct {
	// DataDir is the app data directory that holds artifacts/ and share-links.json.
	DataDir string
	// Catalog is read from DataDir's database when nil.
	Catalog *LegacyCatalog
	// Progress, when set, is called after each session.
	Progress func(done, total int)
	// Quiet leaves no report and no run record when the run found nothing to
	// copy and nothing failed, for the check the daemon makes at every start.
	Quiet bool
}

// ImportFailure is one file that was not imported.
type ImportFailure struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Error     string `json:"error"`
}

// ImportReport is the outcome of one import run.
type ImportReport struct {
	RunID                string          `json:"runId"`
	SourceDir            string          `json:"sourceDir"`
	SourceID             string          `json:"sourceId"`
	StartedAt            time.Time       `json:"startedAt"`
	FinishedAt           time.Time       `json:"finishedAt"`
	Status               string          `json:"status"`
	CatalogNote          string          `json:"catalogNote"`
	Sessions             int             `json:"sessions"`
	MemoriesCreated      int             `json:"memoriesCreated"`
	FilesImported        int             `json:"filesImported"`
	FilesAlreadyImported int             `json:"filesAlreadyImported"`
	VersionsImported     int             `json:"versionsImported"`
	UnattributedVersions []string        `json:"unattributedVersions"`
	BytesCopied          int64           `json:"bytesCopied"`
	ShareLinksImported   int             `json:"shareLinksImported"`
	Recovered            []string        `json:"recoveredSessions"`
	Failures             []ImportFailure `json:"failures"`
	ReportPath           string          `json:"reportPath"`
}

// LegacySourceID names a data directory in legacy_artifact_map.
func LegacySourceID(dataDir string) string {
	sum := sha256.Sum256([]byte(fold(filepath.Clean(dataDir))))
	return hex.EncodeToString(sum[:8])
}

// ImportArtifacts copies the artifacts under opts.DataDir into the store.
func (s *Store) ImportArtifacts(ctx context.Context, opts ImportOptions) (ImportReport, error) {
	report := ImportReport{RunID: newID(), SourceDir: filepath.Clean(opts.DataDir), StartedAt: s.now(), Status: "running",
		UnattributedVersions: []string{}, Recovered: []string{}, Failures: []ImportFailure{}}
	report.SourceID = LegacySourceID(report.SourceDir)
	if err := s.writable(); err != nil {
		return report, err
	}
	if within(s.home, report.SourceDir) || samePath(s.home, report.SourceDir) {
		return report, fmt.Errorf("%w: the Memories folder is inside the folder being imported", ErrReservedLocation)
	}
	catalog := opts.Catalog
	if catalog == nil {
		read, err := ReadLegacyCatalog(ctx, report.SourceDir)
		if err != nil && opts.Quiet && !errors.Is(err, fs.ErrNotExist) {
			// The database is there but could not be read just now. Importing without it
			// would file every session under Recovered for good, so the automatic run
			// stops and the next start tries again.
			return report, fmt.Errorf("read the app database: %w", err)
		}
		if err != nil {
			// A lost database, or a run the user asked for, must not cost the files.
			read = &LegacyCatalog{Sessions: map[string]LegacySession{}, Note: "app database not readable (" + err.Error() + "); importing files only"}
		}
		catalog = read
	}
	report.CatalogNote = catalog.Note
	if _, err := s.db.ExecContext(ctx, `INSERT INTO migration_runs (id, kind, source_dir, started_at, status) VALUES (?, 'artifacts', ?, ?, 'running')`,
		report.RunID, report.SourceDir, stamp(report.StartedAt)); err != nil {
		return report, err
	}

	dirs, err := legacySessionDirs(report.SourceDir, catalog, s.home)
	if err != nil {
		return s.finishImport(ctx, report, err)
	}
	need, err := dirBytes(ctx, dirs)
	if err != nil {
		return s.finishImport(ctx, report, err)
	}
	// Current files are stored twice (named file and version), so allow for both.
	if free, ok := freeBytes(s.home); ok && free < uint64(need)*2+(64<<20) { //nolint:gosec // G115: a sum of file sizes is never negative
		return s.finishImport(ctx, report, fmt.Errorf("not enough free space in %s: the import needs about %d MB and %d MB are free", s.home, (need*2)>>20, free>>20))
	}

	ids := make([]string, 0, len(dirs))
	for id := range dirs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	report.Sessions = len(ids)
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return s.finishImport(ctx, report, err)
		}
		if err := s.importSession(ctx, &report, catalog, id, dirs[id]); err != nil {
			return s.finishImport(ctx, report, err)
		}
		if opts.Progress != nil {
			opts.Progress(i+1, len(ids))
		}
	}
	if err := s.importShareLinks(ctx, &report); err != nil {
		report.Failures = append(report.Failures, ImportFailure{Path: legacyShareLinks, Error: err.Error()})
	}
	if opts.Quiet && report.FilesImported == 0 && report.VersionsImported == 0 && len(report.Failures) == 0 && len(report.UnattributedVersions) == 0 {
		report.FinishedAt, report.Status = s.now(), "complete"
		_, _ = s.db.ExecContext(ctx, `DELETE FROM migration_runs WHERE id = ?`, report.RunID)
		return report, nil
	}
	return s.finishImport(ctx, report, nil)
}

func (s *Store) finishImport(ctx context.Context, report ImportReport, runErr error) (ImportReport, error) {
	report.FinishedAt = s.now()
	switch {
	case runErr != nil:
		report.Status = "failed"
		report.Failures = append(report.Failures, ImportFailure{Error: runErr.Error()})
	case len(report.Failures) > 0:
		report.Status = "incomplete"
	default:
		report.Status = "complete"
	}
	report.ReportPath = filepath.Join(s.home, logsDir, "import-"+report.StartedAt.Format("20060102T150405Z")+"-"+report.RunID[:8]+".json")
	if data, err := json.MarshalIndent(report, "", "  "); err == nil {
		_ = os.MkdirAll(filepath.Dir(report.ReportPath), 0o700)
		_ = os.WriteFile(report.ReportPath, append(data, '\n'), 0o600)
	}
	counts, _ := json.Marshal(map[string]any{"sessions": report.Sessions, "files": report.FilesImported, "alreadyImported": report.FilesAlreadyImported,
		"versions": report.VersionsImported, "bytes": report.BytesCopied, "shareLinks": report.ShareLinksImported, "failures": len(report.Failures)})
	// Use a context that outlives a cancelled run, so the run's outcome is still recorded.
	_, _ = s.db.ExecContext(context.WithoutCancel(ctx), `UPDATE migration_runs SET finished_at = ?, status = ?, counts_json = ?, report_path = ? WHERE id = ?`,
		stamp(report.FinishedAt), report.Status, string(counts), report.ReportPath, report.RunID)
	return report, runErr
}

func (s *Store) importSession(ctx context.Context, report *ImportReport, catalog *LegacyCatalog, sessionID, dir string) error {
	session, known := catalog.Sessions[sessionID]
	in := NewMemory{
		ID:              uuid.NewSHA1(importNamespace, []byte(report.SourceID+"/"+sessionID)).String(),
		OriginKind:      OriginImport,
		OriginSessionID: sessionID,
		OriginHarness:   session.Harness,
		// The same folder a live session's files are in, so a session that is still
		// open after the import carries on in the place its files were copied to.
		Folder: SessionFolder(sessionID),
	}
	switch {
	case !known:
		in.ScopeKind, in.ScopeID, in.Title = ScopeUser, recoveredScope, "Recovered: "+sessionID
		in.Note = "Files found in the artifacts folder of a session that is no longer in the app database."
		report.Recovered = append(report.Recovered, sessionID)
	case session.ProjectID != "":
		in.ScopeKind, in.ScopeID, in.Title = ScopeProject, session.ProjectID, legacyTitle(session)
	default:
		in.ScopeKind, in.ScopeID, in.Title = ScopeScratchpad, sessionID, legacyTitle(session)
	}
	mem, err := s.Memory(ctx, in.ID)
	if errors.Is(err, ErrNotFound) {
		// Emptied from the trash: the user deleted it for good. The source folder is
		// still there, and importing it again would undo that.
		if _, emptied, metaErr := s.Meta(ctx, emptiedKey(in.ID)); metaErr != nil {
			return metaErr
		} else if emptied {
			return nil
		}
		if mem, err = s.CreateMemory(ctx, in); err != nil {
			return err
		}
		report.MemoriesCreated++
	} else if err != nil {
		return err
	}
	if mem.DeletedAt != nil {
		return nil // the user already deleted this import; do not bring it back
	}

	byPath := map[string]LegacyArtifact{}
	for _, a := range catalog.Artifacts {
		if a.SessionID == sessionID {
			byPath[a.Path] = a
		}
	}
	fail := func(path string, err error) {
		report.Failures = append(report.Failures, ImportFailure{SessionID: sessionID, Path: path, Error: err.Error()})
	}

	// History first, oldest version first, so numbering and order are the original ones.
	attributed := map[string]bool{}
	for _, v := range catalog.Versions {
		if v.SessionID != sessionID {
			continue
		}
		attributed[v.SHA256] = true
		blob := filepath.Join(dir, legacyVersionsDir, "blobs", v.SHA256[:min(2, len(v.SHA256))], v.SHA256)
		f, err := os.Open(blob)
		if err != nil {
			fail(v.Path, fmt.Errorf("version %d: %w", v.Version, err))
			continue
		}
		source := SourceImport
		if v.Source == SourceAgent || v.Source == SourceUser {
			source = v.Source
		}
		before, _ := s.versionCount(ctx, mem.ID, v.Path)
		_, err = s.AddFile(ctx, mem.ID, FileInput{RelPath: v.Path, Content: f, ExpectSHA256: v.SHA256, AttachmentID: byPath[v.Path].ID,
			Source: source, Harness: v.Harness, ModTime: v.ModTime, CreatedAt: v.CreatedAt, RestoredFrom: v.RestoredFrom,
			Version: v.Version, HistoryOnly: true, Unregistered: !byPath[v.Path].Registered})
		_ = f.Close()
		if err != nil {
			fail(v.Path, fmt.Errorf("version %d: %w", v.Version, err))
			continue
		}
		if after, _ := s.versionCount(ctx, mem.ID, v.Path); after > before {
			report.VersionsImported++
			report.BytesCopied += v.Size
		}
	}

	// Then the files as they are now.
	files, err := legacyFiles(ctx, dir)
	if err != nil {
		return fmt.Errorf("list %s: %w", dir, err)
	}
	for _, rel := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		file := filepath.Join(dir, filepath.FromSlash(rel))
		sourceSum, err := hashFile(file)
		if err != nil {
			fail(rel, err)
			continue
		}
		var mapped string
		err = s.db.QueryRowContext(ctx, `SELECT source_sha256 FROM legacy_artifact_map WHERE source_store_id = ? AND session_id = ? AND legacy_path = ?`,
			report.SourceID, sessionID, rel).Scan(&mapped)
		if err == nil && mapped == sourceSum {
			report.FilesAlreadyImported++
			continue
		}
		f, err := os.Open(file)
		if err != nil {
			fail(rel, err)
			continue
		}
		info, _ := f.Stat()
		legacy := byPath[rel]
		_, known := byPath[rel]
		a, err := s.AddFile(ctx, mem.ID, FileInput{RelPath: rel, Content: f, ExpectSHA256: sourceSum, AttachmentID: legacy.ID, Source: SourceImport,
			ModTime: info.ModTime(), IsBundle: inBundle(rel), Unregistered: known && !legacy.Registered})
		_ = f.Close()
		if err != nil {
			fail(rel, err)
			continue
		}
		// Read back from the store before the file is recorded as imported.
		if got, err := hashFile(filepath.Join(s.memoryDir(mem), filepath.FromSlash(rel))); err != nil || got != sourceSum {
			fail(rel, fmt.Errorf("%w: stored copy does not match the source", ErrVerify))
			continue
		}
		previous, _ := json.Marshal(legacy.PreviousPaths)
		if len(legacy.PreviousPaths) == 0 {
			previous = []byte("[]")
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		// A session's view decides what is a deliverable from registered_at alone, so
		// the time the agent marked the file comes across, not just the fact.
		var registeredAt any
		if !known || legacy.Registered {
			at := legacy.RegisteredAt
			if at.IsZero() {
				at = cmp.Or(legacy.CreatedAt, s.now())
			}
			registeredAt = stamp(at)
		}
		_, err = tx.ExecContext(ctx, `UPDATE attachments SET previous_paths = ?, registered = ?, registered_at = ? WHERE id = ?`, string(previous), boolInt(!known || legacy.Registered), registeredAt, a.ID)
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO legacy_artifact_map (source_store_id, session_id, legacy_path, legacy_artifact_id, attachment_id, source_sha256, imported_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(source_store_id, session_id, legacy_path) DO UPDATE SET attachment_id = excluded.attachment_id, source_sha256 = excluded.source_sha256, imported_at = excluded.imported_at`,
				report.SourceID, sessionID, rel, legacy.ID, a.ID, sourceSum, stamp(s.now()))
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		report.FilesImported++
		report.BytesCopied += info.Size()
	}

	// Stored versions the database does not describe (it was lost, or they are
	// per-turn snapshots) are kept as content, named by hash, and listed.
	for _, sub := range []string{"blobs", "kept"} {
		_ = filepath.WalkDir(filepath.Join(dir, legacyVersionsDir, sub), func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || !d.Type().IsRegular() || len(d.Name()) != 64 || attributed[d.Name()] {
				return nil
			}
			if _, err := os.Stat(s.blobPath(d.Name())); err == nil {
				return nil
			}
			// The file is named by its hash and is stored only if its content has that hash,
			// so one swapped during the walk is refused, not kept.
			f, err := os.Open(p) //nolint:gosec // G122: content is verified against its name below
			if err != nil {
				fail(filepath.ToSlash(filepath.Join(legacyVersionsDir, sub, d.Name())), err)
				return nil
			}
			defer func() { _ = f.Close() }()
			if err := s.beginWrite(); err != nil {
				return err
			}
			staged, err := s.stage(f)
			if err == nil && staged.sum != d.Name() {
				s.discard(staged)
				err = fmt.Errorf("%w: content has hash %s", ErrVerify, staged.sum)
			}
			if err == nil {
				err = s.commitBlob(staged)
			}
			s.mu.Unlock()
			if err != nil {
				fail(filepath.ToSlash(filepath.Join(legacyVersionsDir, sub, d.Name())), err)
				return nil
			}
			attributed[d.Name()] = true
			report.UnattributedVersions = append(report.UnattributedVersions, sessionID+"/"+d.Name())
			report.BytesCopied += staged.size
			return ctx.Err()
		})
	}
	return nil
}

func (s *Store) versionCount(ctx context.Context, memoryID, rel string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachment_versions v JOIN attachments a ON a.id = v.attachment_id WHERE a.memory_id = ? AND a.rel_path = ?`, memoryID, rel).Scan(&n)
	return n, err
}

// importShareLinks copies the local records of published links. The links
// themselves live on the cloud service and are not touched; an attachment kept
// its artifact id, so a record keyed by id needs no translation.
func (s *Store) importShareLinks(ctx context.Context, report *ImportReport) error {
	data, err := os.ReadFile(filepath.Join(report.SourceDir, legacyShareLinks))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var records map[string]struct {
		ShareID     string `json:"shareId"`
		Fingerprint string `json:"fingerprint"`
		URL         string `json:"url"`
		Access      string `json:"access"`
	}
	if err := json.Unmarshal(data, &records); err != nil {
		return fmt.Errorf("%s is not valid: %w", legacyShareLinks, err)
	}
	keys := make([]string, 0, len(records))
	for key := range records {
		keys = append(keys, key)
	}
	// Path-keyed records first: a record keyed by id is the newer form and wins.
	sort.Slice(keys, func(i, j int) bool {
		return len(strings.Split(keys[i], ",")) < len(strings.Split(keys[j], ",")) || keys[i] < keys[j]
	})
	for _, key := range keys {
		record := records[key]
		var parts []string
		if json.Unmarshal([]byte(key), &parts) != nil || len(parts) < 3 || len(parts) > 4 || record.ShareID == "" {
			continue
		}
		var attachmentID string
		switch {
		case len(parts) == 4 && parts[2] == "" && parts[3] != "":
			attachmentID = parts[3]
			if _, err := s.attachmentByID(ctx, attachmentID); err != nil {
				continue // the file it named was not imported
			}
		case len(parts) == 3:
			err := s.db.QueryRowContext(ctx, `SELECT attachment_id FROM legacy_artifact_map WHERE source_store_id = ? AND session_id = ? AND legacy_path = ?`,
				report.SourceID, parts[1], parts[2]).Scan(&attachmentID)
			if err != nil {
				continue
			}
		default:
			continue
		}
		if err := s.PutShareLink(ctx, ShareLink{ControlPlaneURL: parts[0], AttachmentID: attachmentID, ShareID: record.ShareID, URL: record.URL, Access: record.Access, PublishedFingerprint: record.Fingerprint}); err != nil {
			return err
		}
		report.ShareLinksImported++
	}
	return nil
}

// LegacyAttachment finds the attachment an old artifact path became, for
// requests that still name a session and a path.
func (s *Store) LegacyAttachment(ctx context.Context, sessionID, legacyPath string) (Attachment, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT attachment_id FROM legacy_artifact_map WHERE session_id = ? AND legacy_path = ? ORDER BY imported_at DESC LIMIT 1`, sessionID, legacyPath).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Attachment{}, fmt.Errorf("artifact %s of session %s: %w", legacyPath, sessionID, ErrNotFound)
	}
	if err != nil {
		return Attachment{}, err
	}
	return s.attachmentByID(ctx, id)
}

// ImportRuns lists past imports, newest first.
func (s *Store) ImportRuns(ctx context.Context) ([]ImportReport, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, source_dir, started_at, COALESCE(finished_at, ''), status, report_path FROM migration_runs WHERE kind = 'artifacts' ORDER BY started_at DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ImportReport{}
	for rows.Next() {
		var r ImportReport
		var started, finished string
		if err := rows.Scan(&r.RunID, &r.SourceDir, &started, &finished, &r.Status, &r.ReportPath); err != nil {
			return nil, err
		}
		r.StartedAt, r.FinishedAt = parseStamp(started), parseStamp(finished)
		if data, err := os.ReadFile(r.ReportPath); err == nil {
			_ = json.Unmarshal(data, &r)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- reading the source

// legacySessionDirs maps each session with an artifact folder to that folder.
//
// A session that was already moved records its folder in the store. That folder
// is where the files went, not where they came from: the legacy folder stays
// the source, or every later run would read the store as if it were the old
// layout, look for version content that was never kept there, and report it
// missing.
func legacySessionDirs(dataDir string, catalog *LegacyCatalog, home string) (map[string]string, error) {
	dirs := map[string]string{}
	entries, err := os.ReadDir(filepath.Join(dataDir, legacyArtifactsDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			dirs[e.Name()] = filepath.Join(dataDir, legacyArtifactsDir, e.Name())
		}
	}
	// A session may record a folder somewhere else.
	for id, session := range catalog.Sessions {
		if session.ArtifactDir == "" || inStore(session.ArtifactDir, home) {
			continue
		}
		if info, err := os.Stat(session.ArtifactDir); err == nil && info.IsDir() {
			dirs[id] = session.ArtifactDir
		}
	}
	return dirs, nil
}

// legacyFiles lists every regular file of an artifact folder except its
// version store, as slash-separated relative paths.
func legacyFiles(ctx context.Context, dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() && d.Name() == legacyVersionsDir && filepath.Dir(p) == dir {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			out = append(out, filepath.ToSlash(rel))
		}
		return ctx.Err()
	})
	sort.Strings(out)
	return out, err
}

func dirBytes(ctx context.Context, dirs map[string]string) (int64, error) {
	var total int64
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, walkErr error) error {
			// An entry that cannot be read is left out of the estimate; the copy reports it.
			if walkErr == nil && d.Type().IsRegular() {
				if info, err := d.Info(); err == nil {
					total += info.Size()
				}
			}
			return ctx.Err()
		})
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}

func inBundle(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		if isBundleDir(part) {
			return true
		}
	}
	return false
}

func legacyTitle(s LegacySession) string {
	if t := strings.TrimSpace(s.DisplayName); t != "" {
		return t
	}
	if line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(s.Prompt), "\n", 2)[0]); line != "" {
		if r := []rune(line); len(r) > 80 {
			return string(r[:80]) + "…"
		}
		return line
	}
	return "Session " + s.ID
}

// ReadLegacyCatalog reads what the app database under dataDir knows about
// artifacts. It reads a private copy of the database, so the source is never
// opened for writing, checkpointed or given new sidecar files. The copy is
// made inside the data directory, where app state belongs, and is removed
// before this returns.
func ReadLegacyCatalog(ctx context.Context, dataDir string) (*LegacyCatalog, error) {
	source := filepath.Join(dataDir, "ao.db")
	if _, err := os.Stat(source); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(dataDir, "memories-import-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := snapshotDatabase(ctx, source, filepath.Join(tmp, "ao.db")); err != nil {
		return nil, err
	}
	file := url.URL{Path: filepath.Join(tmp, "ao.db")}
	db, err := sql.Open("sqlite", "file:"+file.EscapedPath()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	catalog := &LegacyCatalog{Sessions: map[string]LegacySession{}, Note: "read from a copy of " + source}

	sessions, err := collect(ctx, db, func(rows *sql.Rows) (LegacySession, error) {
		var sess LegacySession
		err := rows.Scan(&sess.ID, &sess.ProjectID, &sess.Harness, &sess.DisplayName, &sess.Prompt, &sess.ArtifactDir)
		return sess, err
	}, `SELECT id, COALESCE(project_id, ''), harness, display_name, prompt, artifact_dir FROM sessions`)
	if err != nil {
		return nil, fmt.Errorf("read sessions: %w", err)
	}
	for _, sess := range sessions {
		catalog.Sessions[sess.ID] = sess
	}

	// Either artifact table may be missing in a database from an older version.
	if ok, err := hasTable(ctx, db, "session_artifacts"); err != nil {
		return nil, err
	} else if ok {
		if catalog.Artifacts, err = collect(ctx, db, scanLegacyArtifact, `SELECT `+legacyArtifactColumns+` FROM session_artifacts`); err != nil {
			return nil, fmt.Errorf("read artifacts: %w", err)
		}
	}
	if ok, err := hasTable(ctx, db, "session_artifact_versions"); err != nil {
		return nil, err
	} else if ok {
		if catalog.Versions, err = collect(ctx, db, scanLegacyVersion, `SELECT `+legacyVersionColumns+` FROM session_artifact_versions ORDER BY session_id, path, version`); err != nil {
			return nil, fmt.Errorf("read artifact versions: %w", err)
		}
	}
	return catalog, nil
}

const (
	legacyArtifactColumns = `id, session_id, path, COALESCE(CAST(registered_at AS TEXT), ''), previous_paths, created_at`
	legacyVersionColumns  = `session_id, path, version, sha256, size, content_type, mtime, created_at, source, harness, restored_from`
)

func scanLegacyArtifact(rows *sql.Rows) (LegacyArtifact, error) {
	var a LegacyArtifact
	var registered, previous, created string
	if err := rows.Scan(&a.ID, &a.SessionID, &a.Path, &registered, &previous, &created); err != nil {
		return a, err
	}
	if a.Registered = registered != ""; a.Registered {
		a.RegisteredAt = parseStamp(registered)
	}
	// Earlier names are a convenience for links; a row whose list cannot be read still imports.
	_ = json.Unmarshal([]byte(previous), &a.PreviousPaths)
	a.CreatedAt = parseStamp(created)
	return a, nil
}

func scanLegacyVersion(rows *sql.Rows) (LegacyVersion, error) {
	var v LegacyVersion
	var mtime int64
	var created string
	if err := rows.Scan(&v.SessionID, &v.Path, &v.Version, &v.SHA256, &v.Size, &v.ContentType, &mtime, &created, &v.Source, &v.Harness, &v.RestoredFrom); err != nil {
		return v, err
	}
	v.ModTime, v.CreatedAt = time.Unix(0, mtime).UTC(), parseStamp(created)
	return v, nil
}

// errDatabaseBusy reports that the app database kept changing while it was copied.
var errDatabaseBusy = errors.New("the app database kept changing while it was being copied")

// snapshotDatabase copies a SQLite database and its write-ahead log while
// nothing writes to them. The daemon may be writing the source, and a copy
// taken across a write is torn. Opening the source to ask SQLite for a snapshot
// would change its sidecar files, which this code promises not to do, so the
// copy is checked instead: it counts only when the source files have the same
// size and time before and after, and it is retried otherwise.
func snapshotDatabase(ctx context.Context, source, dst string) error {
	files := []string{"", "-wal"}
	state := func() string {
		var b strings.Builder
		for _, suffix := range files {
			if info, err := os.Stat(source + suffix); err == nil {
				fmt.Fprintf(&b, "%s:%d:%d;", suffix, info.Size(), info.ModTime().UnixNano())
			} else {
				fmt.Fprintf(&b, "%s:none;", suffix)
			}
		}
		return b.String()
	}
	for attempt := 0; attempt < 8; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, suffix := range files {
			_ = os.Remove(dst + suffix)
		}
		before := state()
		copied := true
		for _, suffix := range files {
			// The database file must be there; its write-ahead log is there only while one exists.
			if err := copyFile(source+suffix, dst+suffix); err != nil {
				if suffix == "" || !errors.Is(err, fs.ErrNotExist) {
					if errors.Is(err, fs.ErrNotExist) {
						return err
					}
					copied = false
				}
			}
		}
		if copied && state() == before {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(50*(attempt+1)) * time.Millisecond):
		}
	}
	return errDatabaseBusy
}

// inStore reports whether dir is the store's home or inside it.
func inStore(dir, home string) bool {
	return home != "" && (samePath(dir, home) || within(dir, home))
}

// emptiedKey names the store_meta entry left when a memory is emptied from the
// trash, so an import does not bring it back.
func emptiedKey(memoryID string) string { return "emptied:" + memoryID }

// legacyImportKey names the store_meta entry that records a finished automatic
// import of one data directory.
func legacyImportKey(dataDir string) string { return "legacy_import:" + LegacySourceID(dataDir) }

// LegacyImportDone reports whether the files an earlier version kept under
// dataDir were all brought into this store.
func (s *Store) LegacyImportDone(ctx context.Context, dataDir string) bool {
	value, ok, err := s.Meta(ctx, legacyImportKey(dataDir))
	return err == nil && ok && value == "complete"
}

// MarkLegacyImportDone records that nothing is left to bring in from dataDir,
// so later starts do not read the app database and every old folder again.
func (s *Store) MarkLegacyImportDone(ctx context.Context, dataDir string) error {
	return s.SetMeta(ctx, legacyImportKey(dataDir), "complete")
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

// ImportSession copies one session's artifacts into the store: the same
// verified, idempotent copy as ImportArtifacts, for a session that is still
// live. It writes no report file. A session with no artifact folder is a no-op.
func (s *Store) ImportSession(ctx context.Context, dataDir, sessionID string, catalog *LegacyCatalog) (ImportReport, error) {
	report := ImportReport{SourceDir: filepath.Clean(dataDir), StartedAt: s.now(), UnattributedVersions: []string{}, Recovered: []string{}, Failures: []ImportFailure{}}
	report.SourceID = LegacySourceID(report.SourceDir)
	if err := s.writable(); err != nil {
		return report, err
	}
	if catalog == nil {
		catalog = &LegacyCatalog{Sessions: map[string]LegacySession{}}
	}
	dir := filepath.Join(report.SourceDir, legacyArtifactsDir, sessionID)
	if recorded := catalog.Sessions[sessionID].ArtifactDir; recorded != "" && !inStore(recorded, s.home) {
		dir = recorded
	}
	files, err := legacyFiles(ctx, dir)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(files) == 0) {
		return report, nil
	}
	if err != nil {
		return report, err
	}
	report.Sessions = 1
	if err := s.importSession(ctx, &report, catalog, sessionID, dir); err != nil {
		return report, err
	}
	report.FinishedAt = s.now()
	return report, nil
}

// ReadLegacySessionCatalog reads one session's artifact rows from the app
// database the running daemon already has open. It opens a second, read-only
// connection: nothing is written, and no sidecar file is created that the
// daemon's own connection has not created already.
func ReadLegacySessionCatalog(ctx context.Context, dataDir, sessionID string) (*LegacyCatalog, error) {
	file := url.URL{Path: filepath.Join(dataDir, "ao.db")}
	db, err := sql.Open("sqlite", "file:"+file.EscapedPath()+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	catalog := &LegacyCatalog{Sessions: map[string]LegacySession{}}
	var sess LegacySession
	err = db.QueryRowContext(ctx, `SELECT id, COALESCE(project_id, ''), harness, display_name, prompt, artifact_dir FROM sessions WHERE id = ?`, sessionID).
		Scan(&sess.ID, &sess.ProjectID, &sess.Harness, &sess.DisplayName, &sess.Prompt, &sess.ArtifactDir)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read session %s: %w", sessionID, err)
	}
	if err == nil {
		catalog.Sessions[sess.ID] = sess
	}
	if catalog.Artifacts, err = collect(ctx, db, scanLegacyArtifact, `SELECT `+legacyArtifactColumns+` FROM session_artifacts WHERE session_id = ?`, sessionID); err != nil {
		return nil, fmt.Errorf("read artifacts of %s: %w", sessionID, err)
	}
	if catalog.Versions, err = collect(ctx, db, scanLegacyVersion, `SELECT `+legacyVersionColumns+` FROM session_artifact_versions WHERE session_id = ? ORDER BY path, version`, sessionID); err != nil {
		return nil, fmt.Errorf("read artifact versions of %s: %w", sessionID, err)
	}
	return catalog, nil
}
