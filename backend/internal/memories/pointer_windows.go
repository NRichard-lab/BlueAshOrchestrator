//go:build windows

package memories

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows/registry"

	"github.com/aoagents/agent-orchestrator/backend/internal/brand"
)

// The pointer is a per-user registry key. The NSIS uninstaller deletes only its
// own install and uninstall keys, both named by the app GUID, so this key
// survives uninstall, upgrade and reinstall.
type registryPointer struct{ key string }

func platformPointerStore() (PointerStore, error) {
	return registryPointer{key: `Software\` + brand.MemoriesDirName + `\Memories`}, nil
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
	defer k.Close()
	home, _, err := k.GetStringValue("HomePath")
	if errors.Is(err, registry.ErrNotExist) || strings.TrimSpace(home) == "" {
		return Pointer{}, false, nil
	}
	if err != nil {
		return Pointer{}, false, fmt.Errorf("read memories pointer %s: %w", r.Location(), err)
	}
	id, _, err := k.GetStringValue("StoreId")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return Pointer{}, false, fmt.Errorf("read memories pointer %s: %w", r.Location(), err)
	}
	return Pointer{HomePath: home, StoreID: id}, true, nil
}

func (r registryPointer) Write(p Pointer) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, r.key, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("write memories pointer %s: %w", r.Location(), err)
	}
	defer k.Close()
	if err := k.SetStringValue("HomePath", p.HomePath); err != nil {
		return fmt.Errorf("write memories pointer %s: %w", r.Location(), err)
	}
	if err := k.SetStringValue("StoreId", p.StoreID); err != nil {
		return fmt.Errorf("write memories pointer %s: %w", r.Location(), err)
	}
	return nil
}
