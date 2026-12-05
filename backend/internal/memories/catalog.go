package memories

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// The catalog is the only database for memories. ao.db holds nothing
// authoritative about them, so replacing the app's data directory cannot lose
// or orphan a memory.
const catalogSchema = `
CREATE TABLE store_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE memories (
  id                TEXT PRIMARY KEY,
  scope_kind        TEXT NOT NULL CHECK (scope_kind IN ('project','scratchpad','user')),
  scope_id          TEXT NOT NULL,
  title             TEXT NOT NULL,
  note              TEXT NOT NULL DEFAULT '',
  origin_kind       TEXT NOT NULL CHECK (origin_kind IN ('agent','user','render','import_artifact')),
  origin_session_id TEXT NOT NULL DEFAULT '',
  origin_turn_id    TEXT NOT NULL DEFAULT '',
  origin_harness    TEXT NOT NULL DEFAULT '',
  pinned            INTEGER NOT NULL DEFAULT 0,
  created_at        TIMESTAMP NOT NULL,
  updated_at        TIMESTAMP NOT NULL,
  deleted_at        TIMESTAMP,
  trash_path        TEXT NOT NULL DEFAULT '',
  -- Where the memory's files are, relative to library/. Empty means the
  -- default, <scope>/<id>. A session's memory has a folder named by the session.
  folder            TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_memories_scope ON memories(scope_kind, scope_id);
CREATE INDEX idx_memories_session ON memories(origin_session_id);

CREATE TABLE attachments (
  id             TEXT PRIMARY KEY,
  memory_id      TEXT NOT NULL REFERENCES memories(id) ON DELETE RESTRICT,
  rel_path       TEXT NOT NULL,
  is_bundle      INTEGER NOT NULL DEFAULT 0,
  kind           TEXT NOT NULL,
  content_type   TEXT NOT NULL,
  size           INTEGER NOT NULL,
  sha256         TEXT NOT NULL,
  mtime_ns       INTEGER NOT NULL,
  previous_paths TEXT NOT NULL DEFAULT '[]',
  registered     INTEGER NOT NULL DEFAULT 1,
  registered_at  TIMESTAMP,
  -- The file last seen at rel_path, so a rename made outside the app keeps the
  -- attachment's id, history and share link. All zero when no file is there.
  file_dev        INTEGER NOT NULL DEFAULT 0,
  file_ino        INTEGER NOT NULL DEFAULT 0,
  file_birth      INTEGER NOT NULL DEFAULT 0,
  file_generation INTEGER NOT NULL DEFAULT 0,
  file_mtime      INTEGER NOT NULL DEFAULT 0,
  -- 1 for a file tracked in a session's folder; such a row exists before its
  -- content has been recorded as a version.
  tracked        INTEGER NOT NULL DEFAULT 0,
  created_at     TIMESTAMP NOT NULL,
  deleted_at     TIMESTAMP,
  UNIQUE (memory_id, rel_path)
);

CREATE TABLE attachment_versions (
  attachment_id TEXT NOT NULL REFERENCES attachments(id) ON DELETE RESTRICT,
  version       INTEGER NOT NULL CHECK (version >= 1),
  sha256        TEXT NOT NULL,
  size          INTEGER NOT NULL,
  content_type  TEXT NOT NULL,
  mtime_ns      INTEGER NOT NULL,
  created_at    TIMESTAMP NOT NULL,
  source        TEXT NOT NULL CHECK (source IN ('agent','user','import')),
  harness       TEXT NOT NULL DEFAULT '',
  restored_from INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (attachment_id, version)
);
CREATE INDEX idx_versions_sha ON attachment_versions(sha256);

CREATE TABLE share_links (
  control_plane_url     TEXT NOT NULL,
  attachment_id         TEXT NOT NULL,
  share_id              TEXT NOT NULL,
  url                   TEXT NOT NULL DEFAULT '',
  access                TEXT NOT NULL DEFAULT '',
  published_fingerprint TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (control_plane_url, attachment_id)
);

CREATE TABLE index_state (
  attachment_id  TEXT NOT NULL,
  bank_id        TEXT NOT NULL,
  document_id    TEXT NOT NULL,
  indexed_sha256 TEXT NOT NULL DEFAULT '',
  status         TEXT NOT NULL CHECK (status IN ('pending','ready','failed','skipped_unsupported','skipped_too_large')),
  error          TEXT NOT NULL DEFAULT '',
  updated_at     TIMESTAMP NOT NULL,
  PRIMARY KEY (attachment_id, bank_id)
);

CREATE TABLE legacy_artifact_map (
  source_store_id    TEXT NOT NULL,
  session_id         TEXT NOT NULL,
  legacy_path        TEXT NOT NULL,
  legacy_artifact_id TEXT NOT NULL DEFAULT '',
  attachment_id      TEXT NOT NULL,
  source_sha256      TEXT NOT NULL,
  imported_at        TIMESTAMP NOT NULL,
  PRIMARY KEY (source_store_id, session_id, legacy_path)
);
CREATE INDEX idx_legacy_attachment ON legacy_artifact_map(attachment_id);

CREATE TABLE migration_runs (
  id          TEXT PRIMARY KEY,
  kind        TEXT NOT NULL,
  source_dir  TEXT NOT NULL,
  started_at  TIMESTAMP NOT NULL,
  finished_at TIMESTAMP,
  status      TEXT NOT NULL,
  counts_json TEXT NOT NULL DEFAULT '{}',
  report_path TEXT NOT NULL DEFAULT ''
);

CREATE VIRTUAL TABLE memories_fts USING fts5(
  attachment_id UNINDEXED, memory_id UNINDEXED, title, note, rel_path, body
);
`

func catalogDSN(home string, readOnly bool) string {
	file := url.URL{Path: filepath.Join(home, catalogDir, catalogName)}
	dsn := "file:" + file.EscapedPath()
	if readOnly {
		return dsn + "?mode=ro&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	}
	// synchronous(FULL): a memory that was reported saved must survive a power cut.
	return dsn + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(FULL)"
}

func openCatalog(ctx context.Context, home string, readOnly bool) (*sql.DB, error) {
	db, err := sql.Open("sqlite", catalogDSN(home, readOnly))
	if err != nil {
		return nil, fmt.Errorf("open memories catalog: %w", err)
	}
	// One connection: writes are already serialised by the store, and a single
	// connection keeps a read made right after a write on the same snapshot.
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open memories catalog: %w", err)
	}
	return db, nil
}

func initCatalog(ctx context.Context, db *sql.DB, marker Marker) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("create memories catalog: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, catalogSchema); err != nil {
		return fmt.Errorf("create memories catalog: %w", err)
	}
	for key, value := range map[string]string{
		"store_id":           marker.StoreID,
		"schema_version":     strconv.Itoa(marker.SchemaVersion),
		"created_at":         marker.CreatedAt.Format(time.RFC3339Nano),
		"engine_initialized": "false",
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO store_meta (key, value) VALUES (?, ?)`, key, value); err != nil {
			return fmt.Errorf("create memories catalog: %w", err)
		}
	}
	return tx.Commit()
}

// Meta reads one store_meta value; ok is false when it is not set.
func (s *Store) Meta(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM store_meta WHERE key = ?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return value, err == nil, err
}

// SetMeta writes one store_meta value.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	if err := s.writable(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO store_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
