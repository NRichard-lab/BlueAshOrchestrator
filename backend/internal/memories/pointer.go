package memories

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// PointerFileEnv names the variable that, when set, makes the pointer a JSON file at that path instead
// of the per-user default. Tests and isolated test installs set it so they can
// never read or change the user's real pointer.
const PointerFileEnv = "AO_MEMORIES_POINTER_FILE"

// Pointer records where the user's Memories home is. It lives outside the
// install folder and the app data directory, so reinstalling the app finds the
// same store again.
type Pointer struct {
	HomePath string `json:"homePath"`
	StoreID  string `json:"storeId"`
}

// PointerStore reads and writes the pointer.
type PointerStore interface {
	// Read returns the pointer; ok is false when none is recorded.
	Read() (p Pointer, ok bool, err error)
	Write(Pointer) error
	// Location describes where the pointer is kept, for diagnostics.
	Location() string
}

// SetupChooser is implemented by pointers that can carry a folder the user
// chose during setup, before any store existed.
type SetupChooser interface {
	SetupChoice() (path string, ok bool)
	ClearSetupChoice() error
}

// DefaultPointerStore is the pointer for this user: the file named by
// PointerFileEnv when set, otherwise the registry on Windows and a small
// config file elsewhere.
func DefaultPointerStore() (PointerStore, error) {
	if path := strings.TrimSpace(os.Getenv(PointerFileEnv)); path != "" {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("%s must be an absolute path, got %q", PointerFileEnv, path)
		}
		return FilePointer{Path: filepath.Clean(path)}, nil
	}
	return platformPointerStore()
}

// FilePointer keeps the pointer in a JSON file.
type FilePointer struct{ Path string }

// Location is the file's path.
func (f FilePointer) Location() string { return f.Path }

func (f FilePointer) Read() (Pointer, bool, error) {
	data, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return Pointer{}, false, nil
	}
	if err != nil {
		return Pointer{}, false, fmt.Errorf("read memories pointer %s: %w", f.Path, err)
	}
	var p Pointer
	if err := json.Unmarshal(data, &p); err != nil {
		return Pointer{}, false, fmt.Errorf("memories pointer %s is not valid: %w", f.Path, err)
	}
	if strings.TrimSpace(p.HomePath) == "" {
		return Pointer{}, false, nil
	}
	return p, true, nil
}

func (f FilePointer) Write(p Pointer) error {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return fmt.Errorf("write memories pointer: %w", err)
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(f.Path, append(data, '\n'), 0o600)
}

// writeFileAtomic writes through a temporary file in the same directory, so a
// crash leaves either the old content or the new, never part of one.
func writeFileAtomic(path string, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(name, perm)
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}
