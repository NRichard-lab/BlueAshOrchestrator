package memories

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
)

// SchemaVersion is the catalog layout this build reads and writes. A store
// with a higher version was written by a newer app and is opened read-only.
const SchemaVersion = 1

// State says whether the Memories store can be used, and if not, why.
type State string

const (
	// StateUnconfigured means there is no pointer. The feature is off until the user chooses a folder.
	StateUnconfigured State = "unconfigured"
	// StateReady means the pointer names a folder whose marker has the expected store id.
	StateReady State = "ready"
	// StateMissing means the pointer names a folder, or a marker in it, that is not there
	// (an unplugged drive, a moved folder). Nothing is created in its place.
	StateMissing State = "missing"
	// StateMismatched means the folder holds a different store than the pointer expects.
	StateMismatched State = "mismatched"
	// StateDamaged means the marker or the catalog cannot be read.
	StateDamaged State = "damaged"
	// StateLocked means another process has the store open for writing.
	StateLocked State = "locked"
)

// ErrUnavailable is returned by every operation that needs a ready store.
// Callers surface it as MEMORIES_UNAVAILABLE; nothing is written elsewhere.
var ErrUnavailable = errors.New("memories are unavailable")

// ErrUnconfigured is the ErrUnavailable of a user who has not chosen a Memories
// folder yet: there is no store, so there is nothing a caller could be missing.
var ErrUnconfigured = fmt.Errorf("%w: no Memories folder has been chosen yet", ErrUnavailable)

// ErrReadOnly is returned by writes to a store opened read-only.
var ErrReadOnly = errors.New("memories store is read-only")

// ErrNotFound reports a memory, attachment or version that does not exist.
var ErrNotFound = errors.New("not found")

// Marker identifies a folder as a Memories home.
type Marker struct {
	StoreID       string    `json:"storeId"`
	SchemaVersion int       `json:"schemaVersion"`
	CreatedAt     time.Time `json:"createdAt"`
}

// Status describes the store without changing anything.
type Status struct {
	State State `json:"state"`
	// HomePath is the exact folder the pointer names; empty when unconfigured.
	HomePath string `json:"homePath"`
	StoreID  string `json:"storeId"`
	// Reason says, in a sentence, why the state is not ready.
	Reason string `json:"reason,omitempty"`
	// DefaultHome is the folder suggested for a new store.
	DefaultHome string `json:"defaultHome"`
	// PointerLocation is where the folder's location is recorded.
	PointerLocation string `json:"pointerLocation"`
	ReadOnly        bool   `json:"readOnly"`
}

// ReadMarker reads the marker in home.
func ReadMarker(home string) (Marker, error) {
	data, err := os.ReadFile(filepath.Join(home, MarkerName))
	if err != nil {
		return Marker{}, err
	}
	var m Marker
	if err := json.Unmarshal(data, &m); err != nil {
		return Marker{}, fmt.Errorf("%s is not valid: %w", MarkerName, err)
	}
	if strings.TrimSpace(m.StoreID) == "" || m.SchemaVersion < 1 {
		return Marker{}, fmt.Errorf("%s has no store id or schema version", MarkerName)
	}
	return m, nil
}

// Inspect reports the store's state from the pointer and the folder it names.
// It creates and changes nothing.
func Inspect(pointer PointerStore) Status {
	status := Status{State: StateUnconfigured, PointerLocation: pointer.Location()}
	status.DefaultHome, _ = DefaultHome()
	p, ok, err := pointer.Read()
	if err != nil {
		status.State = StateDamaged
		status.Reason = err.Error()
		return status
	}
	if !ok {
		status.Reason = "No Memories folder has been chosen yet."
		return status
	}
	status.HomePath, status.StoreID = p.HomePath, p.StoreID
	home, err := CleanHome(p.HomePath)
	if err != nil {
		status.State = StateDamaged
		status.Reason = err.Error()
		return status
	}
	status.HomePath = home
	info, err := os.Stat(home)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
		status.State = StateMissing
		status.Reason = fmt.Sprintf("The Memories folder %s is not there. It may be on a drive that is not connected, or it may have been moved.", home)
		return status
	}
	if err != nil {
		status.State = StateMissing
		status.Reason = fmt.Sprintf("The Memories folder %s cannot be reached: %v", home, err)
		return status
	}
	marker, err := ReadMarker(home)
	if errors.Is(err, fs.ErrNotExist) {
		status.State = StateMissing
		status.Reason = fmt.Sprintf("%s exists but holds no Memories store (%s is missing).", home, MarkerName)
		return status
	}
	if err != nil {
		status.State = StateDamaged
		status.Reason = err.Error()
		return status
	}
	if p.StoreID != "" && marker.StoreID != p.StoreID {
		status.State = StateMismatched
		status.Reason = fmt.Sprintf("%s holds a different Memories store (%s) than the one this app was using (%s).", home, marker.StoreID, p.StoreID)
		return status
	}
	status.StoreID = marker.StoreID
	if _, err := os.Stat(filepath.Join(home, catalogDir, catalogName)); err != nil {
		status.State = StateDamaged
		status.Reason = fmt.Sprintf("The catalog in %s cannot be read: %v", home, err)
		return status
	}
	status.State = StateReady
	status.ReadOnly = marker.SchemaVersion > SchemaVersion
	return status
}

// Store is an open Memories store.
type Store struct {
	home     string
	marker   Marker
	db       *sql.DB
	lock     *datadirlock.Lock
	readOnly bool
	now      func() time.Time
	// mu serialises writes that touch both files and the catalog.
	mu sync.Mutex
	// closed is set when the store is closed. Other goroutines may
	// still hold this *Store; they get ErrClosed instead of a nil handle.
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// Home is the store's folder.
func (s *Store) Home() string { return s.home }

// ID is the store's id.
func (s *Store) ID() string { return s.marker.StoreID }

// ReadOnly reports whether writes are refused.
func (s *Store) ReadOnly() bool { return s.readOnly }

// Create makes a new, empty store at path and points this user at it. It is
// the only way a store comes into being, and it refuses a folder that already
// has anything in it: an existing store is adopted with Locate instead.
func Create(ctx context.Context, pointer PointerStore, path string, reserved []Reserved) (*Store, error) {
	if err := ValidateHome(path, reserved); err != nil {
		return nil, err
	}
	home, _ := CleanHome(path)
	entries, err := os.ReadDir(home)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("create memories store: %w", err)
	case len(entries) > 0:
		if _, markerErr := os.Stat(filepath.Join(home, MarkerName)); markerErr == nil {
			return nil, fmt.Errorf("%s already holds a Memories store; locate it instead of creating a new one", home)
		}
		return nil, fmt.Errorf("%s is not empty; choose an empty or new folder for a new Memories store", home)
	}
	for _, dir := range []string{
		filepath.Join(home, catalogDir),
		filepath.Join(home, libraryDir),
		filepath.Join(home, versionsDir, blobsDir),
		filepath.Join(home, versionsDir, incomingDir),
		filepath.Join(home, trashDir),
		filepath.Join(home, engineDir),
		filepath.Join(home, logsDir),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create memories store: %w", err)
		}
	}
	marker := Marker{StoreID: uuid.NewString(), SchemaVersion: SchemaVersion, CreatedAt: time.Now().UTC()}
	db, err := openCatalog(ctx, home, false)
	if err != nil {
		return nil, err
	}
	if err := initCatalog(ctx, db, marker); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = db.Close()
	if err := os.WriteFile(filepath.Join(home, readmeName), []byte(readmeText(home)), 0o600); err != nil {
		return nil, fmt.Errorf("create memories store: %w", err)
	}
	// The marker is written last: a folder becomes a store only once it is complete.
	data, _ := json.MarshalIndent(marker, "", "  ")
	if err := writeFileAtomic(filepath.Join(home, MarkerName), append(data, '\n'), 0o600); err != nil {
		return nil, fmt.Errorf("create memories store: %w", err)
	}
	if err := pointer.Write(Pointer{HomePath: home, StoreID: marker.StoreID}); err != nil {
		return nil, err
	}
	return Open(ctx, pointer)
}

// Locate points this user at an existing store. The folder must already hold a
// whole store: a marker, and the catalog that belongs to it. Its store id is
// adopted. Nothing in the folder is changed, and the pointer is written only
// after the catalog has been opened and read, so a folder that cannot be used
// never replaces one that can.
func Locate(pointer PointerStore, path string, reserved []Reserved) (Status, error) {
	if err := ValidateHome(path, reserved); err != nil {
		return Status{}, err
	}
	home, _ := CleanHome(path)
	marker, err := ReadMarker(home)
	if errors.Is(err, fs.ErrNotExist) {
		return Status{}, fmt.Errorf("%s does not hold a Memories store (%s is missing)", home, MarkerName)
	}
	if err != nil {
		return Status{}, err
	}
	if err := checkCatalog(home, marker); err != nil {
		return Status{}, err
	}
	if err := pointer.Write(Pointer{HomePath: home, StoreID: marker.StoreID}); err != nil {
		return Status{}, err
	}
	return Inspect(pointer), nil
}

// checkCatalog proves that the folder's catalog is there, is a catalog, and is
// the one its marker names. It opens the catalog read-only: a missing catalog
// is reported, never created, which is what makes an empty store impossible to
// end up with by pointing at the wrong folder.
func checkCatalog(home string, marker Marker) error {
	file := filepath.Join(home, catalogDir, catalogName)
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s has a Memories marker but no catalog (%s is missing); it cannot be used as it is", home, filepath.Join(catalogDir, catalogName))
	} else if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := openCatalog(ctx, home, true)
	if err != nil {
		return fmt.Errorf("the catalog in %s cannot be opened: %w", home, err)
	}
	defer func() { _ = db.Close() }()
	var catalogID string
	if err := db.QueryRowContext(ctx, `SELECT value FROM store_meta WHERE key = 'store_id'`).Scan(&catalogID); err != nil {
		return fmt.Errorf("the catalog in %s cannot be read: %w", home, err)
	}
	if catalogID != marker.StoreID {
		return fmt.Errorf("the catalog in %s belongs to store %s, not to the store its marker names (%s)", home, catalogID, marker.StoreID)
	}
	return nil
}

// Open opens the store the pointer names. It fails with ErrUnavailable unless
// the state is ready, and never creates a folder, a marker or a catalog.
func Open(ctx context.Context, pointer PointerStore) (*Store, error) {
	status := Inspect(pointer)
	if status.State != StateReady {
		return nil, fmt.Errorf("%w: %s (%s)", ErrUnavailable, status.Reason, status.State)
	}
	marker, err := ReadMarker(status.HomePath)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	store := &Store{home: status.HomePath, marker: marker, readOnly: status.ReadOnly, now: func() time.Time { return time.Now().UTC() }}
	// The home exists and holds a marker, so taking the lock creates nothing but the lock file.
	lock, err := datadirlock.Acquire(ctx, store.home, 0)
	switch {
	case errors.Is(err, datadirlock.ErrLocked):
		store.readOnly = true
	case errors.Is(err, datadirlock.ErrUnsupported):
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	default:
		store.lock = lock
	}
	db, err := openCatalog(ctx, store.home, store.readOnly)
	if err != nil {
		store.release()
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	store.db = db
	var catalogID string
	if err := db.QueryRowContext(ctx, `SELECT value FROM store_meta WHERE key = 'store_id'`).Scan(&catalogID); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("%w: the catalog in %s cannot be read: %w", ErrUnavailable, store.home, err)
	}
	if catalogID != marker.StoreID {
		_ = store.Close()
		return nil, fmt.Errorf("%w: the catalog in %s belongs to store %s, not %s", ErrUnavailable, store.home, catalogID, marker.StoreID)
	}
	if !store.readOnly {
		if err := store.sweepIncoming(); err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
	}
	return store, nil
}

// ErrClosed is the ErrUnavailable of a store that was closed while a caller
// still held it.
var ErrClosed = fmt.Errorf("%w: this Memories folder is no longer in use", ErrUnavailable)

// Close releases the catalog and the lock. It waits for a write in progress,
// and it is safe to call while other goroutines still hold the store: the
// catalog handle stays in place and answers with an error, and writers that
// were waiting are refused.
func (s *Store) Close() error {
	s.closed.Store(true)
	s.closeOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db != nil {
			s.closeErr = s.db.Close()
		}
		s.release()
	})
	return s.closeErr
}

// beginWrite takes the write lock. A caller that waited while the store was
// closed is refused, so nothing is committed into a folder that is no longer
// in use. The caller unlocks s.mu when it is done.
func (s *Store) beginWrite() error {
	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		return ErrClosed
	}
	return nil
}

func (s *Store) release() {
	if s.lock != nil {
		_ = s.lock.Release()
		s.lock = nil
	}
}

func (s *Store) writable() error {
	if s.closed.Load() {
		return ErrClosed
	}
	if s.readOnly {
		return ErrReadOnly
	}
	return nil
}

func readmeText(home string) string {
	name := DirName()
	return strings.Join([]string{
		name + " Memories",
		"",
		"This folder is your Memories store: " + home,
		"",
		"  library\\   your files, with their original names. You can open them directly.",
		"  versions\\  earlier versions of those files.",
		"  catalog\\   the index of what is stored here.",
		"  trash\\     things you deleted in the app, kept until you empty the trash.",
		"  hindsight\\ the search index and its backups.",
		"",
		"It is yours. Installing, updating or removing " + name + " never deletes it,",
		"and reinstalling finds it again. It is safe to back up or copy as a whole",
		"while the app is closed. To remove your memories, delete this folder yourself.",
		"",
	}, "\r\n")
}
