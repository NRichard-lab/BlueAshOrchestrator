package controllers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	memoriessvc "github.com/aoagents/agent-orchestrator/backend/internal/service/memories"
)

// maxMemoryTextEdit bounds an in-place text edit sent in a request body.
const maxMemoryTextEdit = 16 << 20

// MemoriesController serves the user-owned Memories store. It replaces the
// per-session artifact routes: a memory is not tied to a session's lifetime.
type MemoriesController struct {
	Svc *memoriessvc.Service
}

// Register mounts the Memories routes.
func (c *MemoriesController) Register(r chi.Router) {
	if c == nil || c.Svc == nil {
		return
	}
	r.Get("/memories/store", c.status)
	r.Post("/memories/store/create", c.hostOnly(c.createStore))
	r.Post("/memories/store/locate", c.hostOnly(c.locateStore))
	r.Post("/memories/store/move", c.hostOnly(c.moveStore))
	r.Post("/memories/import", c.hostOnly(c.importArtifacts))
	r.Get("/memories/import/runs", c.importRuns)
	r.Post("/memories/export", c.hostOnly(c.export))
	r.Post("/memories/trash/empty", c.hostOnly(c.emptyTrash))
	r.Post("/memories/search", c.search)
	r.Post("/memories/engine/setup", c.hostOnly(c.engineSetup))
	r.Post("/memories/engine/start", c.hostOnly(c.engineStart))
	r.Post("/memories/engine/stop", c.hostOnly(c.engineStop))
	r.Post("/memories/engine/rebuild", c.hostOnly(c.engineRebuild))
	r.Get("/memories/share-links", c.shareLinks)
	r.Put("/memories/share-links", c.hostOnly(c.putShareLink))
	r.Delete("/memories/share-links", c.hostOnly(c.deleteShareLink))

	r.Get("/memories", c.list)
	r.Post("/memories", c.hostOnly(c.create))
	r.Get("/memories/{memoryId}", c.get)
	r.Patch("/memories/{memoryId}", c.update)
	r.Delete("/memories/{memoryId}", c.remove)
	r.Post("/memories/{memoryId}/restore", c.undelete)
	r.Post("/memories/{memoryId}/files", c.hostOnly(c.addFiles))
	r.Post("/memories/{memoryId}/rescan", c.rescan)
	r.Get("/memories/{memoryId}/files/*", c.file)

	r.Get("/memories/attachments/{attachmentId}/content", c.content)
	r.Put("/memories/attachments/{attachmentId}/content", c.updateContent)
	r.Post("/memories/attachments/{attachmentId}/rename", c.rename)
	r.Get("/memories/attachments/{attachmentId}/versions", c.versions)
	r.Post("/memories/attachments/{attachmentId}/restore", c.restoreVersion)
	r.Get("/memories/legacy/{sessionId}/*", c.legacyFile)
}

// hostOnly refuses a route on the LAN listener. These routes take or reveal
// paths on this machine, or change where data lives; a paired phone reads and
// organises memories but does not do that.
func (c *MemoriesController) hostOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if requestscope.IsLAN(r.Context()) {
			envelope.WriteAPIError(w, r, http.StatusNotFound, "not_found", "NOT_FOUND", "not found", nil)
			return
		}
		next(w, r)
	}
}

func (c *MemoriesController) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, memories.ErrUnavailable):
		envelope.WriteAPIError(w, r, http.StatusServiceUnavailable, "unavailable", "MEMORIES_UNAVAILABLE", err.Error(), nil)
	case errors.Is(err, memories.ErrNotFound), errors.Is(err, os.ErrNotExist):
		envelope.WriteAPIError(w, r, http.StatusNotFound, "not_found", "MEMORY_NOT_FOUND", err.Error(), nil)
	case errors.Is(err, memories.ErrNameTaken):
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "MEMORY_NAME_TAKEN", err.Error(), nil)
	case errors.Is(err, memories.ErrConflict):
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "MEMORY_CHANGED", err.Error(), nil)
	case errors.Is(err, memories.ErrReadOnly):
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "MEMORIES_READ_ONLY", err.Error(), nil)
	case errors.Is(err, memories.ErrReservedLocation):
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "MEMORIES_LOCATION_NOT_ALLOWED", err.Error(), nil)
	case errors.Is(err, memories.ErrVerify):
		envelope.WriteAPIError(w, r, http.StatusUnprocessableEntity, "validation", "MEMORY_VERIFY_FAILED", err.Error(), nil)
	default:
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "MEMORIES_REQUEST_FAILED", err.Error(), nil)
	}
}

func (c *MemoriesController) body(w http.ResponseWriter, r *http.Request, out any) bool {
	if err := decodeJSON(r, out); err != nil && !errors.Is(err, io.EOF) {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_JSON", "request body is not valid JSON", nil)
		return false
	}
	return true
}

// ---- store

func (c *MemoriesController) status(w http.ResponseWriter, r *http.Request) {
	status := c.Svc.Status(r.Context())
	if requestscope.IsLAN(r.Context()) {
		// A phone learns whether memories work, not where they are on this machine.
		status.HomePath, status.DefaultHome, status.PointerLocation, status.Reason = "", "", "", ""
		status.Engine.RuntimeDir, status.Engine.Log = "", ""
	}
	envelope.WriteJSON(w, http.StatusOK, status)
}

type memoriesPathRequest struct {
	Path string `json:"path"`
}

func (c *MemoriesController) storeAction(w http.ResponseWriter, r *http.Request, act func(path string) (memoriessvc.Status, error)) {
	var req memoriesPathRequest
	if !c.body(w, r, &req) {
		return
	}
	status, err := act(req.Path)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, status)
}

func (c *MemoriesController) createStore(w http.ResponseWriter, r *http.Request) {
	c.storeAction(w, r, func(p string) (memoriessvc.Status, error) { return c.Svc.Create(r.Context(), p) })
}

func (c *MemoriesController) locateStore(w http.ResponseWriter, r *http.Request) {
	c.storeAction(w, r, func(p string) (memoriessvc.Status, error) { return c.Svc.Locate(r.Context(), p) })
}

// LongMemoriesRoutes are the routes that copy and hash as much as the whole
// store. They take as long as the store is large, so the REST time limit does
// not apply to them.
var LongMemoriesRoutes = []string{"/api/v1/memories/store/move", "/api/v1/memories/import", "/api/v1/memories/export"}

// longOperation is the context for a move, an import or an export. Once
// started, these run to the end: a client that went away must not leave a store
// half moved or an export half written.
func longOperation(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }

func (c *MemoriesController) moveStore(w http.ResponseWriter, r *http.Request) {
	c.storeAction(w, r, func(p string) (memoriessvc.Status, error) { return c.Svc.Move(longOperation(r), p) })
}

func (c *MemoriesController) importArtifacts(w http.ResponseWriter, r *http.Request) {
	report, err := c.Svc.Import(longOperation(r))
	if err != nil && report.RunID == "" {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, report)
}

func (c *MemoriesController) importRuns(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	runs, err := store.ImportRuns(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (c *MemoriesController) export(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
		// Destination is the zip file to write, chosen by the user in a save dialog.
		Destination string `json:"destination"`
	}
	if !c.body(w, r, &req) {
		return
	}
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	if !filepath.IsAbs(req.Destination) {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_DESTINATION", "destination must be an absolute file path", nil)
		return
	}
	// O_EXCL: an export never writes over a file that is already there.
	f, err := os.OpenFile(req.Destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	manifest, err := store.Export(longOperation(r), req.IDs, f)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(req.Destination)
		c.fail(w, r, err)
		return
	}
	files := 0
	for _, m := range manifest.Memories {
		files += len(m.Attachments)
	}
	envelope.WriteJSON(w, http.StatusOK, map[string]any{"destination": req.Destination, "memories": len(manifest.Memories), "files": files})
}

func (c *MemoriesController) emptyTrash(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if !c.body(w, r, &req) {
		return
	}
	if !req.Confirm {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "CONFIRMATION_REQUIRED", "emptying the trash permanently removes its memories; send confirm: true", nil)
		return
	}
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	n, err := store.EmptyTrash(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	c.Svc.Changed()
	envelope.WriteJSON(w, http.StatusOK, map[string]any{"removed": n})
}

func (c *MemoriesController) search(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string `json:"query"`
		Limit     int    `json:"limit"`
		ScopeKind string `json:"scopeKind"`
		ScopeID   string `json:"scopeId"`
	}
	if !c.body(w, r, &req) {
		return
	}
	var tags []string
	if req.ScopeKind != "" && req.ScopeID != "" {
		tags = append(tags, memories.ScopeTag(req.ScopeKind, req.ScopeID))
	}
	result, err := c.Svc.Search(r.Context(), req.Query, req.Limit, tags...)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, result)
}

func (c *MemoriesController) engineAction(w http.ResponseWriter, r *http.Request, act func() error) {
	if err := act(); err != nil {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusAccepted, c.Svc.Status(r.Context()).Engine)
}

func (c *MemoriesController) engineSetup(w http.ResponseWriter, r *http.Request) {
	c.engineAction(w, r, func() error { return c.Svc.EngineSetup(r.Context()) })
}

func (c *MemoriesController) engineStart(w http.ResponseWriter, r *http.Request) {
	c.engineAction(w, r, func() error { return c.Svc.EngineStart(r.Context()) })
}

func (c *MemoriesController) engineStop(w http.ResponseWriter, r *http.Request) {
	c.engineAction(w, r, func() error { c.Svc.EngineStop(r.Context()); return nil })
}

func (c *MemoriesController) engineRebuild(w http.ResponseWriter, r *http.Request) {
	c.engineAction(w, r, func() error { return c.Svc.EngineRebuild(r.Context()) })
}

// ---- share links

func (c *MemoriesController) shareLinks(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	links, err := store.ShareLinks(r.Context(), r.URL.Query().Get("controlPlaneUrl"))
	if err != nil {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, map[string]any{"links": links})
}

func (c *MemoriesController) putShareLink(w http.ResponseWriter, r *http.Request) {
	var link memories.ShareLink
	if !c.body(w, r, &link) {
		return
	}
	store, err := c.Svc.Store(r.Context())
	if err == nil {
		err = store.PutShareLink(r.Context(), link)
	}
	if err != nil {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, link)
}

func (c *MemoriesController) deleteShareLink(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err == nil {
		err = store.DeleteShareLink(r.Context(), r.URL.Query().Get("controlPlaneUrl"), r.URL.Query().Get("attachmentId"))
	}
	if err != nil {
		c.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- memories

func (c *MemoriesController) list(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	q := r.URL.Query()
	list, err := store.List(r.Context(), memories.ListFilter{ScopeKind: q.Get("scopeKind"), ScopeID: q.Get("scopeId"), SessionID: q.Get("sessionId"), OnlyDeleted: q.Get("trash") == "true"})
	if err != nil {
		c.fail(w, r, err)
		return
	}
	if list == nil {
		list = []memories.Memory{}
	}
	envelope.WriteJSON(w, http.StatusOK, map[string]any{"memories": list})
}

type memoryCreateRequest struct {
	ScopeKind string `json:"scopeKind"`
	ScopeID   string `json:"scopeId"`
	Title     string `json:"title"`
	Note      string `json:"note"`
	Origin    string `json:"origin"`
	SessionID string `json:"sessionId"`
	TurnID    string `json:"turnId"`
	Harness   string `json:"harness"`
	// Paths are files or folders on this machine to copy into the memory.
	Paths []string `json:"paths"`
}

func (c *MemoriesController) create(w http.ResponseWriter, r *http.Request) {
	var req memoryCreateRequest
	if !c.body(w, r, &req) {
		return
	}
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	for _, p := range req.Paths {
		if !filepath.IsAbs(p) {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_PATH", "paths must be absolute: "+p, nil)
			return
		}
		if _, err := os.Stat(p); err != nil {
			c.fail(w, r, err)
			return
		}
	}
	title := strings.TrimSpace(req.Title)
	if title == "" && len(req.Paths) > 0 {
		title = filepath.Base(req.Paths[0])
	}
	m, err := store.CreateMemory(r.Context(), memories.NewMemory{ScopeKind: req.ScopeKind, ScopeID: req.ScopeID, Title: title, Note: req.Note,
		OriginKind: req.Origin, OriginSessionID: req.SessionID, OriginTurnID: req.TurnID, OriginHarness: req.Harness})
	if err != nil {
		c.fail(w, r, err)
		return
	}
	source := memories.SourceUser
	if req.Origin == memories.OriginAgent || req.Origin == memories.OriginRender {
		source = memories.SourceAgent
	}
	for _, p := range req.Paths {
		if _, err := store.AddPath(r.Context(), m.ID, p, source, req.Harness); err != nil {
			c.fail(w, r, err)
			return
		}
	}
	c.Svc.Changed()
	c.writeMemory(w, r, store, m.ID, http.StatusCreated)
}

func (c *MemoriesController) writeMemory(w http.ResponseWriter, r *http.Request, store *memories.Store, id string, status int) {
	m, err := store.Memory(r.Context(), id)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, status, m)
}

func (c *MemoriesController) get(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	c.writeMemory(w, r, store, chi.URLParam(r, "memoryId"), http.StatusOK)
}

func (c *MemoriesController) update(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title  *string `json:"title"`
		Note   *string `json:"note"`
		Pinned *bool   `json:"pinned"`
	}
	if !c.body(w, r, &req) {
		return
	}
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	m, err := store.UpdateMemory(r.Context(), chi.URLParam(r, "memoryId"), req.Title, req.Note, req.Pinned)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, m)
}

// remove moves a memory to the trash. Nothing is destroyed.
func (c *MemoriesController) remove(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err == nil {
		err = store.Delete(r.Context(), chi.URLParam(r, "memoryId"))
	}
	if err != nil {
		c.fail(w, r, err)
		return
	}
	c.Svc.Changed()
	w.WriteHeader(http.StatusNoContent)
}

func (c *MemoriesController) undelete(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	m, err := store.Undelete(r.Context(), chi.URLParam(r, "memoryId"))
	if err != nil {
		c.fail(w, r, err)
		return
	}
	c.Svc.Changed()
	envelope.WriteJSON(w, http.StatusOK, m)
}

func (c *MemoriesController) addFiles(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths   []string `json:"paths"`
		Source  string   `json:"source"`
		Harness string   `json:"harness"`
	}
	if !c.body(w, r, &req) {
		return
	}
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	if len(req.Paths) == 0 {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "PATHS_REQUIRED", "paths is required", nil)
		return
	}
	source := memories.SourceUser
	if req.Source == memories.SourceAgent {
		source = memories.SourceAgent
	}
	id := chi.URLParam(r, "memoryId")
	for _, p := range req.Paths {
		if !filepath.IsAbs(p) {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_PATH", "paths must be absolute: "+p, nil)
			return
		}
		if _, err := store.AddPath(r.Context(), id, p, source, req.Harness); err != nil {
			c.fail(w, r, err)
			return
		}
	}
	c.Svc.Changed()
	c.writeMemory(w, r, store, id, http.StatusOK)
}

func (c *MemoriesController) rescan(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	id := chi.URLParam(r, "memoryId")
	if err := store.Rescan(r.Context(), id); err != nil {
		c.fail(w, r, err)
		return
	}
	c.Svc.Changed()
	c.writeMemory(w, r, store, id, http.StatusOK)
}

// ---- files

// serve writes stored bytes. HTML is served sandboxed, so a stored page can
// run its own scripts but has no origin, cookies or access to the app.
func serveMemoryContent(w http.ResponseWriter, r *http.Request, f io.ReadSeeker, name, contentType string, download bool) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-popups allow-forms")
	w.Header().Set("Cache-Control", "no-store")
	if download {
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+strings.ReplaceAll(url.PathEscape(filepath.Base(name)), "+", "%20"))
	}
	// ServeContent handles Range, so audio and video can seek.
	http.ServeContent(w, r, "", memoryNoModTime, f)
}

func (c *MemoriesController) content(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	id := chi.URLParam(r, "attachmentId")
	download := r.URL.Query().Get("download") == "true"
	if raw := r.URL.Query().Get("version"); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_VERSION", "version must be a number", nil)
			return
		}
		rc, v, err := store.OpenVersion(r.Context(), id, n)
		if err != nil {
			c.fail(w, r, err)
			return
		}
		defer func() { _ = rc.Close() }()
		a, err := store.Attachment(r.Context(), id)
		if err != nil {
			c.fail(w, r, err)
			return
		}
		w.Header().Set("ETag", `"`+v.SHA256+`"`)
		seeker, ok := rc.(io.ReadSeeker)
		if !ok {
			c.fail(w, r, fmt.Errorf("version %d of %s cannot be read from the start", v.Version, a.RelPath))
			return
		}
		serveMemoryContent(w, r, seeker, a.RelPath, v.ContentType, download)
		return
	}
	f, a, err := store.OpenCurrent(r.Context(), id)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("ETag", `"`+a.SHA256+`"`)
	serveMemoryContent(w, r, f, a.RelPath, a.ContentType, download)
}

// file serves a memory's file by its path, so a stored HTML page's relative
// links to its own images, styles and scripts resolve.
func (c *MemoriesController) file(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	m, err := store.Memory(r.Context(), chi.URLParam(r, "memoryId"))
	if err != nil {
		c.fail(w, r, err)
		return
	}
	rel := chi.URLParam(r, "*")
	at := slices.IndexFunc(m.Attachments, func(a memories.Attachment) bool { return a.RelPath == rel })
	if at < 0 {
		c.fail(w, r, memories.ErrNotFound)
		return
	}
	a := m.Attachments[at]
	f, _, err := store.OpenCurrent(r.Context(), a.ID)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	defer func() { _ = f.Close() }()
	serveMemoryContent(w, r, f, a.RelPath, a.ContentType, false)
}

// legacyFile answers a request that still names a session and an artifact
// path, for clients that have not moved to the Memories routes yet.
func (c *MemoriesController) legacyFile(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	a, err := store.LegacyAttachment(r.Context(), chi.URLParam(r, "sessionId"), chi.URLParam(r, "*"))
	if err != nil {
		c.fail(w, r, err)
		return
	}
	f, _, err := store.OpenCurrent(r.Context(), a.ID)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	defer func() { _ = f.Close() }()
	serveMemoryContent(w, r, f, a.RelPath, a.ContentType, false)
}

// updateContent replaces a file's content. If-Match carries the hash the edit
// started from; a file that changed since then is not overwritten.
func (c *MemoriesController) updateContent(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	expect := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
	if expect == "" {
		envelope.WriteAPIError(w, r, http.StatusPreconditionRequired, "validation", "IF_MATCH_REQUIRED", "If-Match with the file's current hash is required", nil)
		return
	}
	a, err := store.UpdateFile(r.Context(), chi.URLParam(r, "attachmentId"), http.MaxBytesReader(w, r.Body, maxMemoryTextEdit), expect, memories.SourceUser, "")
	if err != nil {
		c.fail(w, r, err)
		return
	}
	c.Svc.Changed()
	envelope.WriteJSON(w, http.StatusOK, a)
}

func (c *MemoriesController) rename(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RelPath string `json:"relPath"`
	}
	if !c.body(w, r, &req) {
		return
	}
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	a, err := store.Rename(r.Context(), chi.URLParam(r, "attachmentId"), req.RelPath)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, a)
}

func (c *MemoriesController) versions(w http.ResponseWriter, r *http.Request) {
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	id := chi.URLParam(r, "attachmentId")
	if _, err := store.Attachment(r.Context(), id); err != nil {
		c.fail(w, r, err)
		return
	}
	versions, err := store.Versions(r.Context(), id)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	if versions == nil {
		versions = []memories.Version{}
	}
	envelope.WriteJSON(w, http.StatusOK, map[string]any{"versions": versions})
}

func (c *MemoriesController) restoreVersion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version int `json:"version"`
	}
	if !c.body(w, r, &req) {
		return
	}
	store, err := c.Svc.Store(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	a, err := store.Restore(r.Context(), chi.URLParam(r, "attachmentId"), req.Version)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	c.Svc.Changed()
	envelope.WriteJSON(w, http.StatusOK, a)
}

// memoryNoModTime makes http.ServeContent skip Last-Modified: the ETag is the content hash.
var memoryNoModTime time.Time
