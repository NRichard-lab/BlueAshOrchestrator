// Package memoriessvc is the daemon's Memories service: it owns the open store
// and the search engine beside it, and is the one place that decides whether
// memories are available.
package memoriessvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories/engine"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories/sessionfiles"
)

// Engine states reported to clients.
const (
	EngineNotInstalled = "not_installed"
	EngineInstalling   = "installing"
	EngineStopped      = "stopped"
	EngineStarting     = "starting"
	EngineRunning      = "running"
	EngineError        = "error"
)

// Config wires the service.
type Config struct {
	Pointer memories.PointerStore
	// Reserved are the directories a Memories home may not touch.
	Reserved []memories.Reserved
	// DataDir is the app data directory, the source of a legacy artifact import.
	DataDir string
	// RuntimeRoot holds the engine's rebuildable runtime.
	RuntimeRoot string
	Logger      *slog.Logger
	// OnReady is called, in its own goroutine, each time the store has been
	// opened. The daemon uses it to move the files of earlier sessions in.
	OnReady func(ctx context.Context, store *memories.Store)
	// OnMoved is called after the store moved to another folder, before the move
	// returns, so whatever recorded paths inside the old folder can follow it. It
	// is a convenience, not the guarantee: the same repair has to run from OnReady,
	// because the process can end between the pointer switch and this call.
	OnMoved func(ctx context.Context, store *memories.Store)
	// SessionExists reports whether a session is known. Nil means every id is.
	SessionExists func(ctx context.Context, id domain.SessionID) bool
}

// EngineStatus describes the search engine.
type EngineStatus struct {
	State   string `json:"state"`
	Version string `json:"version"`
	// Error is the last failure, in a sentence.
	Error       string         `json:"error,omitempty"`
	RuntimeDir  string         `json:"runtimeDir"`
	Initialized bool           `json:"initialized"`
	Index       map[string]int `json:"index"`
	LastSync    *time.Time     `json:"lastSync,omitempty"`
	// Log is where setup and server output go.
	Log string `json:"log"`
}

// Status is everything a client needs to show where memories are and whether
// they work.
type Status struct {
	memories.Status
	Warnings []string        `json:"warnings"`
	Stats    *memories.Stats `json:"stats,omitempty"`
	Engine   EngineStatus    `json:"engine"`
	// LegacyArtifactSessions counts artifact folders in the app data directory
	// that an import would read.
	LegacyArtifactSessions int `json:"legacyArtifactSessions"`
}

// Service is safe for concurrent use.
type Service struct {
	cfg Config
	log *slog.Logger

	mu          sync.Mutex
	store       *memories.Store
	eng         *engine.Engine
	engineState string
	engineErr   string
	lastSync    *time.Time
	syncing     bool
	syncAgain   bool
	closed      bool
	// syncCancel ends the index sync in flight.
	syncCancel context.CancelFunc
	// syncFn runs one sync pass; nil means engine.Sync. Tests replace it.
	syncFn func(ctx context.Context, store *memories.Store, eng *engine.Engine) (engine.SyncReport, error)
	// workCancel and workDone belong to an engine setup or start in flight.
	workCancel context.CancelFunc
	workDone   chan struct{}
}

// New returns a service with nothing opened.
func New(cfg Config) *Service {
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{cfg: cfg, log: log, engineState: EngineStopped}
}

// DefaultReserved lists the directories installers, updaters and cleanups can
// remove, for this daemon.
func DefaultReserved(dataDir, stateDir string) []memories.Reserved {
	reserved := []memories.Reserved{
		{What: "the app data folder", Path: dataDir},
		{What: "the app state folder", Path: stateDir},
		{What: "the app's browser profile", Path: filepath.Join(filepath.Dir(dataDir), "electron")},
		{What: "the temporary folder", Path: os.TempDir()},
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		// The packaged daemon runs from <install>/resources/daemon.
		if strings.EqualFold(filepath.Base(dir), "daemon") && strings.EqualFold(filepath.Base(filepath.Dir(dir)), "resources") {
			reserved = append(reserved, memories.Reserved{What: "the install folder", Path: filepath.Dir(filepath.Dir(dir))})
		}
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		reserved = append(reserved, memories.Reserved{What: "the folder apps are installed to", Path: filepath.Join(local, "Programs")})
	}
	if runtimeDir, err := memories.RuntimeDir(); err == nil {
		reserved = append(reserved, memories.Reserved{What: "the search engine's runtime folder", Path: runtimeDir})
	}
	return reserved
}

// Open opens the store when the pointer names a ready one, and starts the
// engine in the background when its runtime is installed. It never creates a
// store. A store that is not ready is not an error: Status says why.
func (s *Service) Open(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.openLocked(ctx)
}

func (s *Service) openLocked(ctx context.Context) {
	if s.store != nil || s.closed {
		return
	}
	s.adoptSetupChoiceLocked(ctx)
	if memories.Inspect(s.cfg.Pointer).State != memories.StateReady {
		return
	}
	store, err := memories.Open(ctx, s.cfg.Pointer)
	if err != nil {
		s.log.Warn("memories store not opened", "err", err)
		return
	}
	s.store = store
	s.log.Info("memories store opened", "home", store.Home(), "store_id", store.ID(), "read_only", store.ReadOnly())
	if s.cfg.OnReady != nil && !store.ReadOnly() {
		go s.cfg.OnReady(context.WithoutCancel(ctx), store)
	}
	if _, _, err := engine.Locate(s.cfg.RuntimeRoot); err == nil && !store.ReadOnly() {
		go s.startEngine(context.WithoutCancel(ctx), false)
	}
}

// adoptSetupChoiceLocked acts on the folder the user chose on the installer's
// Memories page: an existing store there is adopted, otherwise a new one is
// created. That choice was explicit, so this is not an implicit creation; it
// applies only while no store is configured, and is forgotten once handled so
// a store the user later deletes is never recreated.
func (s *Service) adoptSetupChoiceLocked(ctx context.Context) {
	chooser, ok := s.cfg.Pointer.(memories.SetupChooser)
	if !ok {
		return
	}
	path, ok := chooser.SetupChoice()
	if !ok {
		return
	}
	if memories.Inspect(s.cfg.Pointer).State != memories.StateUnconfigured {
		_ = chooser.ClearSetupChoice()
		return
	}
	var err error
	if _, markerErr := memories.ReadMarker(path); markerErr == nil {
		_, err = memories.Locate(s.cfg.Pointer, path, s.cfg.Reserved)
	} else {
		var store *memories.Store
		if store, err = memories.Create(ctx, s.cfg.Pointer, path, s.cfg.Reserved); err == nil {
			_ = store.Close()
		}
	}
	if err != nil {
		// Left unconfigured: the app asks again instead of guessing another folder.
		s.log.Warn("memories folder chosen during setup could not be used", "path", path, "err", err)
	} else {
		s.log.Info("memories folder chosen during setup is in use", "path", path)
	}
	_ = chooser.ClearSetupChoice()
}

// Close stops the engine and closes the store.
func (s *Service) Close(ctx context.Context) {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	// A start in flight has a server running that s.eng does not name yet.
	s.cancelEngineWork()
	s.mu.Lock()
	eng, store, cancelSync := s.eng, s.store, s.syncCancel
	s.eng, s.store = nil, nil
	s.mu.Unlock()
	if cancelSync != nil {
		cancelSync()
	}
	if eng != nil {
		// Stop runs once. A context that ended early would skip the database
		// shutdown for good, so it is not the caller's to cancel.
		if err := eng.Stop(context.WithoutCancel(ctx)); err != nil {
			s.log.Warn("search engine stop", "err", err)
		}
	}
	if store != nil {
		_ = store.Close()
	}
}

// Store returns the open store, or memories.ErrUnavailable with the reason.
func (s *Service) Store(ctx context.Context) (*memories.Store, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.openLocked(ctx)
	if s.store == nil {
		status := memories.Inspect(s.cfg.Pointer)
		if status.State == memories.StateUnconfigured {
			return nil, memories.ErrUnconfigured
		}
		return nil, fmt.Errorf("%w: %s", memories.ErrUnavailable, status.Reason)
	}
	return s.store, nil
}

// Status reports the store and the engine. It changes nothing.
func (s *Service) Status(ctx context.Context) Status {
	s.mu.Lock()
	s.openLocked(ctx)
	store := s.store
	out := Status{Status: memories.Inspect(s.cfg.Pointer), Warnings: []string{}}
	out.Engine = EngineStatus{State: s.engineState, Version: engine.Version, Error: s.engineErr, RuntimeDir: engine.VersionDir(s.cfg.RuntimeRoot),
		LastSync: s.lastSync, Index: map[string]int{}, Log: filepath.Join(engine.VersionDir(s.cfg.RuntimeRoot), "logs")}
	if _, _, err := engine.Locate(s.cfg.RuntimeRoot); err != nil && s.engineState != EngineInstalling {
		out.Engine.State = EngineNotInstalled
	}
	s.mu.Unlock()
	if out.HomePath != "" {
		out.Warnings = append(out.Warnings, memories.LocationWarnings(out.HomePath)...)
	}
	if store != nil {
		out.ReadOnly = store.ReadOnly()
		if stats, err := store.Stats(ctx); err == nil {
			out.Stats = &stats
		}
		if counts, err := store.IndexCounts(ctx); err == nil {
			out.Engine.Index = counts
		}
		if v, _, _ := store.Meta(ctx, "engine_initialized"); v == "true" {
			out.Engine.Initialized = true
		}
	}
	if entries, err := os.ReadDir(filepath.Join(s.cfg.DataDir, "artifacts")); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				out.LegacyArtifactSessions++
			}
		}
	}
	return out
}

// Create makes a new store at path. This is the only way one is created.
func (s *Service) Create(ctx context.Context, path string) (Status, error) {
	s.mu.Lock()
	if s.store != nil {
		s.mu.Unlock()
		return Status{}, errors.New("a Memories store is already open; move it instead of creating another")
	}
	store, err := memories.Create(ctx, s.cfg.Pointer, path, s.cfg.Reserved)
	if err == nil {
		s.store = store
		if s.cfg.OnReady != nil {
			go s.cfg.OnReady(context.WithoutCancel(ctx), store)
		}
	}
	s.mu.Unlock()
	if err != nil {
		return Status{}, err
	}
	return s.Status(ctx), nil
}

// Locate adopts an existing store at path.
func (s *Service) Locate(ctx context.Context, path string) (Status, error) {
	s.stopEngineAndCloseStore(ctx)
	if _, err := memories.Locate(s.cfg.Pointer, path, s.cfg.Reserved); err != nil {
		return Status{}, err
	}
	return s.Status(ctx), nil
}

// Move copies the store to path, verifies the copy and switches to it. The old
// folder is left untouched.
func (s *Service) Move(ctx context.Context, path string) (Status, error) {
	store, err := s.Store(ctx)
	if err != nil {
		return Status{}, err
	}
	s.mu.Lock()
	wasRunning := s.eng != nil
	s.mu.Unlock()
	s.stopEngine(ctx)
	if _, err := store.Move(ctx, s.cfg.Pointer, path, s.cfg.Reserved); err != nil {
		// Nothing moved: the store is where it was, and so is its index.
		if wasRunning {
			go s.startEngine(context.WithoutCancel(ctx), false)
		}
		return Status{}, err
	}
	// The pointer has switched. What follows has to finish whatever happens to
	// the request, or the new folder would claim an index it does not have.
	ctx = context.WithoutCancel(ctx)
	// The engine's database was not copied (it cannot be while it may be open);
	// the index is rebuilt from the library at the new place.
	s.stopEngineAndCloseStore(ctx)
	moved, err := s.Store(ctx)
	if err != nil {
		return Status{}, err
	}
	if s.cfg.OnMoved != nil {
		s.cfg.OnMoved(ctx, moved)
	}
	if err := moved.SetMeta(ctx, "engine_initialized", "false"); err != nil {
		return Status{}, err
	}
	if err := moved.ClearIndexState(ctx, ""); err != nil {
		return Status{}, err
	}
	if _, _, err := engine.Locate(s.cfg.RuntimeRoot); err == nil {
		go s.startEngine(context.WithoutCancel(ctx), false)
	}
	return s.Status(ctx), nil
}

func (s *Service) stopEngineAndCloseStore(ctx context.Context) {
	s.stopEngine(ctx)
	s.mu.Lock()
	store := s.store
	s.store = nil
	s.mu.Unlock()
	if store != nil {
		_ = store.Close()
	}
}

// Import copies the legacy artifacts under the app data directory into the store.
func (s *Service) Import(ctx context.Context) (memories.ImportReport, error) {
	store, err := s.Store(ctx)
	if err != nil {
		return memories.ImportReport{}, err
	}
	report, err := store.ImportArtifacts(ctx, memories.ImportOptions{DataDir: s.cfg.DataDir})
	s.Changed()
	return report, err
}

// SearchResult is keyword hits plus, when the engine is running, hits by meaning.
type SearchResult struct {
	Keyword  []memories.Hit `json:"keyword"`
	Semantic []engine.Hit   `json:"semantic"`
	// SemanticAvailable is false when the engine is not running; keyword search always works.
	SemanticAvailable bool   `json:"semanticAvailable"`
	SemanticError     string `json:"semanticError,omitempty"`
}

// Search finds memories by words and, when the engine runs, by meaning.
func (s *Service) Search(ctx context.Context, query string, limit int, scopeTags ...string) (SearchResult, error) {
	store, err := s.Store(ctx)
	if err != nil {
		return SearchResult{}, err
	}
	out := SearchResult{Semantic: []engine.Hit{}}
	if out.Keyword, err = store.Search(ctx, query, limit); err != nil {
		return out, err
	}
	s.mu.Lock()
	eng := s.eng
	s.mu.Unlock()
	if eng == nil || !eng.Running() || strings.TrimSpace(query) == "" {
		return out, nil
	}
	out.SemanticAvailable = true
	hits, err := engine.Search(ctx, store, eng, query, limit, scopeTags...)
	if err != nil {
		// The engine is an addition: its failure must not fail the search.
		out.SemanticError = err.Error()
	}
	out.Semantic = hits
	return out, nil
}

// ---- engine

// EngineSetup installs the engine's runtime, then starts it. It returns at
// once; Status reports progress.
func (s *Service) EngineSetup(ctx context.Context) error {
	if _, err := s.Store(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	if s.eng != nil || s.engineState == EngineInstalling || s.engineState == EngineStarting {
		// Already set up and running, or on its way.
		s.mu.Unlock()
		return nil
	}
	s.engineState, s.engineErr = EngineInstalling, ""
	bg := context.WithoutCancel(ctx)
	work, finish := s.beginEngineWorkLocked(bg)
	s.mu.Unlock()
	go func() {
		err := s.provision(work)
		stopped := work.Err() != nil
		finish()
		switch {
		case stopped:
			// Stopped by the user or by shutdown: the half-built runtime is rebuilt by the next setup.
			s.setEngine(EngineStopped, "")
		case err != nil:
			s.setEngine(EngineError, err.Error())
		default:
			s.startEngine(bg, false)
		}
	}()
	return nil
}

// beginEngineWorkLocked registers an engine setup or start in flight, so that a
// stop or a shutdown can end it and wait for it. The caller holds s.mu, and
// calls the returned function when the work is over.
func (s *Service) beginEngineWorkLocked(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	s.workCancel, s.workDone = cancel, done
	return ctx, func() {
		cancel()
		s.mu.Lock()
		if s.workDone == done {
			s.workCancel, s.workDone = nil, nil
		}
		s.mu.Unlock()
		close(done)
	}
}

// engineWorkStopTimeout bounds the wait for a cancelled start: ending the
// server and asking PostgreSQL to shut down cleanly take up to 75 seconds.
const engineWorkStopTimeout = 2 * time.Minute

// cancelEngineWork ends an engine setup or start in flight and waits until it
// has let go of its processes. Without it a daemon that shuts down while the
// engine is starting would leave the server and its database running.
func (s *Service) cancelEngineWork() {
	s.mu.Lock()
	cancel, done := s.workCancel, s.workDone
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(engineWorkStopTimeout):
		s.log.Warn("search engine: a start in flight did not stop in time")
	}
}

func (s *Service) provision(ctx context.Context) error {
	if _, _, err := engine.Locate(s.cfg.RuntimeRoot); err == nil {
		return nil
	}
	pythons, err := engine.FindPythons(ctx)
	if err != nil {
		return err
	}
	logDir := filepath.Join(engine.VersionDir(s.cfg.RuntimeRoot), "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return err
	}
	logFile, err := os.OpenFile(filepath.Join(logDir, "setup.log"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = logFile.Close() }()
	// A Python newer than the engine's packages fails at install, so the next
	// one is tried; the log keeps every attempt.
	var tried []string
	for _, python := range pythons {
		_, _ = fmt.Fprintf(logFile, "== setting up with Python 3.%d at %s\n", python.Minor, python.Path)
		if _, err = engine.Provision(ctx, python.Path, s.cfg.RuntimeRoot, logFile); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
		_, _ = fmt.Fprintf(logFile, "== failed with Python 3.%d: %v\n", python.Minor, err)
		tried = append(tried, fmt.Sprintf("3.%d", python.Minor))
	}
	return fmt.Errorf("%w (tried Python %s; an internet connection is needed; details in %s)", err, strings.Join(tried, ", "), filepath.Join(logDir, "setup.log"))
}

// EngineStart starts the engine when its runtime is installed.
func (s *Service) EngineStart(ctx context.Context) error {
	if _, err := s.Store(ctx); err != nil {
		return err
	}
	if _, _, err := engine.Locate(s.cfg.RuntimeRoot); err != nil {
		return err
	}
	go s.startEngine(context.WithoutCancel(ctx), false)
	return nil
}

// EngineStop stops the engine. Memories keep working without it.
func (s *Service) EngineStop(ctx context.Context) { s.stopEngine(ctx) }

// EngineRebuild discards the index and builds it again from the library. The
// library itself is not touched.
func (s *Service) EngineRebuild(ctx context.Context) error {
	store, err := s.Store(ctx)
	if err != nil {
		return err
	}
	if _, _, err := engine.Locate(s.cfg.RuntimeRoot); err != nil {
		return err
	}
	s.stopEngine(ctx)
	if err := store.SetMeta(ctx, "engine_initialized", "false"); err != nil {
		return err
	}
	if err := store.ClearIndexState(ctx, ""); err != nil {
		return err
	}
	// Only the derived index: the path is fixed and inside the home's hindsight folder.
	if err := os.RemoveAll(engine.Pg0Home(store.Home())); err != nil {
		return fmt.Errorf("remove the old index: %w", err)
	}
	go s.startEngine(context.WithoutCancel(ctx), true)
	return nil
}

func (s *Service) setEngine(state, errText string) {
	s.mu.Lock()
	s.engineState, s.engineErr = state, errText
	s.mu.Unlock()
	if errText != "" {
		s.log.Warn("search engine", "state", state, "err", errText)
	}
}

func (s *Service) startEngine(ctx context.Context, rebuild bool) {
	s.mu.Lock()
	if s.closed || s.store == nil || s.eng != nil || s.engineState == EngineStarting {
		// Nothing to start. A setup that just finished must not leave "installing"
		// behind: the state says what is true now.
		if s.engineState == EngineInstalling {
			s.engineState = EngineStopped
			if s.eng != nil {
				s.engineState = EngineRunning
			}
		}
		s.mu.Unlock()
		return
	}
	store := s.store
	s.engineState, s.engineErr = EngineStarting, ""
	work, finish := s.beginEngineWorkLocked(ctx)
	s.mu.Unlock()
	defer finish()

	rt, _, err := engine.Locate(s.cfg.RuntimeRoot)
	if err != nil {
		s.setEngine(EngineNotInstalled, "")
		return
	}
	initialized, _, _ := store.Meta(ctx, "engine_initialized")
	// Start ends the server it began when work is cancelled.
	eng, err := engine.Start(work, engine.Options{Home: store.Home(), Runtime: rt, Initialized: initialized == "true" && !rebuild})
	if work.Err() != nil {
		if err == nil {
			_ = eng.Stop(ctx)
		}
		s.setEngine(EngineStopped, "")
		return
	}
	if err != nil {
		s.setEngine(EngineError, err.Error())
		return
	}
	if err := store.SetMeta(ctx, "engine_initialized", "true"); err != nil {
		_ = eng.Stop(ctx)
		s.setEngine(EngineError, err.Error())
		return
	}
	_ = store.SetMeta(ctx, "engine_version", engine.Version)
	s.mu.Lock()
	if s.closed || s.store != store {
		s.mu.Unlock()
		_ = eng.Stop(ctx)
		return
	}
	s.eng, s.engineState = eng, EngineRunning
	s.mu.Unlock()
	s.log.Info("search engine running", "url", eng.BaseURL, "created_index", eng.FirstStart)
	go s.watchEngine(context.WithoutCancel(ctx), eng)
	// A file that could not be indexed last time gets another try with each start.
	if err := store.RetryFailedIndexing(ctx); err != nil {
		s.log.Warn("search index: failed files not queued again", "err", err)
	}
	s.Changed()
}

func (s *Service) stopEngine(ctx context.Context) {
	s.cancelEngineWork()
	s.mu.Lock()
	eng, cancelSync := s.eng, s.syncCancel
	s.eng = nil
	if s.engineState == EngineRunning || s.engineState == EngineError {
		s.engineState, s.engineErr = EngineStopped, ""
	}
	s.mu.Unlock()
	// The sync talks to this engine. Left running it would see every request
	// refused and record each remaining file as failed.
	if cancelSync != nil {
		cancelSync()
	}
	if eng != nil {
		// Stop runs once. A request that timed out or a client that went away must
		// not skip the database shutdown, so the stop is not the caller's to cancel.
		if err := eng.Stop(context.WithoutCancel(ctx)); err != nil {
			s.log.Warn("search engine stop", "err", err)
		}
	}
}

// watchEngine notices a server that ends on its own. Without it the service
// would go on reporting the engine as running, refuse to start another, and
// leave the database up.
func (s *Service) watchEngine(ctx context.Context, eng *engine.Engine) {
	<-eng.Exited()
	s.mu.Lock()
	if s.eng != eng {
		s.mu.Unlock()
		return // stopped on purpose
	}
	s.eng = nil
	s.engineState, s.engineErr = EngineError, "The search engine stopped unexpectedly. Details are in "+eng.LogPath()
	cancelSync := s.syncCancel
	s.mu.Unlock()
	if cancelSync != nil {
		cancelSync()
	}
	s.log.Warn("search engine exited", "log", eng.LogPath())
	if err := eng.Stop(ctx); err != nil {
		s.log.Warn("search engine stop", "err", err)
	}
}

// Changed tells the service that library content changed, so the index should
// catch up. It returns at once; syncs never overlap.
func (s *Service) Changed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eng == nil || s.store == nil || s.closed {
		return
	}
	if s.syncing {
		// A pass is running, or one for an engine that was just stopped is still
		// unwinding. Either way the worker looks again before it leaves.
		s.syncAgain = true
		return
	}
	s.syncing = true
	go s.syncLoop()
}

// syncLoop brings the index up to date and keeps going while more is asked of
// it. There is one worker at a time. Each pass works for the engine that is
// running when the pass begins, so a worker whose engine was stopped does not
// drop the request made for the engine that replaced it: it runs the next pass
// for that engine instead.
func (s *Service) syncLoop() {
	for {
		s.mu.Lock()
		store, eng := s.store, s.eng
		if eng == nil || store == nil || s.closed {
			s.syncing, s.syncAgain = false, false
			s.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		s.syncCancel = cancel
		s.syncAgain = false // what was asked so far is this pass's to do
		run := s.syncFn
		s.mu.Unlock()
		if run == nil {
			run = engine.Sync
		}

		report, err := run(ctx, store, eng)
		stopped := ctx.Err() != nil
		cancel()

		now := time.Now().UTC()
		s.mu.Lock()
		s.syncCancel = nil
		replaced := s.eng != eng
		switch {
		case stopped || replaced:
			// Ended with its engine. Nothing was recorded as failed.
			err = nil
		case err != nil:
			s.engineErr = "index sync: " + err.Error()
		default:
			s.lastSync = &now
			if strings.HasPrefix(s.engineErr, "index sync: ") {
				s.engineErr = ""
			}
		}
		// Another pass when more was asked meanwhile, or when another engine took
		// over while this pass unwound: its start asked, and found this worker busy.
		again := !s.closed && s.eng != nil && (replaced || (s.syncAgain && err == nil && !stopped))
		if !again {
			s.syncing, s.syncAgain = false, false
		}
		s.mu.Unlock()
		if err != nil {
			s.log.Warn("search index sync", "err", err)
		} else if report != (engine.SyncReport{}) {
			s.log.Info("search index synced", "indexed", report.Indexed, "removed", report.Removed, "skipped", report.Skipped, "failed", report.Failed)
		}
		if !again {
			return
		}
	}
}

// ---- session files

// SessionFiles is the row store for the files of sessions. A session's
// deliverables are a memory: this is the only place their rows are kept.
func (s *Service) SessionFiles() memories.SessionFiles {
	return memories.SessionFiles{Open: s.Store, Ensure: s.ensureSessionMemory}
}

func (s *Service) ensureSessionMemory(ctx context.Context, store *memories.Store, id domain.SessionID, create bool) (string, bool, error) {
	m, ok, err := store.SessionMemory(ctx, id)
	if err != nil || ok || !create {
		return m.ID, ok, err
	}
	if s.cfg.SessionExists != nil && !s.cfg.SessionExists(ctx, id) {
		return "", false, nil // files are kept for sessions that exist
	}
	session := memories.LegacySession{ID: string(id)}
	if catalog, err := memories.ReadLegacySessionCatalog(ctx, s.cfg.DataDir, string(id)); err == nil {
		if found, ok := catalog.Sessions[string(id)]; ok {
			session = found
		}
	}
	// The folder is named by the session, wherever the session row says it is.
	session.ArtifactDir = ""
	m, err = store.CreateSessionMemory(ctx, s.cfg.DataDir, session)
	if err != nil {
		return "", false, err
	}
	return m.ID, true, nil
}

// SessionLayout says where session files live: in the store, or nowhere. When
// memories cannot be used a session has no folder; nothing is written elsewhere.
func (s *Service) SessionLayout() *sessionfiles.Layout {
	return &sessionfiles.Layout{
		Dir: func(id domain.SessionID) string {
			store, err := s.Store(context.Background())
			if err != nil || store.ReadOnly() {
				return ""
			}
			return store.SessionDir(string(id))
		},
		BlobRoot: func() string {
			store, err := s.Store(context.Background())
			if err != nil {
				return ""
			}
			return store.BlobRoot()
		},
	}
}
