package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// memoryDaemon records what the CLI sends and answers with canned bodies.
type memoryDaemon struct {
	t       *testing.T
	calls   []string
	bodies  map[string]map[string]any
	replies map[string]any
	status  map[string]int
}

func newMemoryDaemon(t *testing.T) *memoryDaemon {
	t.Helper()
	d := &memoryDaemon{t: t, bodies: map[string]map[string]any{}, replies: map[string]any{}, status: map[string]int{}}
	cfg := setConfigEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/") {
			return // the CLI's own usage ping, not a Memories call
		}
		key := r.Method + " " + r.URL.RequestURI()
		d.calls = append(d.calls, key)
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		d.bodies[key] = body
		w.Header().Set("Content-Type", "application/json")
		if code, ok := d.status[key]; ok {
			w.WriteHeader(code)
		}
		_ = json.NewEncoder(w).Encode(d.replies[key])
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	return d
}

func (d *memoryDaemon) run(args ...string) (string, error) {
	d.t.Helper()
	stdout, _, err := executeCLI(d.t, Deps{ProcessAlive: func(int) bool { return true }}, args...)
	return stdout, err
}

func TestMemoryAddCreatesAProjectMemoryFromAbsolutePaths(t *testing.T) {
	d := newMemoryDaemon(t)
	t.Setenv("AO_SESSION_ID", "worker-1")
	t.Setenv("AO_PROJECT_ID", "proj-9")
	dir := t.TempDir()
	file := filepath.Join(dir, "report.html")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.replies["POST /api/v1/memories"] = memoryDTO{ID: "mem-1", Title: "Q3 report", Attachments: []memoryAttachment{{RelPath: "report.html"}}}

	stdout, err := d.run("memory", "add", file, "--title", "Q3 report", "--note", "why it matters")
	if err != nil {
		t.Fatal(err)
	}
	body := d.bodies["POST /api/v1/memories"]
	if body["scopeKind"] != "project" || body["scopeId"] != "proj-9" || body["sessionId"] != "worker-1" || body["origin"] != "agent" || body["title"] != "Q3 report" || body["note"] != "why it matters" {
		t.Fatalf("request = %v", body)
	}
	paths, _ := body["paths"].([]any)
	if len(paths) != 1 || paths[0] != file {
		t.Fatalf("paths = %v, want the absolute path %s", paths, file)
	}
	for _, want := range []string{`Saved memory "Q3 report" (mem-1) with 1 file(s): report.html.`, "These are copies.", "--into mem-1"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout %q lacks %q", stdout, want)
		}
	}
}

func TestMemoryAddOutsideAProjectIsTheUsersOwn(t *testing.T) {
	d := newMemoryDaemon(t)
	t.Setenv("AO_SESSION_ID", "")
	t.Setenv("AO_PROJECT_ID", "")
	file := filepath.Join(t.TempDir(), "a.md")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	d.replies["POST /api/v1/memories"] = memoryDTO{ID: "mem-2", Title: "a.md"}
	if _, err := d.run("memory", "add", file); err != nil {
		t.Fatal(err)
	}
	if body := d.bodies["POST /api/v1/memories"]; body["scopeKind"] != "user" || body["scopeId"] != "me" || body["origin"] != "user" {
		t.Fatalf("request = %v", body)
	}
}

func TestMemoryAddIntoAnExistingMemory(t *testing.T) {
	d := newMemoryDaemon(t)
	file := filepath.Join(t.TempDir(), "a.md")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	d.replies["POST /api/v1/memories/mem-1/files"] = memoryDTO{ID: "mem-1", Title: "T", Attachments: []memoryAttachment{{RelPath: "a.md"}}}
	if _, err := d.run("memory", "add", file, "--into", "mem-1"); err != nil {
		t.Fatal(err)
	}
	if len(d.calls) != 1 || d.calls[0] != "POST /api/v1/memories/mem-1/files" {
		t.Fatalf("calls = %v", d.calls)
	}
	if _, err := d.run("memory", "add", file, "--into", "mem-1", "--title", "x"); err == nil || ExitCode(err) != 2 {
		t.Fatalf("--title with --into: err=%v exit=%d", err, ExitCode(err))
	}
}

func TestMemoryAddValidation(t *testing.T) {
	d := newMemoryDaemon(t)
	for name, args := range map[string][]string{
		"no paths":     {"memory", "add"},
		"missing file": {"memory", "add", filepath.Join(t.TempDir(), "absent.md")},
		"empty path":   {"memory", "add", " "},
	} {
		if _, err := d.run(args...); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if len(d.calls) != 0 {
		t.Fatalf("invalid input reached the daemon: %v", d.calls)
	}
}

func TestMemoryCommandsSurfaceUnavailableStore(t *testing.T) {
	d := newMemoryDaemon(t)
	d.status["GET /api/v1/memories?"] = http.StatusServiceUnavailable
	d.replies["GET /api/v1/memories?"] = map[string]any{"error": "unavailable", "code": "MEMORIES_UNAVAILABLE", "message": "memories are unavailable: No Memories folder has been chosen yet.", "requestId": "req-1"}
	_, err := d.run("memory", "ls")
	if err == nil || ExitCode(err) != 1 || !strings.Contains(err.Error(), "No Memories folder has been chosen yet") {
		t.Fatalf("err = %v (exit %d)", err, ExitCode(err))
	}
}

func TestMemoryStoreStatusShowsTheExactFolder(t *testing.T) {
	d := newMemoryDaemon(t)
	d.replies["GET /api/v1/memories/store"] = map[string]any{
		"state": "ready", "homePath": `C:\Users\me\AppData\Local\BlueAshAI\Memories`, "storeId": "store-1",
		"pointerLocation": `HKEY_CURRENT_USER\Software\BlueAshAI\Memories`,
		"stats":           map[string]any{"memories": 3, "attachments": 7, "versions": 9, "bytes": 1234, "inTrash": 1},
		"engine":          map[string]any{"state": "not_installed", "version": "1.3.1"}, "legacyArtifactSessions": 2,
	}
	stdout, err := d.run("memory", "store", "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"State: ready", `Folder: C:\Users\me\AppData\Local\BlueAshAI\Memories`, "Store id: store-1", "3 memories, 7 files, 9 versions",
		`Location recorded in: HKEY_CURRENT_USER\Software\BlueAshAI\Memories`, "Search engine: not_installed", "ao memory import"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}

	d.replies["GET /api/v1/memories/store"] = map[string]any{"state": "unconfigured", "defaultHome": `C:\Users\me\AppData\Local\BlueAshAI\Memories`, "reason": "No Memories folder has been chosen yet."}
	stdout, _ = d.run("memory", "store", "status")
	if !strings.Contains(stdout, `ao memory store create "C:\Users\me\AppData\Local\BlueAshAI\Memories"`) {
		t.Errorf("unconfigured status does not say how to create the store:\n%s", stdout)
	}
}

func TestMemoryStoreCreateSendsAnAbsoluteFolder(t *testing.T) {
	d := newMemoryDaemon(t)
	d.replies["POST /api/v1/memories/store/create"] = map[string]any{"state": "ready"}
	if _, err := d.run("memory", "store", "create", "relative-folder"); err != nil {
		t.Fatal(err)
	}
	sent, _ := d.bodies["POST /api/v1/memories/store/create"]["path"].(string)
	if !filepath.IsAbs(sent) || filepath.Base(sent) != "relative-folder" {
		t.Fatalf("path sent = %q", sent)
	}
}

func TestMemoryDestructiveCommandsNeedConfirmation(t *testing.T) {
	d := newMemoryDaemon(t)
	if _, err := d.run("memory", "trash", "empty"); err == nil || ExitCode(err) != 2 {
		t.Fatalf("trash empty without --yes: err=%v exit=%d", err, ExitCode(err))
	}
	if len(d.calls) != 0 {
		t.Fatalf("an unconfirmed empty reached the daemon: %v", d.calls)
	}
	d.replies["POST /api/v1/memories/trash/empty"] = map[string]int{"removed": 2}
	stdout, err := d.run("memory", "trash", "empty", "--yes")
	if err != nil || !strings.Contains(stdout, "Permanently removed 2 memories.") {
		t.Fatalf("stdout = %q, err = %v", stdout, err)
	}
	if d.bodies["POST /api/v1/memories/trash/empty"]["confirm"] != true {
		t.Fatal("confirmation was not sent")
	}
	// rm only moves to the trash and says how to undo it.
	stdout, err = d.run("memory", "rm", "mem-1")
	if err != nil || !strings.Contains(stdout, "ao memory restore mem-1") {
		t.Fatalf("rm: %q, %v", stdout, err)
	}
}

func TestMemoryImportReportsFailuresAndExitsNonZero(t *testing.T) {
	d := newMemoryDaemon(t)
	d.replies["POST /api/v1/memories/import"] = map[string]any{"status": "incomplete", "sessions": 2, "filesImported": 4, "reportPath": "R.json",
		"failures": []map[string]string{{"sessionId": "s1", "path": "a.html", "error": "version 3: hash mismatch"}}}
	stdout, err := d.run("memory", "import")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("incomplete import: err=%v exit=%d", err, ExitCode(err))
	}
	for _, want := range []string{"Import incomplete: 2 session(s), 4 file(s) copied", "not imported: s1 a.html: version 3: hash mismatch", "Report: R.json"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
}

func TestMemorySearchSaysWhenMeaningSearchIsOff(t *testing.T) {
	d := newMemoryDaemon(t)
	d.replies["POST /api/v1/memories/search"] = map[string]any{"semanticAvailable": false,
		"keyword": []map[string]string{{"memoryId": "m1", "title": "Findings", "relPath": "notes.md", "snippet": "the uninstaller keeps data"}}}
	stdout, err := d.run("memory", "search", "uninstaller", "data")
	if err != nil {
		t.Fatal(err)
	}
	if d.bodies["POST /api/v1/memories/search"]["query"] != "uninstaller data" {
		t.Fatalf("query = %v", d.bodies["POST /api/v1/memories/search"])
	}
	for _, want := range []string{"Search by meaning is off", "Findings / notes.md  (memory m1)", "the uninstaller keeps data"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
}
