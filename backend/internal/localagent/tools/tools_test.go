package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/process"
)

func TestWorkspaceTools(t *testing.T) {
	cwd := t.TempDir()
	ctx := context.Background()
	root, err := OpenWorkspace(cwd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	run := func(name string, args map[string]string) (string, error) {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range Definitions() {
			if tool.Name == name {
				input, err := tool.Parse(string(raw))
				if err != nil {
					return "", err
				}
				return tool.Run(ctx, root, input)
			}
		}
		t.Fatalf("unknown tool %q", name)
		return "", nil
	}
	if err := os.Mkdir(filepath.Join(cwd, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := "folder/note.txt"
	if _, err := run("write_file", map[string]string{"path": path, "content": "first\nsecond\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := run("edit_file", map[string]string{"path": path, "old_text": "second", "new_text": "edited"}); err != nil {
		t.Fatal(err)
	}
	if got, err := run("read_file", map[string]string{"path": path}); err != nil || got != "first\nedited\n" {
		t.Fatalf("read = %q, %v", got, err)
	}
	if got, err := run("list_files", map[string]string{"path": ".", "pattern": "*.txt"}); err != nil || got != path+"\n" {
		t.Fatalf("list = %q, %v", got, err)
	}
	if got, err := run("search_files", map[string]string{"path": "folder", "query": "edited"}); err != nil || got != path+":2:edited\n" {
		t.Fatalf("search = %q, %v", got, err)
	}
	if _, err := run("edit_file", map[string]string{"path": path, "old_text": "absent", "new_text": "bad"}); err == nil {
		t.Fatal("edit replaced missing text")
	}
	outside := t.TempDir()
	target := filepath.Join(outside, "private.txt")
	if err := os.WriteFile(target, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../private.txt", target, "folder/../note.txt", "C:/private.txt"} {
		if _, err := run("read_file", map[string]string{"path": path}); err == nil {
			t.Errorf("read accepted %q", path)
		}
		if _, err := run("write_file", map[string]string{"path": path, "content": "escape"}); err == nil {
			t.Errorf("write accepted %q", path)
		}
	}
	t.Run("symlink escape", func(t *testing.T) {
		link := filepath.Join(cwd, "outside")
		if runtime.GOOS == "windows" {
			if out, err := process.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
				t.Fatalf("create junction: %v: %s", err, out)
			}
		} else if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			name string
			args map[string]string
		}{
			{"read_file", map[string]string{"path": "outside/private.txt"}},
			{"list_files", map[string]string{"path": "outside"}},
			{"search_files", map[string]string{"path": "outside", "query": "private"}},
			{"write_file", map[string]string{"path": "outside/private.txt", "content": "escape"}},
			{"edit_file", map[string]string{"path": "outside/private.txt", "old_text": "private", "new_text": "escape"}},
		} {
			if _, err := run(test.name, test.args); err == nil {
				t.Errorf("%s accepted an escaping symlink", test.name)
			}
		}
	})
	t.Run("hard link replacement", func(t *testing.T) {
		if err := os.Link(target, filepath.Join(cwd, "hardlink")); err != nil {
			t.Skipf("cannot create hard link: %v", err)
		}
		if _, err := run("write_file", map[string]string{"path": "hardlink", "content": "workspace only"}); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "private" {
			t.Fatalf("outside file = %q, %v", got, err)
		}
	})
	t.Run("bounded output", func(t *testing.T) {
		if _, err := run("write_file", map[string]string{"path": path, "content": strings.Repeat("x", maxOutput+1)}); err != nil {
			t.Fatal(err)
		}
		if got, err := run("read_file", map[string]string{"path": path}); err != nil || !strings.HasSuffix(got, "[output truncated]") {
			t.Fatalf("read length = %d, %v", len(got), err)
		}
	})
}
