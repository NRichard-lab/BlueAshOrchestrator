// Package engine runs Hindsight as the search index beside a Memories store.
//
// The index is derived data: everything in it comes from files in the store's
// library and can be rebuilt from them. The store works without it (files,
// versions and keyword search need no engine), so every failure here leaves
// memories usable.
//
// Hindsight keeps its data in an embedded PostgreSQL (pg0). Rules kept here:
//   - The database lives inside the Memories home (PG0_HOME), never in the
//     user profile, so it travels and survives with the store.
//   - Once the store says an index was created, a missing database is an
//     error. pg0 would otherwise create a new, empty one without a word.
//   - The server listens on loopback only, on a port chosen at start, behind
//     an API key generated for that run. MCP is off: agents reach memories
//     through the daemon.
//   - No model provider is configured, so nothing a memory contains is sent
//     off the machine.
package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/process"
)

// Instance is the pg0 instance name. It is fixed so the database for a store
// is always at <home>/hindsight/pg0/instances/<Instance>/data.
const Instance = "blueash-memories"

// Version is the Hindsight release this build is written against.
const Version = "1.3.1"

// ErrIndexMissing reports a store whose index was created before but whose
// database is not where it should be.
var ErrIndexMissing = errors.New("the search index recorded for this store is missing")

// ErrStrayInstance reports a database with the store's instance name in the
// user profile, where a start without PG0_HOME would have put it.
var ErrStrayInstance = errors.New("a search database for this store exists outside the Memories folder")

// ErrNotInstalled reports that the engine's runtime has not been set up.
var ErrNotInstalled = errors.New("the search engine is not installed")

// Runtime names the rebuildable pieces the engine runs from. None of it holds
// user data.
type Runtime struct {
	// APIExecutable is the hindsight-api launcher.
	APIExecutable string
	// Pg0Executable is the pg0 binary; empty lets Hindsight use the one it ships with.
	Pg0Executable string
	// Dir holds extracted PostgreSQL binaries and model caches.
	Dir string
	// LogDir receives the server's log.
	LogDir string
}

// Options configures one engine start.
type Options struct {
	// Home is the Memories home.
	Home    string
	Runtime Runtime
	// Initialized says the store has had an index before (store_meta engine_initialized).
	Initialized bool
	// UserHome is the user profile, checked for a stray instance. Empty uses the real one.
	UserHome string
	// StartTimeout bounds the wait for the server; the first start extracts
	// PostgreSQL, downloads models and migrates the schema.
	StartTimeout time.Duration
}

// DataDir is where the index database for a store lives.
func DataDir(home string) string {
	return filepath.Join(Pg0Home(home), "instances", Instance, "data")
}

// Pg0Home is the PG0_HOME for a store.
func Pg0Home(home string) string { return filepath.Join(home, "hindsight", "pg0") }

// Precheck decides, without starting or creating anything, whether the engine
// may start for this store.
func Precheck(opts Options) error {
	if !filepath.IsAbs(opts.Home) {
		return fmt.Errorf("memories folder must be an absolute path, got %q", opts.Home)
	}
	if _, err := os.Stat(opts.Home); err != nil {
		return fmt.Errorf("memories folder: %w", err)
	}
	if opts.Runtime.APIExecutable == "" {
		return ErrNotInstalled
	}
	if _, err := os.Stat(opts.Runtime.APIExecutable); err != nil {
		return fmt.Errorf("%w: %s", ErrNotInstalled, opts.Runtime.APIExecutable)
	}
	if opts.Initialized {
		if _, err := os.Stat(filepath.Join(DataDir(opts.Home), "PG_VERSION")); err != nil {
			return fmt.Errorf("%w: %s holds no database. Restore it from a backup or rebuild the index; it will not be replaced by an empty one", ErrIndexMissing, DataDir(opts.Home))
		}
	}
	userHome := opts.UserHome
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	if userHome != "" {
		stray := filepath.Join(userHome, ".pg0", "instances", Instance)
		if _, err := os.Stat(stray); err == nil {
			return fmt.Errorf("%w: %s", ErrStrayInstance, stray)
		}
	}
	return nil
}

// Engine is a running Hindsight server.
type Engine struct {
	BaseURL string
	apiKey  string
	opts    Options
	env     []string
	cmd     *exec.Cmd
	exited  chan struct{}
	exitErr error
	client  *http.Client
	stop    sync.Once
	pgPort  int
	// FirstStart is true when this start created the index database.
	FirstStart bool
}

// Start launches the server and waits until it answers.
func Start(ctx context.Context, opts Options) (*Engine, error) {
	if err := Precheck(opts); err != nil {
		return nil, err
	}
	if opts.StartTimeout <= 0 {
		opts.StartTimeout = 10 * time.Minute
	}
	_, statErr := os.Stat(filepath.Join(DataDir(opts.Home), "PG_VERSION"))
	apiPort, err := freePort()
	if err != nil {
		return nil, err
	}
	pgPort, err := freePort()
	if err != nil {
		return nil, err
	}
	var key [24]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	for _, dir := range []string{Pg0Home(opts.Home), opts.Runtime.Dir, opts.Runtime.LogDir} {
		if dir != "" {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, err
			}
		}
	}
	e := &Engine{
		BaseURL:    "http://127.0.0.1:" + strconv.Itoa(apiPort),
		apiKey:     hex.EncodeToString(key[:]),
		opts:       opts,
		exited:     make(chan struct{}),
		client:     &http.Client{Timeout: 5 * time.Minute},
		pgPort:     pgPort,
		FirstStart: statErr != nil,
	}
	e.env = e.environment(apiPort)
	logFile, err := os.OpenFile(filepath.Join(opts.Runtime.LogDir, "hindsight.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	// Not CommandContext: the server outlives the request that started it and is ended by Stop.
	e.cmd = process.Command(opts.Runtime.APIExecutable) //nolint:gosec // the runtime path comes from the app's own runtime folder
	e.cmd.Env, e.cmd.Dir = e.env, opts.Runtime.Dir
	e.cmd.Stdout, e.cmd.Stderr = logFile, logFile
	hideWindow(e.cmd)
	if err := e.cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("start search engine: %w", err)
	}
	go func() {
		e.exitErr = e.cmd.Wait()
		_ = logFile.Close()
		close(e.exited)
	}()

	deadline := time.Now().Add(opts.StartTimeout)
	for {
		select {
		case <-e.exited:
			_ = e.Stop(context.WithoutCancel(ctx))
			exit := "exit status 0"
			if e.exitErr != nil {
				exit = e.exitErr.Error()
			}
			return nil, fmt.Errorf("search engine exited while starting (%s); see %s", exit, filepath.Join(opts.Runtime.LogDir, "hindsight.log"))
		case <-ctx.Done():
			_ = e.Stop(context.WithoutCancel(ctx))
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
		if e.healthy(ctx) {
			return e, nil
		}
		if time.Now().After(deadline) {
			_ = e.Stop(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("search engine did not answer within %s; see %s", opts.StartTimeout, filepath.Join(opts.Runtime.LogDir, "hindsight.log"))
		}
	}
}

// environment is the server's whole configuration. Inherited HINDSIGHT_* and
// PG0_* settings are dropped so nothing outside this function can redirect the
// database, open the listener or add a model provider.
func (e *Engine) environment(apiPort int) []string {
	var env []string
	for _, kv := range os.Environ() {
		name := strings.ToUpper(strings.SplitN(kv, "=", 2)[0])
		if strings.HasPrefix(name, "HINDSIGHT_") || strings.HasPrefix(name, "PG0_") {
			continue
		}
		env = append(env, kv)
	}
	rt := e.opts.Runtime
	set := map[string]string{
		"PG0_HOME":                                   Pg0Home(e.opts.Home),
		"PG0_INSTALLATION_DIR":                       filepath.Join(rt.Dir, "pg0-installation"),
		"HINDSIGHT_API_DATABASE_URL":                 "pg0://" + Instance + ":" + strconv.Itoa(e.pgPort),
		"HINDSIGHT_API_HOST":                         "127.0.0.1",
		"HINDSIGHT_API_PORT":                         strconv.Itoa(apiPort),
		"HINDSIGHT_API_TENANT_EXTENSION":             "hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension",
		"HINDSIGHT_API_TENANT_API_KEY":               e.apiKey,
		"HINDSIGHT_API_MCP_ENABLED":                  "false",
		"HINDSIGHT_API_LLM_PROVIDER":                 "none",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER":          "onnx",
		"HINDSIGHT_API_RERANKER_PROVIDER":            "flashrank",
		"HINDSIGHT_API_RERANKER_FLASHRANK_CACHE_DIR": filepath.Join(rt.Dir, "flashrank"),
		"HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER":       "text",
		"HINDSIGHT_API_FILE_STORAGE_TYPE":            "native",
		"HINDSIGHT_API_DAEMON_LOG":                   filepath.Join(rt.LogDir, "hindsight-daemon.log"),
		"HF_HOME":                                    filepath.Join(rt.Dir, "models"),
		"PYTHONUTF8":                                 "1",
	}
	if rt.Pg0Executable != "" {
		set["PG0_EXECUTABLE"] = rt.Pg0Executable
	}
	for k, v := range set {
		env = append(env, k+"="+v)
	}
	return env
}

func (e *Engine) healthy(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.BaseURL+"/health", http.NoBody)
	resp, err := e.client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// Exited is closed when the server process ends, however it ends.
func (e *Engine) Exited() <-chan struct{} { return e.exited }

// LogPath is the server's log file.
func (e *Engine) LogPath() string { return filepath.Join(e.opts.Runtime.LogDir, "hindsight.log") }

// Running reports whether the server process is still alive.
func (e *Engine) Running() bool {
	select {
	case <-e.exited:
		return false
	default:
		return true
	}
}

// Stop ends the server and then the PostgreSQL instance it started. PostgreSQL
// is asked to shut down, not killed, so the index is closed cleanly.
func (e *Engine) Stop(ctx context.Context) error {
	var err error
	e.stop.Do(func() {
		if e.cmd != nil && e.cmd.Process != nil && e.Running() {
			killTree(e.cmd)
			select {
			case <-e.exited:
			case <-time.After(15 * time.Second):
			}
		}
		pg0 := e.opts.Runtime.Pg0Executable
		if pg0 == "" {
			return
		}
		stopCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		cmd := process.CommandContext(stopCtx, pg0, "stop", "--name", Instance) //nolint:gosec // fixed arguments, path from the app's runtime folder
		cmd.Env = e.env
		hideWindow(cmd)
		if out, stopErr := cmd.CombinedOutput(); stopErr != nil && !strings.Contains(strings.ToLower(string(out)), "not running") {
			err = fmt.Errorf("stop search database: %w: %s", stopErr, strings.TrimSpace(string(out)))
		}
	})
	return err
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("no TCP port in %s", l.Addr())
	}
	return addr.Port, nil
}

// ---- client

// Document is text to index.
type Document struct {
	ID       string   `json:"document_id"`
	Text     string   `json:"text"`
	Filename string   `json:"filename,omitempty"`
	Tags     []string `json:"tags,omitempty"`
}

// Result is one passage found by meaning.
type Result struct {
	DocumentID string   `json:"document_id"`
	Filename   string   `json:"filename"`
	Text       string   `json:"text"`
	Tags       []string `json:"tags"`
}

func (e *Engine) call(ctx context.Context, method, path string, body, out any) (int, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, e.BaseURL+path, reader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+e.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("search engine %s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(data[:min(len(data), 400)])))
	}
	if out != nil {
		return resp.StatusCode, json.Unmarshal(data, out)
	}
	return resp.StatusCode, nil
}

const banks = "/v1/default/knowledge-banks"

// EnsureBank creates the knowledge bank when it does not exist yet.
func (e *Engine) EnsureBank(ctx context.Context, bank string) error {
	status, err := e.call(ctx, http.MethodGet, banks+"/"+url.PathEscape(bank), nil, nil)
	if err == nil {
		return nil
	}
	if status != http.StatusNotFound {
		return err
	}
	status, err = e.call(ctx, http.MethodPost, banks, map[string]string{"bank_id": bank}, nil)
	if status == http.StatusConflict {
		return nil
	}
	return err
}

// Ingest indexes documents and reports the ids whose content was already indexed.
func (e *Engine) Ingest(ctx context.Context, bank string, docs []Document) (unchanged []string, err error) {
	var out struct {
		Unchanged []string `json:"unchanged_document_ids"`
	}
	_, err = e.call(ctx, http.MethodPost, banks+"/"+url.PathEscape(bank)+"/ingest", map[string]any{"items": docs}, &out)
	return out.Unchanged, err
}

// Remove drops a document from the index. A document that is not there is not an error.
func (e *Engine) Remove(ctx context.Context, bank, documentID string) error {
	status, err := e.call(ctx, http.MethodDelete, banks+"/"+url.PathEscape(bank)+"/documents/"+url.PathEscape(documentID), nil, nil)
	if status == http.StatusNotFound {
		return nil
	}
	return err
}

// Search finds passages by meaning, best first. tags, when given, keeps only
// documents carrying any of them.
func (e *Engine) Search(ctx context.Context, bank, query string, tags []string) ([]Result, error) {
	var out struct {
		Results []Result `json:"results"`
	}
	body := map[string]any{"query": query}
	if len(tags) > 0 {
		body["tags"], body["tags_match"] = tags, "any"
	}
	status, err := e.call(ctx, http.MethodPost, banks+"/"+url.PathEscape(bank)+"/search", body, &out)
	if status == http.StatusNotFound {
		return nil, nil
	}
	return out.Results, err
}

// DocumentIDs lists what a bank has indexed.
func (e *Engine) DocumentIDs(ctx context.Context, bank string) ([]string, error) {
	var ids []string
	for offset := 0; ; offset += 200 {
		var out struct {
			Documents []struct {
				ID string `json:"document_id"`
			} `json:"documents"`
			Total int `json:"total"`
		}
		status, err := e.call(ctx, http.MethodGet, fmt.Sprintf("%s/%s/documents?limit=200&offset=%d", banks, url.PathEscape(bank), offset), nil, &out)
		if status == http.StatusNotFound {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, d := range out.Documents {
			ids = append(ids, d.ID)
		}
		if len(out.Documents) == 0 || len(ids) >= out.Total {
			return ids, nil
		}
	}
}

// ServerVersion reports the running Hindsight version.
func (e *Engine) ServerVersion(ctx context.Context) (string, error) {
	var out map[string]any
	if _, err := e.call(ctx, http.MethodGet, "/version", nil, &out); err != nil {
		return "", err
	}
	for _, key := range []string{"api_version", "version"} {
		if v, ok := out[key].(string); ok && v != "" {
			return v, nil
		}
	}
	return "", nil
}

// executable adds .exe on Windows.
func executable(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
