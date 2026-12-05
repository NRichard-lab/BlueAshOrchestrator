package controllers_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	memoriessvc "github.com/aoagents/agent-orchestrator/backend/internal/service/memories"
)

// memoriesAPI is the Memories routes over a throwaway user: pointer, app data
// directory and homes all live under the test's temp dir.
type memoriesAPI struct {
	t    *testing.T
	root string
	data string
	srv  *httptest.Server
	lan  *httptest.Server
}

func newMemoriesAPI(t *testing.T) *memoriesAPI {
	t.Helper()
	root := t.TempDir()
	data := filepath.Join(root, "install", "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	svc := memoriessvc.New(memoriessvc.Config{
		Pointer:     memories.FilePointer{Path: filepath.Join(root, "pointer.json")},
		Reserved:    []memories.Reserved{{What: "the app data folder", Path: data}, {What: "the install folder", Path: filepath.Join(root, "install")}},
		DataDir:     data,
		RuntimeRoot: filepath.Join(root, "runtime"),
	})
	t.Cleanup(func() { svc.Close(context.Background()) })
	router := chi.NewRouter()
	(&controllers.MemoriesController{Svc: svc}).Register(router)
	api := &memoriesAPI{t: t, root: root, data: data, srv: httptest.NewServer(router)}
	// The same routes as a paired phone reaches them.
	api.lan = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, r.WithContext(requestscope.WithLAN(r.Context())))
	}))
	t.Cleanup(api.srv.Close)
	t.Cleanup(api.lan.Close)
	return api
}

func (a *memoriesAPI) do(method, path string, body any, headers ...string) (int, []byte) {
	a.t.Helper()
	return a.doAt(a.srv.URL, method, path, body, headers...)
}

func (a *memoriesAPI) doAt(base, method, path string, body any, headers ...string) (int, []byte) {
	a.t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(b)
	default:
		data, _ := json.Marshal(b)
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		a.t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func (a *memoriesAPI) json(method, path string, body any, want int, out any) {
	a.t.Helper()
	status, data := a.do(method, path, body)
	if status != want {
		a.t.Fatalf("%s %s = %d, want %d: %s", method, path, status, want, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			a.t.Fatalf("%s %s: %v in %s", method, path, err, data)
		}
	}
}

func memoriesErrorCode(data []byte) string {
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(data, &env)
	if env.Error.Code != "" {
		return env.Error.Code
	}
	return env.Code
}

func TestMemoriesAreUnavailableUntilAFolderIsChosen(t *testing.T) {
	api := newMemoriesAPI(t)
	var status memoriessvc.Status
	api.json(http.MethodGet, "/memories/store", nil, http.StatusOK, &status)
	if status.State != memories.StateUnconfigured || status.DefaultHome == "" || status.HomePath != "" {
		t.Fatalf("status = %+v", status)
	}
	for _, call := range [][2]string{{http.MethodGet, "/memories"}, {http.MethodPost, "/memories/search"}, {http.MethodPost, "/memories/import"}} {
		code, body := api.do(call[0], call[1], map[string]string{"query": "x"})
		if code != http.StatusServiceUnavailable || memoriesErrorCode(body) != "MEMORIES_UNAVAILABLE" {
			t.Errorf("%s %s = %d %s, want 503 MEMORIES_UNAVAILABLE", call[0], call[1], code, body)
		}
	}
	// An agent write while unavailable is refused and lands nowhere.
	source := filepath.Join(api.root, "deliverable.md")
	_ = os.WriteFile(source, []byte("x"), 0o600)
	code, body := api.do(http.MethodPost, "/memories", map[string]any{"scopeKind": "project", "scopeId": "p", "title": "t", "paths": []string{source}})
	if code != http.StatusServiceUnavailable || memoriesErrorCode(body) != "MEMORIES_UNAVAILABLE" {
		t.Fatalf("create while unavailable = %d %s", code, body)
	}
	entries, _ := os.ReadDir(api.root)
	for _, e := range entries {
		if e.Name() != "install" && e.Name() != "deliverable.md" {
			t.Fatalf("an unavailable store created %s", e.Name())
		}
	}
}

func TestMemoriesStoreLocationRules(t *testing.T) {
	api := newMemoriesAPI(t)
	for _, bad := range []string{filepath.Join(api.data, "memories"), filepath.Join(api.root, "install"), "relative"} {
		code, body := api.do(http.MethodPost, "/memories/store/create", map[string]string{"path": bad})
		if code != http.StatusBadRequest {
			t.Errorf("create at %s = %d %s, want 400", bad, code, body)
		}
	}
	home := filepath.Join(api.root, "My Memories")
	var status memoriessvc.Status
	api.json(http.MethodPost, "/memories/store/create", map[string]string{"path": home}, http.StatusOK, &status)
	if status.State != memories.StateReady || status.HomePath != home || status.StoreID == "" || status.Stats == nil {
		t.Fatalf("status after create = %+v", status)
	}
	// Locating a folder that is not a store is refused and leaves the pointer alone.
	empty := filepath.Join(api.root, "Empty")
	_ = os.MkdirAll(empty, 0o700)
	if code, body := api.do(http.MethodPost, "/memories/store/locate", map[string]string{"path": empty}); code != http.StatusBadRequest {
		t.Fatalf("locate an empty folder = %d %s", code, body)
	}
	api.json(http.MethodGet, "/memories/store", nil, http.StatusOK, &status)
	if status.State != memories.StateReady || status.HomePath != home {
		t.Fatalf("status after refused locate = %+v", status)
	}

	// The app does not move a store. A user who wants it elsewhere moves the
	// folder and uses locate; there is no route that copies or relocates it.
	api.json(http.MethodPost, "/memories/store/move", map[string]string{"path": filepath.Join(api.root, "Moved")}, http.StatusNotFound, nil)
	api.json(http.MethodGet, "/memories/store", nil, http.StatusOK, &status)
	if status.State != memories.StateReady || status.HomePath != home {
		t.Fatalf("status after a refused move = %+v", status)
	}
	if _, err := os.Stat(filepath.Join(api.root, "Moved")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("something was created at the move target: %v", err)
	}
}

func TestMemoriesFilesVersionsSearchTrashAndExport(t *testing.T) {
	api := newMemoriesAPI(t)
	api.json(http.MethodPost, "/memories/store/create", map[string]string{"path": filepath.Join(api.root, "Memories")}, http.StatusOK, nil)

	work := filepath.Join(api.root, "outbox", "site")
	_ = os.MkdirAll(filepath.Join(work, "assets"), 0o700)
	_ = os.WriteFile(filepath.Join(work, "index.html"), []byte(`<!doctype html><link rel="stylesheet" href="assets/site.css"><p>report</p>`), 0o600)
	_ = os.WriteFile(filepath.Join(work, "assets", "site.css"), []byte("p{color:teal}"), 0o600)
	notes := filepath.Join(api.root, "outbox", "notes.md")
	_ = os.WriteFile(notes, []byte("# Findings\nThe uninstaller keeps user data.\n"), 0o600)

	var m memories.Memory
	api.json(http.MethodPost, "/memories", map[string]any{"scopeKind": "project", "scopeId": "demo", "title": "Site review", "origin": "agent", "sessionId": "sess-9",
		"harness": "claude-code", "paths": []string{work, notes}}, http.StatusCreated, &m)
	if len(m.Attachments) != 3 || m.OriginSessionID != "sess-9" {
		t.Fatalf("created memory = %+v", m)
	}
	byPath := map[string]memories.Attachment{}
	for _, a := range m.Attachments {
		byPath[a.RelPath] = a
	}
	note, page := byPath["notes.md"], byPath["site/index.html"]

	// Per-session view, and the memory's files by path so a stored page's own links resolve.
	var listed struct {
		Memories []memories.Memory `json:"memories"`
	}
	api.json(http.MethodGet, "/memories?sessionId=sess-9", nil, http.StatusOK, &listed)
	if len(listed.Memories) != 1 {
		t.Fatalf("session view lists %d memories", len(listed.Memories))
	}
	code, css := api.do(http.MethodGet, "/memories/"+m.ID+"/files/site/assets/site.css", nil)
	if code != http.StatusOK || string(css) != "p{color:teal}" {
		t.Fatalf("file by path = %d %q", code, css)
	}
	resp, err := http.Get(api.srv.URL + "/memories/attachments/" + page.ID + "/content")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox") || resp.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("stored HTML is served with CSP %q, type %q", csp, resp.Header.Get("Content-Type"))
	}
	// Range requests work, for media.
	code, part := api.do(http.MethodGet, "/memories/attachments/"+note.ID+"/content", nil, "Range", "bytes=2-9")
	if code != http.StatusPartialContent || string(part) != "Findings" {
		t.Fatalf("range request = %d %q", code, part)
	}

	// Edit with a conflict check.
	if code, _ := api.do(http.MethodPut, "/memories/attachments/"+note.ID+"/content", "no precondition"); code != http.StatusPreconditionRequired {
		t.Fatalf("edit without If-Match = %d", code)
	}
	if code, body := api.do(http.MethodPut, "/memories/attachments/"+note.ID+"/content", "stale", "If-Match", `"0000"`); code != http.StatusConflict || memoriesErrorCode(body) != "MEMORY_CHANGED" {
		t.Fatalf("stale edit = %d %s", code, body)
	}
	if code, body := api.do(http.MethodPut, "/memories/attachments/"+note.ID+"/content", "# Findings\nEdited.\n", "If-Match", `"`+note.SHA256+`"`); code != http.StatusOK {
		t.Fatalf("edit = %d %s", code, body)
	}
	var history struct {
		Versions []memories.Version `json:"versions"`
	}
	api.json(http.MethodGet, "/memories/attachments/"+note.ID+"/versions", nil, http.StatusOK, &history)
	if len(history.Versions) != 2 || history.Versions[0].Source != memories.SourceUser || history.Versions[1].Source != memories.SourceAgent {
		t.Fatalf("history = %+v", history.Versions)
	}
	code, old := api.do(http.MethodGet, "/memories/attachments/"+note.ID+"/content?version=1", nil)
	if code != http.StatusOK || !strings.Contains(string(old), "keeps user data") {
		t.Fatalf("version 1 = %d %q", code, old)
	}
	var restored memories.Attachment
	api.json(http.MethodPost, "/memories/attachments/"+note.ID+"/restore", map[string]int{"version": 1}, http.StatusOK, &restored)
	if restored.SHA256 != note.SHA256 || restored.VersionCount != 3 {
		t.Fatalf("restore = %+v", restored)
	}

	// Keyword search works with no engine installed.
	var found memoriessvc.SearchResult
	api.json(http.MethodPost, "/memories/search", map[string]string{"query": "uninstaller"}, http.StatusOK, &found)
	if len(found.Keyword) != 1 || found.Keyword[0].AttachmentID != note.ID || found.SemanticAvailable {
		t.Fatalf("search = %+v", found)
	}

	// Export to a file, never over an existing one.
	dest := filepath.Join(api.root, "export.zip")
	api.json(http.MethodPost, "/memories/export", map[string]any{"destination": dest}, http.StatusOK, nil)
	zr, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	zr.Close()
	if !names["manifest.json"] || !names["Site review ("+m.ID+")/site/assets/site.css"] {
		t.Fatalf("export holds %v", names)
	}
	if code, _ := api.do(http.MethodPost, "/memories/export", map[string]any{"destination": dest}); code == http.StatusOK {
		t.Fatal("an export overwrote an existing file")
	}

	// Delete goes to the trash; emptying it needs an explicit confirmation.
	if code, _ := api.do(http.MethodDelete, "/memories/"+m.ID, nil); code != http.StatusNoContent {
		t.Fatalf("delete = %d", code)
	}
	api.json(http.MethodGet, "/memories", nil, http.StatusOK, &listed)
	if len(listed.Memories) != 0 {
		t.Fatal("a deleted memory is still listed")
	}
	api.json(http.MethodGet, "/memories?trash=true", nil, http.StatusOK, &listed)
	if len(listed.Memories) != 1 {
		t.Fatal("a deleted memory is not in the trash")
	}
	if code, body := api.do(http.MethodPost, "/memories/trash/empty", map[string]bool{}); code != http.StatusBadRequest || memoriesErrorCode(body) != "CONFIRMATION_REQUIRED" {
		t.Fatalf("empty trash without confirmation = %d %s", code, body)
	}
	api.json(http.MethodPost, "/memories/"+m.ID+"/restore", nil, http.StatusOK, &m)
	if len(m.Attachments) != 3 {
		t.Fatalf("memory taken out of the trash = %+v", m)
	}
}

func TestMemoriesHostRoutesAreNotReachableFromThePhone(t *testing.T) {
	api := newMemoriesAPI(t)
	home := filepath.Join(api.root, "Memories")
	api.json(http.MethodPost, "/memories/store/create", map[string]string{"path": home}, http.StatusOK, nil)

	for _, call := range [][2]string{
		{http.MethodPost, "/memories/store/create"}, {http.MethodPost, "/memories/store/locate"},
		{http.MethodPost, "/memories/import"}, {http.MethodPost, "/memories/export"}, {http.MethodPost, "/memories/trash/empty"},
		{http.MethodPost, "/memories"}, {http.MethodPost, "/memories/engine/setup"}, {http.MethodPost, "/memories/engine/rebuild"},
	} {
		code, body := api.doAt(api.lan.URL, call[0], call[1], map[string]any{"path": filepath.Join(api.root, "Elsewhere"), "confirm": true})
		if code != http.StatusNotFound {
			t.Errorf("phone %s %s = %d %s, want 404", call[0], call[1], code, body)
		}
	}
	// The phone may read, but is not told where the store is on this machine.
	code, body := api.doAt(api.lan.URL, http.MethodGet, "/memories/store", nil)
	if code != http.StatusOK || strings.Contains(string(body), filepath.Base(api.root)) {
		t.Fatalf("phone status = %d %s", code, body)
	}
	if code, _ := api.doAt(api.lan.URL, http.MethodGet, "/memories", nil); code != http.StatusOK {
		t.Fatalf("phone list = %d", code)
	}
}
