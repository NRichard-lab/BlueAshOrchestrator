package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const maxOutput = 32 << 10
const maxFile = 1 << 20
const maxEntries = 5000

// Definition describes the arguments for a workspace operation.
type Definition struct {
	Name, Description string
	Required          []string
	Mutates           bool
}

// Definitions lists the tools that can run within a workspace.
func Definitions() []Definition {
	return []Definition{
		{"read_file", "Read a workspace file", []string{"path"}, false},
		{"list_files", "List workspace files below path, optionally matching a filename glob", []string{"path"}, false},
		{"search_files", "Search for literal text below path, optionally matching a filename glob", []string{"path", "query"}, false},
		{"write_file", "Write a file in an existing workspace directory", []string{"path", "content"}, true},
		{"edit_file", "Replace exactly one occurrence of old_text in a workspace file", []string{"path", "old_text", "new_text"}, true},
	}
}

// Input contains validated workspace tool arguments.
type Input struct {
	Path    string
	Pattern string
	Query   string
	Content string
	OldText string
	NewText string
}

// Parse validates arguments before they can reach permission or execution.
func (d Definition) Parse(raw string) (Input, error) {
	var values map[string]*string
	if err := json.Unmarshal([]byte(raw), &values); err != nil || values == nil {
		return Input{}, errors.New("arguments must be a JSON object containing strings")
	}
	for _, name := range d.Required {
		if values[name] == nil {
			return Input{}, fmt.Errorf("missing %s", name)
		}
	}
	get := func(name string) string {
		if value := values[name]; value != nil {
			return *value
		}
		return ""
	}
	path := filepath.FromSlash(get("path"))
	if !filepath.IsLocal(path) || strings.ContainsAny(path, "\x00:") {
		return Input{}, errors.New("path must be relative to the workspace")
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return Input{}, errors.New("parent traversal is forbidden")
		}
	}
	input := Input{path, get("pattern"), get("query"), get("content"), get("old_text"), get("new_text")}
	if len(input.Content) > maxFile || len(input.NewText) > maxFile {
		return Input{}, errors.New("replacement exceeds the file size limit")
	}
	if d.Name == "edit_file" && input.OldText == "" || d.Name == "search_files" && input.Query == "" {
		return Input{}, errors.New("search text must be nonempty")
	}
	if input.Pattern != "" {
		if _, err := filepath.Match(input.Pattern, ""); err != nil {
			return Input{}, err
		}
	}
	return input, nil
}

// OpenWorkspace opens the root once so a path change while waiting for
// permission cannot redirect the approved operation to a different root.
func OpenWorkspace(cwd string) (*os.Root, error) {
	if !filepath.IsAbs(cwd) {
		return nil, errors.New("workspace path must be absolute")
	}
	return os.OpenRoot(cwd)
}

// Run executes an approved operation with handle-relative workspace paths.
func (d Definition) Run(ctx context.Context, root *os.Root, input Input) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch d.Name {
	case "read_file":
		return read(root, input.Path, maxOutput)
	case "list_files", "search_files":
		return walk(ctx, root, d.Name, input)
	case "edit_file":
		data, err := read(root, input.Path, maxFile)
		if err != nil {
			return "", err
		}
		if strings.Count(data, input.OldText) != 1 {
			return "", errors.New("old_text must occur exactly once")
		}
		return write(ctx, root, input.Path, strings.Replace(data, input.OldText, input.NewText, 1))
	case "write_file":
		return write(ctx, root, input.Path, input.Content)
	}
	return "", errors.New("tool is unavailable")
}

func read(root *os.Root, path string, limit int) (string, error) {
	info, err := root.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("path must be a regular file")
	}
	file, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit+1)))
	if err != nil {
		return "", err
	}
	if len(data) > limit {
		if limit == maxOutput {
			return string(data[:limit]) + "\n[output truncated]", nil
		}
		return "", errors.New("file exceeds size limit")
	}
	return string(data), nil
}

func walk(ctx context.Context, root *os.Root, name string, input Input) (string, error) {
	var out strings.Builder
	count := 0
	err := fs.WalkDir(root.FS(), filepath.ToSlash(input.Path), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if count > maxEntries || out.Len() >= maxOutput {
			return fs.SkipAll
		}
		if entry.IsDir() || !entry.Type().IsRegular() {
			return nil
		}
		if input.Pattern != "" {
			matched, _ := filepath.Match(input.Pattern, entry.Name())
			if !matched {
				return nil
			}
		}
		if name == "list_files" {
			fmt.Fprintln(&out, path)
			return nil
		}
		data := searchContent(root, filepath.FromSlash(path))
		for i, line := range strings.Split(data, "\n") {
			if strings.Contains(line, input.Query) {
				fmt.Fprintf(&out, "%s:%d:%s\n", path, i+1, line)
				if out.Len() >= maxOutput {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if out.Len() >= maxOutput || count > maxEntries {
		return out.String()[:min(out.Len(), maxOutput)] + "\n[output truncated]", nil
	}
	return out.String(), nil
}

// Search skips unreadable files and files larger than its per-file budget.
func searchContent(root *os.Root, path string) string {
	data, _ := read(root, path, maxFile)
	return data
}

func write(ctx context.Context, root *os.Root, path, content string) (string, error) {
	if len(content) > maxFile {
		return "", errors.New("file exceeds size limit")
	}
	mode := fs.FileMode(0o600)
	info, err := root.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return "", errors.New("destination must be a regular file")
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	// Replace with a new inode so writing a workspace hard link cannot
	// change the contents of a file outside the workspace.
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	tmp := filepath.Join(filepath.Dir(path), ".ao-"+hex.EncodeToString(suffix[:]))
	file, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Remove(tmp) }()
	_, err = file.WriteString(content)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := root.Rename(tmp, path); err != nil {
		return "", err
	}
	return "File saved.", nil
}
