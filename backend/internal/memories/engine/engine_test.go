package engine

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
)

func fakeRuntime(t *testing.T) Runtime {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, executable("hindsight-api"))
	if err := os.WriteFile(exe, []byte("not run by these tests"), 0o700); err != nil {
		t.Fatal(err)
	}
	return Runtime{APIExecutable: exe, Dir: dir, LogDir: filepath.Join(dir, "logs")}
}

func tree(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err == nil && p != dir {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func TestPrecheckRefusesToReplaceAMissingIndex(t *testing.T) {
	home, profile := t.TempDir(), t.TempDir()
	opts := Options{Home: home, Runtime: fakeRuntime(t), UserHome: profile, Initialized: true}

	if err := Precheck(opts); !errors.Is(err, ErrIndexMissing) {
		t.Fatalf("Precheck with a recorded but absent index = %v, want ErrIndexMissing", err)
	}
	if _, err := Start(context.Background(), opts); !errors.Is(err, ErrIndexMissing) {
		t.Fatalf("Start = %v, want ErrIndexMissing", err)
	}
	if got := append(tree(home), tree(profile)...); len(got) != 0 {
		t.Fatalf("a refused start created %v", got)
	}

	// With the database in place the same store may start.
	if err := os.MkdirAll(DataDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(DataDir(home), "PG_VERSION"), []byte("18\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Precheck(opts); err != nil {
		t.Fatalf("Precheck with the index present = %v", err)
	}
	// A store that never had an index may create one.
	opts.Home, opts.Initialized = t.TempDir(), false
	if err := Precheck(opts); err != nil {
		t.Fatalf("Precheck for a first start = %v", err)
	}
}

func TestPrecheckRefusesAStrayInstanceInTheProfile(t *testing.T) {
	home, profile := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(profile, ".pg0", "instances", Instance), 0o700); err != nil {
		t.Fatal(err)
	}
	err := Precheck(Options{Home: home, Runtime: fakeRuntime(t), UserHome: profile})
	if !errors.Is(err, ErrStrayInstance) {
		t.Fatalf("Precheck = %v, want ErrStrayInstance", err)
	}
	// Another product's instance in the same place is none of this store's business.
	other := t.TempDir()
	if err := os.MkdirAll(filepath.Join(other, ".pg0", "instances", "hindsight"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Precheck(Options{Home: home, Runtime: fakeRuntime(t), UserHome: other}); err != nil {
		t.Fatalf("Precheck beside an unrelated instance = %v", err)
	}
}

func TestPrecheckNeedsAnInstalledRuntimeAndAnAbsoluteHome(t *testing.T) {
	home := t.TempDir()
	if err := Precheck(Options{Home: home, UserHome: t.TempDir()}); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("Precheck without a runtime = %v, want ErrNotInstalled", err)
	}
	if _, _, err := Locate(t.TempDir()); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("Locate in an empty folder = %v, want ErrNotInstalled", err)
	}
	if err := Precheck(Options{Home: "relative/home", Runtime: fakeRuntime(t), UserHome: t.TempDir()}); err == nil {
		t.Fatal("a relative home was accepted")
	}
	if err := Precheck(Options{Home: filepath.Join(home, "absent"), Runtime: fakeRuntime(t), UserHome: t.TempDir()}); err == nil {
		t.Fatal("a home that does not exist was accepted")
	}
}

func TestEnvironmentPinsTheDatabaseListenerAndProvider(t *testing.T) {
	t.Setenv("HINDSIGHT_API_HOST", "0.0.0.0")
	t.Setenv("HINDSIGHT_API_LLM_PROVIDER", "openai")
	t.Setenv("HINDSIGHT_API_LLM_API_KEY", "leaked")
	t.Setenv("PG0_HOME", `C:\somewhere\else`)
	home := t.TempDir()
	e := &Engine{opts: Options{Home: home, Runtime: fakeRuntime(t)}, apiKey: "k", pgPort: 5555}
	got := map[string]string{}
	for _, kv := range e.environment(4444) {
		name, value, _ := strings.Cut(kv, "=")
		if _, dup := got[name]; dup && (strings.HasPrefix(name, "HINDSIGHT_") || strings.HasPrefix(name, "PG0_")) {
			t.Errorf("%s is set twice", name)
		}
		got[name] = value
	}
	want := map[string]string{
		"PG0_HOME":                             filepath.Join(home, "hindsight", "pg0"),
		"HINDSIGHT_API_HOST":                   "127.0.0.1",
		"HINDSIGHT_API_PORT":                   "4444",
		"HINDSIGHT_API_DATABASE_URL":           "pg0://blueash-memories:5555",
		"HINDSIGHT_API_LLM_PROVIDER":           "none",
		"HINDSIGHT_API_MCP_ENABLED":            "false",
		"HINDSIGHT_API_TENANT_API_KEY":         "k",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER":    "onnx",
		"HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER": "text",
	}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("%s = %q, want %q", name, got[name], value)
		}
	}
	if _, leaked := got["HINDSIGHT_API_LLM_API_KEY"]; leaked {
		t.Error("an inherited provider key was passed to the engine")
	}
}

// The real engine. Set AO_MEMORIES_ENGINE_VENV to a Python environment that has
// the packages in Requirements; AO_MEMORIES_ENGINE_RUNTIME may name a folder to
// keep PostgreSQL binaries and models between runs.
func TestRealEngineIndexesSearchesAndSurvivesRestart(t *testing.T) {
	venv := os.Getenv("AO_MEMORIES_ENGINE_VENV")
	if venv == "" {
		t.Skip("AO_MEMORIES_ENGINE_VENV is not set; the real Hindsight test was not run")
	}
	runtimeDir := os.Getenv("AO_MEMORIES_ENGINE_RUNTIME")
	if runtimeDir == "" {
		runtimeDir = t.TempDir()
	}
	rt, err := FromVenv(venv, runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	root := t.TempDir()
	pointer := memories.FilePointer{Path: filepath.Join(root, "pointer.json")}
	store, err := memories.Create(ctx, pointer, filepath.Join(root, "Memories"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	home := store.Home()
	realProfile, _ := os.UserHomeDir()
	stray := filepath.Join(realProfile, ".pg0", "instances", Instance)
	if _, err := os.Stat(stray); err == nil {
		t.Fatalf("%s exists before the test", stray)
	}

	add := func(memoryID, rel string, data []byte) memories.Attachment {
		a, err := store.AddFile(ctx, memoryID, memories.FileInput{RelPath: rel, Content: bytes.NewReader(data), Source: memories.SourceAgent})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	work, _ := store.CreateMemory(ctx, memories.NewMemory{ScopeKind: memories.ScopeProject, ScopeID: "Demo Project", Title: "Installer findings"})
	report := add(work.ID, "report.md", []byte("# Installer report\nThe uninstaller must never delete the data directory. Renaming a folder to another drive fails on Windows."))
	add(work.ID, "photo.png", []byte{0x89, 'P', 'N', 'G', 0x00, 0x01})
	home2, _ := store.CreateMemory(ctx, memories.NewMemory{ScopeKind: memories.ScopeUser, ScopeID: "me", Title: "Kitchen"})
	bread := add(home2.ID, "bread.txt", []byte("Sourdough needs flour, water, salt and a ripe starter. Bake at 230C."))

	opts := Options{Home: home, Runtime: rt}
	start := time.Now()
	e, err := Start(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = e.Stop(context.Background())
		}
	}()
	t.Logf("first start took %s (created the index: %v)", time.Since(start).Round(time.Second), e.FirstStart)
	if !e.FirstStart {
		t.Fatal("a first start did not report creating the index")
	}
	if err := store.SetMeta(ctx, "engine_initialized", "true"); err != nil {
		t.Fatal(err)
	}

	// Loopback only, and nothing without the key.
	u, _ := url.Parse(e.BaseURL)
	if u.Hostname() != "127.0.0.1" {
		t.Fatalf("engine listens on %s", u.Host)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok || ipnet.IP.IsLoopback() || ipnet.IP.To4() == nil {
				continue
			}
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(ipnet.IP.String(), u.Port()), 2*time.Second)
			if err == nil {
				conn.Close()
				t.Fatalf("the engine is reachable on %s, a non-loopback address", ipnet.IP)
			}
		}
	}
	for _, auth := range []string{"", "Bearer wrong-key"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.BaseURL+banks, nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("request with authorization %q = %d, want 401", auth, resp.StatusCode)
		}
	}

	synced, err := Sync(ctx, store, e)
	if err != nil {
		t.Fatal(err)
	}
	if synced.Indexed != 2 || synced.Skipped != 1 || synced.Failed != 0 {
		t.Fatalf("first sync = %+v", synced)
	}
	if again, _ := Sync(ctx, store, e); again != (SyncReport{}) {
		t.Fatalf("second sync did work: %+v", again)
	}

	// Found by meaning: neither query shares a keyword with its document.
	first := func(query string) Hit {
		hits, err := Search(ctx, store, e, query, 5)
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) == 0 {
			t.Fatalf("no result for %q", query)
		}
		return hits[0]
	}
	if got := first("how do I make a loaf at home?"); got.AttachmentID != bread.ID || got.Title != "Kitchen" {
		t.Fatalf("loaf query found %+v", got)
	}
	if got := first("removing the app wipes what the user saved"); got.AttachmentID != report.ID {
		t.Fatalf("uninstall query found %+v", got)
	}
	// Scope filtering: the same question asked inside one scope only.
	if scoped, err := Search(ctx, store, e, "how do I make a loaf at home?", 5, memories.ScopeTag(memories.ScopeProject, "Demo Project")); err != nil || len(scoped) != 1 || scoped[0].AttachmentID != report.ID {
		t.Fatalf("search limited to the project scope = %+v, %v", scoped, err)
	}
	if hits, _ := store.Search(ctx, "loaf", 5); len(hits) != 0 {
		t.Fatalf("keyword search unexpectedly matched: %+v", hits)
	}

	// An edit is re-indexed; a deleted memory leaves the index.
	if _, err := store.UpdateFile(ctx, bread.ID, strings.NewReader("Rye crispbread: rye flour, water, salt, caraway. Roll thin and bake until dry."), "", memories.SourceUser, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	if synced, err = Sync(ctx, store, e); err != nil || synced.Indexed != 1 || synced.Removed != 1 {
		t.Fatalf("sync after edit and delete = %+v, %v", synced, err)
	}
	hits, _ := Search(ctx, store, e, "removing the app wipes what the user saved", 5)
	for _, h := range hits {
		if h.AttachmentID == report.ID {
			t.Fatal("a deleted memory is still found")
		}
	}

	// Stop and start again: the same index answers with nothing re-sent.
	if err := e.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	stopped = true
	if _, err := os.Stat(filepath.Join(DataDir(home), "PG_VERSION")); err != nil {
		t.Fatalf("the index database is not in the Memories folder: %v", err)
	}
	if _, err := os.Stat(stray); err == nil {
		t.Fatalf("the engine wrote %s", stray)
	}
	opts.Initialized = true
	start = time.Now()
	e2, err := Start(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("restart took %s", time.Since(start).Round(time.Second))
	if e2.FirstStart {
		t.Fatal("a restart reported creating a new index")
	}
	if synced, _ := Sync(ctx, store, e2); synced != (SyncReport{}) {
		t.Fatalf("sync after restart re-sent documents: %+v", synced)
	}
	hits, err = Search(ctx, store, e2, "thin dry cracker with seeds", 5)
	if err != nil || len(hits) == 0 || hits[0].AttachmentID != bread.ID {
		t.Fatalf("search after restart = %+v, %v", hits, err)
	}
	if err := e2.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	// The index is lost while the store says it has one: refuse, create nothing.
	if err := os.RemoveAll(filepath.Join(home, "hindsight")); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(ctx, opts); !errors.Is(err, ErrIndexMissing) {
		t.Fatalf("Start with a lost index = %v, want ErrIndexMissing", err)
	}
	if _, err := os.Stat(filepath.Join(home, "hindsight")); !os.IsNotExist(err) {
		t.Fatal("a refused start recreated the index folder")
	}

	// Rebuild on request: forget what was sent, start fresh, send it all again.
	if err := store.ClearIndexState(ctx, ""); err != nil {
		t.Fatal(err)
	}
	opts.Initialized = false
	e3, err := Start(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e3.Stop(context.Background())
	if synced, err = Sync(ctx, store, e3); err != nil || synced.Indexed != 1 {
		t.Fatalf("rebuild sync = %+v, %v", synced, err)
	}
	hits, err = Search(ctx, store, e3, "thin dry cracker with seeds", 5)
	if err != nil || len(hits) == 0 || hits[0].AttachmentID != bread.ID {
		t.Fatalf("search after rebuild = %+v, %v", hits, err)
	}
	if verify, _ := store.Verify(ctx); len(verify.Problems) != 0 {
		t.Fatalf("the library changed during engine work: %v", verify.Problems)
	}
}

func TestOrderPythonsPrefersEstablishedReleases(t *testing.T) {
	got := orderPythons([]Python{
		{Path: `C:\Python315\python.exe`, Minor: 15},
		{Path: `C:\Python314\python.exe`, Minor: 14},
		{Path: `C:\Python310\python.exe`, Minor: 10},
		{Path: `c:\python314\PYTHON.exe`, Minor: 14},
		{Path: `C:\Python312\python.exe`, Minor: 12},
		{Path: `C:\Python316\python.exe`, Minor: 16},
	})
	var minors []int
	for _, p := range got {
		minors = append(minors, p.Minor)
	}
	if want := []int{12, 14, 15, 16}; !reflect.DeepEqual(minors, want) {
		t.Fatalf("order = %v, want %v", minors, want)
	}
}

func TestLauncherPathsReadsEveryInstalledInterpreter(t *testing.T) {
	listing := " -V:3.15 *        " + `C:\Python315\python.exe` + "\r\n -V:3.14          " + `C:\Users\me\AppData\Local\Programs\Python\Python314\python.exe` + "\r\n"
	want := []string{`C:\Python315\python.exe`, `C:\Users\me\AppData\Local\Programs\Python\Python314\python.exe`}
	if got := launcherPaths(listing); !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %q, want %q", got, want)
	}
}
