//go:build windows

package memories

import (
	"crypto/rand"
	"encoding/hex"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// The real registry, under a key that exists only for this test. The product's
// own key is never opened.
func TestRegistryPointerRoundTrip(t *testing.T) {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	parent := `Software\MemoriesPointerTest-` + hex.EncodeToString(suffix[:])
	pointer := registryPointer{key: parent + `\Memories`}
	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.CURRENT_USER, pointer.key)
		_ = registry.DeleteKey(registry.CURRENT_USER, parent)
	})

	if _, ok, err := pointer.Read(); ok || err != nil {
		t.Fatalf("Read before any write = ok %v, err %v", ok, err)
	}
	want := Pointer{HomePath: `D:\Some Folder\Mémoires 日本`, StoreID: "store-1"}
	if err := pointer.Write(want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := pointer.Read()
	if err != nil || !ok || got != want {
		t.Fatalf("Read = %+v, ok %v, err %v", got, ok, err)
	}
	// Overwriting keeps one value, and the key is the per-user hive only.
	want.HomePath = `E:\Elsewhere`
	if err := pointer.Write(want); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := pointer.Read(); got != want {
		t.Fatalf("Read after overwrite = %+v", got)
	}
	if _, err := registry.OpenKey(registry.LOCAL_MACHINE, pointer.key, registry.QUERY_VALUE); err == nil {
		t.Fatal("the pointer was written machine-wide")
	}
}

func TestDefaultPointerHonoursTheFileOverride(t *testing.T) {
	file := t.TempDir() + `\pointer.json`
	t.Setenv(PointerFileEnv, file)
	store, err := DefaultPointerStore()
	if err != nil {
		t.Fatal(err)
	}
	if store.Location() != file {
		t.Fatalf("pointer location = %s, want the override %s", store.Location(), file)
	}
	t.Setenv(PointerFileEnv, "relative.json")
	if _, err := DefaultPointerStore(); err == nil {
		t.Fatal("a relative override was accepted")
	}
}

// A pointer value that is there but cannot be read is not "nothing chosen":
// reporting it as that would let setup create a new, empty store and overwrite
// the pointer to the real one.
func TestRegistryPointerReportsAnUnreadableValueInsteadOfNothingChosen(t *testing.T) {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	parent := `Software\MemoriesPointerTest-` + hex.EncodeToString(suffix[:])
	pointer := registryPointer{key: parent + `\Memories`}
	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.CURRENT_USER, pointer.key)
		_ = registry.DeleteKey(registry.CURRENT_USER, parent)
	})
	k, _, err := registry.CreateKey(registry.CURRENT_USER, pointer.key, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	// The wrong type: a number where the folder path belongs.
	if err := k.SetDWordValue("HomePath", 7); err != nil {
		t.Fatal(err)
	}
	_ = k.Close()

	if _, ok, err := pointer.Read(); err == nil || ok {
		t.Fatalf("Read of a wrongly typed HomePath = ok %v, err %v; want an error", ok, err)
	}
	if status := Inspect(pointer); status.State != StateDamaged {
		t.Fatalf("state = %s (%s), want damaged, never unconfigured", status.State, status.Reason)
	}
}
