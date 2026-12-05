package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	memoriessvc "github.com/aoagents/agent-orchestrator/backend/internal/service/memories"
)

// memoriesRuntimeDirEnv moves the search engine's rebuildable runtime, for
// tests and isolated test installs.
const memoriesRuntimeDirEnv = "AO_MEMORIES_RUNTIME_DIR"

// startMemories opens the user's Memories store when one is configured and
// ready. It never creates one: an unconfigured or missing store leaves the
// feature off, and the API says why. It always returns a service.
func startMemories(ctx context.Context, cfg config.Config, sessions sessionFolderStore, log *slog.Logger) *memoriessvc.Service {
	pointer, err := memories.DefaultPointerStore()
	if err != nil {
		// The service still exists and reports why memories cannot be used.
		log.Warn("memories unavailable: pointer cannot be read", "err", err)
		pointer = brokenPointer{err: err}
	}
	runtimeRoot := strings.TrimSpace(os.Getenv(memoriesRuntimeDirEnv))
	if runtimeRoot == "" || !filepath.IsAbs(runtimeRoot) {
		if runtimeRoot, err = memories.RuntimeDir(); err != nil {
			log.Warn("memories search engine disabled: no runtime folder", "err", err)
		}
	}
	svc := memoriessvc.New(memoriessvc.Config{
		Pointer:     pointer,
		Reserved:    memoriessvc.DefaultReserved(cfg.DataDir, cfg.StateDir),
		DataDir:     cfg.DataDir,
		RuntimeRoot: runtimeRoot,
		Logger:      log,
		// Before the store is used: it may be somewhere else than when the sessions
		// recorded their folders, because the user moved the folder and pointed the
		// app at it, or located it after a reinstall.
		OnOpened: func(ctx context.Context, store *memories.Store) {
			repairSessionFolders(ctx, store, sessions, log)
		},
		OnReady: func(ctx context.Context, store *memories.Store) {
			moveSessionFilesIntoStore(ctx, store, sessions, cfg.DataDir, log)
		},
		SessionExists: func(ctx context.Context, id domain.SessionID) bool {
			_, ok, err := sessions.GetSession(ctx, id)
			return err != nil || ok // when it cannot be told, do not refuse the write
		},
	})
	svc.Open(ctx)
	return svc
}

// brokenPointer stands in when the per-user pointer cannot be located at all.
// Every read fails, so the store is reported as damaged and nothing is created.
type brokenPointer struct{ err error }

func (p brokenPointer) Read() (memories.Pointer, bool, error) {
	return memories.Pointer{}, false, p.err
}
func (p brokenPointer) Write(memories.Pointer) error { return p.err }
func (p brokenPointer) Location() string             { return "unavailable" }

// sessionFolderStore is what moving session files into the store needs from the
// app database: the sessions, and the one write that changes a session's folder.
type sessionFolderStore interface {
	ListAllSessions(ctx context.Context) ([]domain.SessionRecord, error)
	GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error)
	UpdateSessionArtifactOutput(ctx context.Context, id domain.SessionID, artifactDir string, outputType domain.SessionOutputType) (bool, error)
}

// repairSessionFolders points every session whose recorded folder is its
// folder in another copy of this store at its folder in the store in use.
//
// A session records its folder as a full path. The app never moves a store,
// but the user can: close the app, move or copy the folder, and point the app
// at it with Locate, or reinstall and locate it on another drive. The recorded
// paths then lead to where the store was. If the old folder is still there (a
// copy was made), it even looks valid, with the same store id, while its files
// are no longer the ones in use. The repair runs every time a store is opened.
// A folder that belongs to a different store, or that is not a store's session
// folder at all, is not this function's to change.
func repairSessionFolders(ctx context.Context, store *memories.Store, sessions sessionFolderStore, log *slog.Logger) {
	all, err := sessions.ListAllSessions(ctx)
	if err != nil {
		log.Warn("memories: session folders not checked against the store in use", "err", err)
		return
	}
	repaired := 0
	for _, rec := range all {
		dir := rec.Metadata.ArtifactDir
		want := store.SessionDir(string(rec.ID))
		if dir == "" || sameFolder(dir, want) {
			continue
		}
		// The shape of a store's session folder: <home>/<the same tail>.
		tail, err := filepath.Rel(store.Home(), want)
		if err != nil {
			continue
		}
		clean := filepath.Clean(dir)
		if len(clean) <= len(tail)+1 || !sameFolder(clean[len(clean)-len(tail):], tail) || !os.IsPathSeparator(clean[len(clean)-len(tail)-1]) {
			continue
		}
		otherHome := clean[:len(clean)-len(tail)-1]
		// Another store's folder stays that store's. One whose marker is gone, or
		// that is gone altogether, can only have been this store's earlier home.
		if marker, err := memories.ReadMarker(otherHome); err == nil && marker.StoreID != store.ID() {
			continue
		}
		if _, err := sessions.UpdateSessionArtifactOutput(ctx, rec.ID, want, rec.OutputType); err != nil {
			log.Warn("memories: session not pointed at the store in use", "session", rec.ID, "err", err)
			continue
		}
		repaired++
	}
	if repaired > 0 {
		log.Info("memories: sessions pointed at the store in use", "sessions", repaired, "home", store.Home())
	}
}

// sameFolder compares two paths the way the file system does here.
func sameFolder(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// moveSessionFilesIntoStore brings the files of sessions from before session
// files were memories into the store: a verified, idempotent copy of each old
// per-session folder (files, history, share links), after which the session is
// pointed at its folder in the store. A session whose copy did not complete
// keeps its old folder, read-only, and is tried again at the next start. The old
// folders are left exactly as they are.
//
// Once every session is across, the store records it and later starts do
// nothing here: the old folders stay on disk for good, and reading the app
// database and hashing each of them again at every start would be the cost.
func moveSessionFilesIntoStore(ctx context.Context, store *memories.Store, sessions sessionFolderStore, dataDir string, log *slog.Logger) {
	legacyRoot := filepath.Join(dataDir, "artifacts")
	if entries, err := os.ReadDir(legacyRoot); err != nil || len(entries) == 0 {
		return
	}
	if store.LegacyImportDone(ctx, dataDir) {
		return
	}
	report, err := store.ImportArtifacts(ctx, memories.ImportOptions{DataDir: dataDir, Quiet: true})
	if err != nil {
		log.Warn("memories: earlier session files not moved into the store", "err", err)
		return
	}
	failed := map[string]bool{}
	for _, f := range report.Failures {
		failed[f.SessionID] = true
	}
	all, err := sessions.ListAllSessions(ctx)
	if err != nil {
		log.Warn("memories: sessions not repointed to the store", "err", err)
		return
	}
	repointed, pending := 0, len(report.Failures)
	for _, rec := range all {
		dir := rec.Metadata.ArtifactDir
		rel, relErr := filepath.Rel(legacyRoot, dir)
		if dir == "" || relErr != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) || failed[string(rec.ID)] {
			continue
		}
		if _, err := sessions.UpdateSessionArtifactOutput(ctx, rec.ID, store.SessionDir(string(rec.ID)), rec.OutputType); err != nil {
			log.Warn("memories: session not repointed to the store", "session", rec.ID, "err", err)
			pending++
			continue
		}
		repointed++
	}
	if pending == 0 && report.Status == "complete" {
		if err := store.MarkLegacyImportDone(ctx, dataDir); err != nil {
			log.Warn("memories: could not record that earlier session files are all moved", "err", err)
		}
	}
	if report.FilesImported > 0 || repointed > 0 || len(report.Failures) > 0 {
		log.Info("memories: earlier session files moved into the store", "files", report.FilesImported, "versions", report.VersionsImported,
			"sessions_repointed", repointed, "failures", len(report.Failures), "report", report.ReportPath)
	}
}
