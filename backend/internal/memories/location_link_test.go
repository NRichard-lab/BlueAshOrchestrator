package memories

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// link makes name a directory link to target: a junction on Windows, which
// needs no special rights, and a symlink elsewhere.
func link(t *testing.T, target, name string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", name, target).CombinedOutput(); err != nil {
			t.Skipf("cannot create a junction here: %v: %s", err, out)
		}
		return
	}
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
}

// A folder's name can say one place while a junction or symlink above it puts
// it in another. The reserved places are where an installer, an uninstall or a
// cleanup deletes, so the check has to be on where the folder really is.
func TestValidateHomeFollowsLinksToReservedPlaces(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "install")
	elsewhere := filepath.Join(root, "elsewhere")
	for _, dir := range []string{install, elsewhere} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	reserved := []Reserved{{Path: install, What: "the program folder"}}

	// A link that leads into the program folder.
	shortcut := filepath.Join(root, "shortcut")
	link(t, install, shortcut)
	for name, home := range map[string]string{
		"the link itself":                    shortcut,
		"an existing folder behind the link": filepath.Join(shortcut, "Memories"),
		"a folder that does not exist yet":   filepath.Join(shortcut, "not", "yet", "Memories"),
	} {
		if name == "an existing folder behind the link" {
			if err := os.MkdirAll(filepath.Join(install, "Memories"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := ValidateHome(home, reserved); !errors.Is(err, ErrReservedLocation) {
			t.Errorf("%s (%s): ValidateHome = %v, want ErrReservedLocation", name, home, err)
		}
	}

	// The reserved place named through a link is still the reserved place.
	throughLink := []Reserved{{Path: shortcut, What: "the program folder"}}
	if err := ValidateHome(filepath.Join(install, "Memories"), throughLink); !errors.Is(err, ErrReservedLocation) {
		t.Errorf("reserved path given through a link: ValidateHome = %v, want ErrReservedLocation", err)
	}

	// A link to somewhere unrelated is fine, existing or not.
	safe := filepath.Join(root, "safe")
	link(t, elsewhere, safe)
	for _, home := range []string{filepath.Join(safe, "Memories"), filepath.Join(root, "plain", "Memories")} {
		if err := ValidateHome(home, reserved); err != nil {
			t.Errorf("%s: ValidateHome = %v, want it allowed", home, err)
		}
	}
}

// Create refuses the same way, and makes nothing behind the link.
func TestCreateRefusesAHomeBehindALinkToAReservedPlace(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "install")
	if err := os.MkdirAll(install, 0o700); err != nil {
		t.Fatal(err)
	}
	shortcut := filepath.Join(root, "shortcut")
	link(t, install, shortcut)
	pointer := FilePointer{Path: filepath.Join(root, "pointer.json")}

	_, err := Create(t.Context(), pointer, filepath.Join(shortcut, "Memories"), []Reserved{{Path: install, What: "the program folder"}})
	if !errors.Is(err, ErrReservedLocation) {
		t.Fatalf("Create = %v, want ErrReservedLocation", err)
	}
	if entries, _ := os.ReadDir(install); len(entries) != 0 {
		t.Fatalf("something was created in the program folder: %v", entries)
	}
	if _, ok, _ := pointer.Read(); ok {
		t.Fatal("the pointer was written")
	}
}
