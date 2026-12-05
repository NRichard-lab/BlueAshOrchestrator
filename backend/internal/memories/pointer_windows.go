//go:build windows

package memories

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// The pointer is a per-user registry key. The NSIS uninstaller deletes only its
// own install and uninstall keys, both named by the app GUID, so this key
// survives uninstall, upgrade and reinstall.
type registryPointer struct{ key string }

func platformPointerStore() (PointerStore, error) {
	return registryPointer{key: `Software\` + DirName() + `\Memories`}, nil
}

func (r registryPointer) Location() string { return `HKEY_CURRENT_USER\` + r.key }

func (r registryPointer) Read() (Pointer, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, r.key, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return Pointer{}, false, nil
	}
	if err != nil {
		return Pointer{}, false, fmt.Errorf("read memories pointer %s: %w", r.Location(), err)
	}
	defer func() { _ = k.Close() }()
	home, _, err := k.GetStringValue("HomePath")
	if errors.Is(err, registry.ErrNotExist) {
		return Pointer{}, false, nil
	}
	// A value that is there but cannot be read (the wrong type, no access) is not
	// "nothing chosen". Reporting it as that would let setup make a new, empty
	// store and overwrite the pointer to the real one.
	if err != nil {
		return Pointer{}, false, fmt.Errorf("read memories pointer %s: %w", r.Location(), err)
	}
	if strings.TrimSpace(home) == "" {
		return Pointer{}, false, nil
	}
	id, _, err := k.GetStringValue("StoreId")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return Pointer{}, false, fmt.Errorf("read memories pointer %s: %w", r.Location(), err)
	}
	return Pointer{HomePath: home, StoreID: id}, true, nil
}

// SetupChoice is the folder the user picked on the installer's Memories page.
// The installer cannot create a store (that needs the app), so it records the
// choice here and the app acts on it at its next start.
func (r registryPointer) SetupChoice() (string, bool) {
	k, err := registry.OpenKey(registry.CURRENT_USER, r.key, registry.QUERY_VALUE)
	if err != nil {
		return "", false
	}
	defer func() { _ = k.Close() }()
	path, _, err := k.GetStringValue("SetupChoice")
	return path, err == nil && strings.TrimSpace(path) != ""
}

// ClearSetupChoice forgets the installer's choice once it has been acted on.
func (r registryPointer) ClearSetupChoice() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, r.key, registry.SET_VALUE)
	if err != nil {
		return nil //nolint:nilerr // no key means no choice to clear
	}
	defer func() { _ = k.Close() }()
	if err := k.DeleteValue("SetupChoice"); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

func (r registryPointer) Write(p Pointer) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, r.key, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("write memories pointer %s: %w", r.Location(), err)
	}
	defer func() { _ = k.Close() }()
	if err := k.SetStringValue("HomePath", p.HomePath); err != nil {
		return fmt.Errorf("write memories pointer %s: %w", r.Location(), err)
	}
	if err := k.SetStringValue("StoreId", p.StoreID); err != nil {
		return fmt.Errorf("write memories pointer %s: %w", r.Location(), err)
	}
	return nil
}
