package memories

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Delete moves a memory to the store's trash. Its files, history and catalog
// rows are all kept; only EmptyTrash removes anything, and only when asked.
func (s *Store) Delete(ctx context.Context, memoryID string) error {
	if err := s.writable(); err != nil {
		return err
	}
	if err := s.beginWrite(); err != nil {
		return err
	}
	defer s.mu.Unlock()
	m, err := s.memoryRow(ctx, memoryID)
	if err != nil {
		return err
	}
	if m.DeletedAt != nil {
		return nil
	}
	now := s.now()
	trashName := m.ID + "-" + now.Format("20060102T150405Z")
	from, to := s.memoryDir(m), filepath.Join(s.home, trashDir, trashName)
	if _, err := os.Stat(from); err == nil {
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := os.Rename(from, to); err != nil {
			return fmt.Errorf("move memory to trash: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	} else {
		trashName = ""
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE memories SET deleted_at = ?, trash_path = ?, updated_at = ? WHERE id = ?`, stamp(now), trashName, stamp(now), memoryID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memories_fts WHERE memory_id = ?`, memoryID); err != nil {
		return err
	}
	return tx.Commit()
}

// Undelete takes a memory back out of the trash.
func (s *Store) Undelete(ctx context.Context, memoryID string) (Memory, error) {
	if err := s.writable(); err != nil {
		return Memory{}, err
	}
	if err := s.beginWrite(); err != nil {
		return Memory{}, err
	}
	m, err := s.memoryRow(ctx, memoryID)
	if err != nil {
		s.mu.Unlock()
		return Memory{}, err
	}
	if m.DeletedAt == nil {
		s.mu.Unlock()
		return s.Memory(ctx, memoryID)
	}
	var trashName string
	if err := s.db.QueryRowContext(ctx, `SELECT trash_path FROM memories WHERE id = ?`, memoryID).Scan(&trashName); err != nil {
		s.mu.Unlock()
		return Memory{}, err
	}
	if trashName != "" {
		to := s.memoryDir(m)
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			s.mu.Unlock()
			return Memory{}, err
		}
		if err := os.Rename(filepath.Join(s.home, trashDir, trashName), to); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.mu.Unlock()
			return Memory{}, fmt.Errorf("take memory out of trash: %w", err)
		}
	}
	_, err = s.db.ExecContext(ctx, `UPDATE memories SET deleted_at = NULL, trash_path = '', updated_at = ? WHERE id = ?`, stamp(s.now()), memoryID)
	s.mu.Unlock()
	if err != nil {
		return Memory{}, err
	}
	restored, err := s.Memory(ctx, memoryID)
	if err != nil {
		return Memory{}, err
	}
	// Bring back whatever the folder is missing from stored versions, and reindex.
	if err := s.beginWrite(); err != nil {
		return Memory{}, err
	}
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, a := range restored.Attachments {
		if a.SHA256 == "" {
			continue
		}
		if err := s.placeCurrent(restored, a.RelPath, a.SHA256, a.ModTime); err != nil {
			return Memory{}, err
		}
		if err := s.indexText(ctx, tx, restored, a.ID, a.RelPath, a.SHA256, a.Size); err != nil {
			return Memory{}, err
		}
	}
	return restored, tx.Commit()
}

// EmptyTrash permanently removes every memory in the trash: its folder, its
// catalog rows, and the stored versions no other attachment still uses. It is
// the only operation in this package that destroys user content, and it runs
// only on an explicit request.
func (s *Store) EmptyTrash(ctx context.Context) (int, error) {
	if err := s.writable(); err != nil {
		return 0, err
	}
	if err := s.beginWrite(); err != nil {
		return 0, err
	}
	defer s.mu.Unlock()
	// Read under the lock: a memory restored while this call waited is no longer
	// in the trash, and must not be destroyed from an earlier list.
	trashed, err := s.List(ctx, ListFilter{OnlyDeleted: true})
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, m := range trashed {
		var trashName string
		if err := s.db.QueryRowContext(ctx, `SELECT trash_path FROM memories WHERE id = ?`, m.ID).Scan(&trashName); err != nil {
			return removed, err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return removed, err
		}
		sums, err := collect(ctx, tx, scanString, `SELECT DISTINCT v.sha256 FROM attachment_versions v JOIN attachments a ON a.id = v.attachment_id WHERE a.memory_id = ?`, m.ID)
		if err != nil {
			_ = tx.Rollback()
			return removed, err
		}
		for _, q := range []string{
			`DELETE FROM attachment_versions WHERE attachment_id IN (SELECT id FROM attachments WHERE memory_id = ?)`,
			`DELETE FROM share_links WHERE attachment_id IN (SELECT id FROM attachments WHERE memory_id = ?)`,
			`DELETE FROM index_state WHERE attachment_id IN (SELECT id FROM attachments WHERE memory_id = ?)`,
			`DELETE FROM attachments WHERE memory_id = ?`,
			`DELETE FROM memories WHERE id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, m.ID); err != nil {
				_ = tx.Rollback()
				return removed, err
			}
		}
		// Remember that it was deleted for good, so an import of the folder it came
		// from does not bring it back.
		if _, err := tx.ExecContext(ctx, `INSERT INTO store_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, emptiedKey(m.ID), stamp(s.now())); err != nil {
			_ = tx.Rollback()
			return removed, err
		}
		var unused []string
		for _, sum := range sums {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachment_versions WHERE sha256 = ?`, sum).Scan(&n); err != nil {
				_ = tx.Rollback()
				return removed, err
			}
			if n == 0 {
				unused = append(unused, sum)
			}
		}
		if err := tx.Commit(); err != nil {
			return removed, err
		}
		// Files go after the catalog commit: a crash leaves unreferenced files, never rows without files.
		if trashName != "" {
			_ = os.RemoveAll(filepath.Join(s.home, trashDir, trashName))
		}
		for _, sum := range unused {
			_ = os.Remove(s.blobPath(sum))
		}
		removed++
	}
	return removed, nil
}

// ---- search

// Hit is one keyword search result.
type Hit struct {
	MemoryID     string `json:"memoryId"`
	AttachmentID string `json:"attachmentId"`
	Title        string `json:"title"`
	RelPath      string `json:"relPath"`
	Snippet      string `json:"snippet"`
}

// Search finds memories by words in their title, note, file names and text
// content. It works with no search engine running.
func (s *Store) Search(ctx context.Context, query string, limit int) ([]Hit, error) {
	terms := strings.Fields(query)
	if len(terms) == 0 {
		return []Hit{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	// Each word is quoted, so punctuation in a query is text, not FTS syntax.
	for i, t := range terms {
		terms[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT memory_id, attachment_id, title, rel_path, snippet(memories_fts, 5, '', '', ' … ', 24)
		FROM memories_fts WHERE memories_fts MATCH ? ORDER BY rank LIMIT ?`, strings.Join(terms, " "), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Hit{}
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.MemoryID, &h.AttachmentID, &h.Title, &h.RelPath, &h.Snippet); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// ---- share links

// ShareLink is the local record of a link published to the cloud service. The
// shared copy itself lives there; this only remembers which attachment it is.
type ShareLink struct {
	ControlPlaneURL      string `json:"controlPlaneUrl"`
	AttachmentID         string `json:"attachmentId"`
	ShareID              string `json:"shareId"`
	URL                  string `json:"url"`
	Access               string `json:"access"`
	PublishedFingerprint string `json:"publishedFingerprint"`
}

// PutShareLink records or replaces a share link.
func (s *Store) PutShareLink(ctx context.Context, l ShareLink) error {
	if err := s.writable(); err != nil {
		return err
	}
	if l.ControlPlaneURL == "" || l.AttachmentID == "" || l.ShareID == "" {
		return errors.New("share link needs a service URL, an attachment id and a share id")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO share_links (control_plane_url, attachment_id, share_id, url, access, published_fingerprint)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(control_plane_url, attachment_id) DO UPDATE SET share_id = excluded.share_id, url = excluded.url, access = excluded.access, published_fingerprint = excluded.published_fingerprint`,
		l.ControlPlaneURL, l.AttachmentID, l.ShareID, l.URL, l.Access, l.PublishedFingerprint)
	return err
}

// DeleteShareLink forgets a share link.
func (s *Store) DeleteShareLink(ctx context.Context, controlPlaneURL, attachmentID string) error {
	if err := s.writable(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM share_links WHERE control_plane_url = ? AND attachment_id = ?`, controlPlaneURL, attachmentID)
	return err
}

// ShareLinks lists share links; controlPlaneURL "" lists them for every service.
func (s *Store) ShareLinks(ctx context.Context, controlPlaneURL string) ([]ShareLink, error) {
	q, args := `SELECT control_plane_url, attachment_id, share_id, url, access, published_fingerprint FROM share_links`, []any{}
	if controlPlaneURL != "" {
		q, args = q+` WHERE control_plane_url = ?`, append(args, controlPlaneURL)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY attachment_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ShareLink{}
	for rows.Next() {
		var l ShareLink
		if err := rows.Scan(&l.ControlPlaneURL, &l.AttachmentID, &l.ShareID, &l.URL, &l.Access, &l.PublishedFingerprint); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ---- stats and verification

// Stats summarises the store.
type Stats struct {
	Memories    int   `json:"memories"`
	InTrash     int   `json:"inTrash"`
	Attachments int   `json:"attachments"`
	Versions    int   `json:"versions"`
	Bytes       int64 `json:"bytes"`
}

// Stats counts what the store holds. Bytes is the size of the current files.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM memories WHERE deleted_at IS NULL),
		(SELECT COUNT(*) FROM memories WHERE deleted_at IS NOT NULL),
		(SELECT COUNT(*) FROM attachments a JOIN memories m ON m.id = a.memory_id WHERE m.deleted_at IS NULL AND a.sha256 <> ''),
		(SELECT COUNT(*) FROM attachment_versions),
		(SELECT COALESCE(SUM(a.size), 0) FROM attachments a JOIN memories m ON m.id = a.memory_id WHERE m.deleted_at IS NULL)`).
		Scan(&st.Memories, &st.InTrash, &st.Attachments, &st.Versions, &st.Bytes)
	return st, err
}

// VerifyReport is the result of re-hashing the store.
type VerifyReport struct {
	Versions     int      `json:"versions"`
	CurrentFiles int      `json:"currentFiles"`
	Problems     []string `json:"problems"`
}

// Verify re-reads every stored version and every current file and compares
// their hashes with the catalog. It changes nothing.
func (s *Store) Verify(ctx context.Context) (VerifyReport, error) {
	report := VerifyReport{Problems: []string{}}
	sums, err := collect(ctx, s.db, scanString, `SELECT DISTINCT sha256 FROM attachment_versions ORDER BY sha256`)
	if err != nil {
		return report, err
	}
	for _, sum := range sums {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		report.Versions++
		got, err := hashFile(s.blobPath(sum))
		switch {
		case err != nil:
			report.Problems = append(report.Problems, fmt.Sprintf("version %s cannot be read: %v", sum, err))
		case got != sum:
			report.Problems = append(report.Problems, fmt.Sprintf("version %s has content with hash %s", sum, got))
		}
	}
	memories, err := s.List(ctx, ListFilter{})
	if err != nil {
		return report, err
	}
	for _, m := range memories {
		for _, a := range m.Attachments {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			if a.SHA256 == "" {
				continue // tracked, content not recorded yet: nothing to compare against
			}
			report.CurrentFiles++
			file := filepath.Join(s.memoryDir(m), filepath.FromSlash(a.RelPath))
			got, err := hashFile(file)
			switch {
			case err != nil:
				report.Problems = append(report.Problems, fmt.Sprintf("%s cannot be read: %v", file, err))
			case got != a.SHA256:
				report.Problems = append(report.Problems, fmt.Sprintf("%s was changed outside the app (hash %s, recorded %s)", file, got, a.SHA256))
			}
		}
	}
	return report, nil
}

// ---- export

// ExportManifest lists what an export holds, with hashes, so a copy can be checked.
type ExportManifest struct {
	StoreID    string           `json:"storeId"`
	ExportedAt time.Time        `json:"exportedAt"`
	Memories   []ExportedMemory `json:"memories"`
}

// ExportedMemory is one memory in an export.
type ExportedMemory struct {
	Memory
	Folder   string               `json:"folder"`
	Versions map[string][]Version `json:"versions"`
}

// Export writes the named memories (all of them when ids is empty) to w as a
// zip: each memory's current files under its own folder, every earlier version
// under versions/, and manifest.json with their hashes. Bytes are copied as
// stored, never re-encoded.
func (s *Store) Export(ctx context.Context, ids []string, w io.Writer) (ExportManifest, error) {
	manifest := ExportManifest{StoreID: s.ID(), ExportedAt: s.now(), Memories: []ExportedMemory{}}
	var memories []Memory
	if len(ids) == 0 {
		all, err := s.List(ctx, ListFilter{})
		if err != nil {
			return manifest, err
		}
		memories = all
	}
	for _, id := range ids {
		m, err := s.Memory(ctx, id)
		if err != nil {
			return manifest, err
		}
		memories = append(memories, m)
	}
	sort.Slice(memories, func(i, j int) bool { return memories[i].ID < memories[j].ID })
	zw := zip.NewWriter(w)
	written := map[string]bool{}
	add := func(name, file string, modTime time.Time) error {
		if written[name] {
			return nil
		}
		written[name] = true
		src, err := os.Open(file)
		if err != nil {
			return err
		}
		defer func() { _ = src.Close() }()
		// Store, not deflate: an export is a lossless copy, and most large files are already compressed.
		entry, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: modTime})
		if err != nil {
			return err
		}
		_, err = io.Copy(entry, src)
		return err
	}
	for _, m := range memories {
		folder := exportFolderName(m)
		em := ExportedMemory{Memory: m, Folder: folder, Versions: map[string][]Version{}}
		for _, a := range m.Attachments {
			if err := ctx.Err(); err != nil {
				return manifest, err
			}
			// The stored version, not the named file: an edit made outside the app that
			// has not been scanned yet must not make the export disagree with its manifest.
			source := s.blobPath(a.SHA256)
			if a.SHA256 == "" {
				// Tracked but never recorded as a version (too large to version): the named file is the only copy.
				source = filepath.Join(s.memoryDir(m), filepath.FromSlash(a.RelPath))
			}
			if err := add(folder+"/"+a.RelPath, source, a.ModTime); err != nil {
				return manifest, fmt.Errorf("export %s: %w", a.RelPath, err)
			}
			versions, err := s.Versions(ctx, a.ID)
			if err != nil {
				return manifest, err
			}
			em.Versions[a.ID] = versions
			for _, v := range versions {
				if err := add("versions/"+v.SHA256[:2]+"/"+v.SHA256, s.blobPath(v.SHA256), v.ModTime); err != nil {
					return manifest, fmt.Errorf("export version %d of %s: %w", v.Version, a.RelPath, err)
				}
			}
		}
		manifest.Memories = append(manifest.Memories, em)
	}
	entry, err := zw.Create("manifest.json")
	if err != nil {
		return manifest, err
	}
	enc := json.NewEncoder(entry)
	enc.SetIndent("", "  ")
	if err := enc.Encode(manifest); err != nil {
		return manifest, err
	}
	return manifest, zw.Close()
}

func exportFolderName(m Memory) string {
	title := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || r < 0x20 {
			return '_'
		}
		return r
	}, m.Title)
	title = strings.TrimRight(strings.TrimSpace(title), ". ")
	if len(title) > 60 {
		title = strings.TrimRight(title[:60], ". ")
	}
	if title == "" {
		title = "memory"
	}
	return title + " (" + m.ID + ")"
}

// ---- move

// Move copies the whole store to a new folder, re-reads every file there and
// compares its hash with the original, and only then points this user at the
// copy. The old folder is left exactly as it was, for the user to delete.
//
// The store must be closed by the caller afterwards and reopened; the returned
// status describes the new location.
func (s *Store) Move(ctx context.Context, pointer PointerStore, newPath string, reserved []Reserved) (Status, error) {
	if err := s.writable(); err != nil {
		return Status{}, err
	}
	if err := ValidateHome(newPath, reserved); err != nil {
		return Status{}, err
	}
	target, _ := CleanHome(newPath)
	if from, to := physicalPath(s.home), physicalPath(target); samePath(to, from) || within(to, from) || within(from, to) {
		return Status{}, fmt.Errorf("%w: the new folder must be separate from the current one", ErrReservedLocation)
	}
	if entries, err := os.ReadDir(target); err == nil && len(entries) > 0 {
		return Status{}, fmt.Errorf("%s is not empty; choose an empty or new folder", target)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Status{}, err
	}
	if err := s.beginWrite(); err != nil {
		return Status{}, err
	}
	defer s.mu.Unlock()

	// The copy is built in a folder this move creates beside the target. The
	// target is not touched until the copy is complete and verified, and then
	// only by creating: nothing at the target is ever deleted or replaced to make
	// room. On failure this move removes its own folder and the entries it
	// created, and nothing else, so whatever another program or the user puts
	// there in the meantime is never this move's to delete.
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return Status{}, err
	}
	staging, err := os.MkdirTemp(filepath.Dir(target), filepath.Base(target)+".moving-*")
	if err != nil {
		return Status{}, err
	}
	moved := false
	var published []string // entries this move created in the target
	madeTarget := false
	defer func() {
		if moved {
			return
		}
		for _, entry := range published {
			_ = os.RemoveAll(entry)
		}
		if madeTarget {
			_ = os.Remove(target) // only if nothing else is in it
		}
		_ = os.RemoveAll(staging)
	}()
	beforeMoveCopy()

	// Fold the write-ahead log into the catalog file so the copy is one consistent file.
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return Status{}, fmt.Errorf("prepare catalog for move: %w", err)
	}
	type copied struct{ rel, sum string }
	var files []copied
	err = filepath.WalkDir(s.home, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(s.home, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		top := strings.Split(filepath.ToSlash(rel), "/")[0]
		// The lock belongs to this process and folder. The engine's database cannot be
		// copied while it runs; the index is rebuilt from the library at the new place.
		if rel == "datadir.lock" || top == engineDir || (top == versionsDir && strings.HasPrefix(filepath.ToSlash(rel), versionsDir+"/"+incomingDir+"/")) {
			if d.IsDir() && top == engineDir {
				return filepath.SkipDir
			}
			return nil
		}
		if rel == MarkerName {
			return nil // written last, below
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(staging, rel), 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		sum, err := copyVerified(p, filepath.Join(staging, rel))
		if err != nil {
			return fmt.Errorf("copy %s: %w", rel, err)
		}
		files = append(files, copied{rel: rel, sum: sum})
		return nil
	})
	if err != nil {
		return Status{}, fmt.Errorf("move memories: %w (the original at %s is unchanged)", err, s.home)
	}
	for _, dir := range []string{engineDir, filepath.Join(versionsDir, incomingDir)} {
		if err := os.MkdirAll(filepath.Join(staging, dir), 0o700); err != nil {
			return Status{}, err
		}
	}
	// Second pass: every copied file, read again from the new place.
	for _, f := range files {
		got, err := hashFile(filepath.Join(staging, f.rel))
		if err != nil || got != f.sum {
			return Status{}, fmt.Errorf("%w: %s did not copy correctly (the original at %s is unchanged)", ErrVerify, f.rel, s.home)
		}
	}
	marker, err := os.ReadFile(filepath.Join(s.home, MarkerName))
	if err != nil {
		return Status{}, err
	}
	if err := writeFileAtomic(filepath.Join(staging, MarkerName), marker, 0o600); err != nil {
		return Status{}, err
	}
	_ = os.WriteFile(filepath.Join(staging, readmeName), []byte(readmeText(target)), 0o600)

	// The search index is not copied, so the copy must not claim one. This is
	// part of the copy, done before anything points at it: a process that ended
	// right after the switch must not find a folder that says it has an index.
	if err := resetIndexIn(ctx, staging); err != nil {
		return Status{}, fmt.Errorf("prepare the copied catalog: %w (the original at %s is unchanged)", err, s.home)
	}

	// Publish. The target must be a real, empty folder: one this move makes, or
	// the empty one the user chose. A file or a link that appeared at the target
	// itself is not a folder, and is left exactly as it is.
	switch err := os.Mkdir(target, 0o700); {
	case err == nil:
		madeTarget = true
	case !errors.Is(err, fs.ErrExist):
		return Status{}, err
	}
	if info, err := os.Lstat(target); err != nil {
		return Status{}, err
	} else if !info.IsDir() {
		return Status{}, fmt.Errorf("%s is not a folder; nothing was moved and the original at %s is unchanged", target, s.home)
	}
	if entries, err := os.ReadDir(target); err != nil {
		return Status{}, err
	} else if len(entries) > 0 {
		return Status{}, fmt.Errorf("%s is no longer empty; nothing was moved and the original at %s is unchanged", target, s.home)
	}
	entries, err := os.ReadDir(staging)
	if err != nil {
		return Status{}, err
	}
	// Folders first, the marker last: the target is not a store until every part of it is there.
	var folders, others []string
	for _, entry := range entries {
		switch {
		case entry.Name() == MarkerName:
		case entry.IsDir():
			folders = append(folders, entry.Name())
		default:
			others = append(others, entry.Name())
		}
	}
	for _, name := range append(append(folders, others...), MarkerName) {
		if err := publishEntry(filepath.Join(staging, name), filepath.Join(target, name)); err != nil {
			return Status{}, fmt.Errorf("put %s in place at %s: %w (the original at %s is unchanged)", name, target, err, s.home)
		}
		published = append(published, filepath.Join(target, name))
	}
	_ = os.RemoveAll(staging)
	moved = true // from here the copy is the user's folder, never removed by this code
	if err := pointer.Write(Pointer{HomePath: target, StoreID: s.marker.StoreID}); err != nil {
		return Status{}, fmt.Errorf("the copy at %s is complete, but it could not be made the Memories folder: %w (the original at %s is still in use)", target, err, s.home)
	}
	// This folder is the old one now. Writers that waited behind the move are
	// refused instead of committing into it after it was copied.
	s.closed.Store(true)
	return Inspect(pointer), nil
}

// publishEntry puts one finished entry of a move at its place in the target
// without replacing anything. A folder is renamed in: no platform lets a folder
// rename replace a file or a folder that has anything in it. A file is created
// exclusively and copied, because a file rename does replace.
func publishEntry(from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("%s already exists", to)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if info.IsDir() {
		return os.Rename(from, to)
	}
	_, err = copyVerified(from, to) // creates with O_EXCL
	return err
}

// resetIndexIn marks the catalog of a store folder as having no search index,
// and queues every file for indexing again.
func resetIndexIn(ctx context.Context, home string) error {
	db, err := openCatalog(ctx, home, false)
	if err != nil {
		return err
	}
	for _, statement := range []string{
		`DELETE FROM index_state`,
		`INSERT INTO store_meta (key, value) VALUES ('engine_initialized', 'false') ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		// Leave one file behind: the folder is renamed into place next.
		`PRAGMA wal_checkpoint(TRUNCATE)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			_ = db.Close()
			return err
		}
	}
	return db.Close()
}

// beforeMoveCopy runs after a move has made its staging folder and before it
// copies. Tests use it to act while a move is in progress.
var beforeMoveCopy = func() {}

// copyVerified copies src to dst and returns the hash of the bytes read.
func copyVerified(src, dst string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return "", err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	h := newHash()
	_, err = io.Copy(io.MultiWriter(h, out), in)
	if err == nil {
		err = out.Sync()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return hashSum(h), nil
}
