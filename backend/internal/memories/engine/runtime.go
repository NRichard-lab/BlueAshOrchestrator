package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/process"
)

// The engine's runtime is a Python environment with Hindsight and its embedded
// PostgreSQL. With the models it downloads on first start it is roughly 2 GB,
// about ten times the app installer, so it is set up on request in a folder of
// its own instead of being shipped inside the installer. It holds no user data
// and can be deleted and set up again at any time.

// Requirements are the exact packages a runtime is built from.
var Requirements = []string{"hindsight-api-slim[local-onnx,embedded-db]==" + Version, "flashrank==0.2.10"}

const installedMarker = "installed.json"

// Installed describes a set-up runtime.
type Installed struct {
	Version     string    `json:"version"`
	Python      string    `json:"python"`
	InstalledAt time.Time `json:"installedAt"`
}

// VersionDir is where the runtime for this build's Hindsight version lives.
func VersionDir(runtimeRoot string) string { return filepath.Join(runtimeRoot, Version) }

// Locate returns the runtime under runtimeRoot, or ErrNotInstalled.
func Locate(runtimeRoot string) (Runtime, Installed, error) {
	dir := VersionDir(runtimeRoot)
	data, err := os.ReadFile(filepath.Join(dir, installedMarker))
	if err != nil {
		return Runtime{}, Installed{}, fmt.Errorf("%w in %s", ErrNotInstalled, dir)
	}
	var installed Installed
	if err := json.Unmarshal(data, &installed); err != nil {
		return Runtime{}, Installed{}, fmt.Errorf("%w: %s is not valid", ErrNotInstalled, filepath.Join(dir, installedMarker))
	}
	rt, err := FromVenv(filepath.Join(dir, "venv"), dir)
	return rt, installed, err
}

// FromVenv describes a runtime from a Python environment that has Hindsight in it.
func FromVenv(venv, dir string) (Runtime, error) {
	bin := "bin"
	if runtime.GOOS == "windows" {
		bin = "Scripts"
	}
	rt := Runtime{APIExecutable: filepath.Join(venv, bin, executable("hindsight-api")), Dir: dir, LogDir: filepath.Join(dir, "logs")}
	if _, err := os.Stat(rt.APIExecutable); err != nil {
		return Runtime{}, fmt.Errorf("%w: %s", ErrNotInstalled, rt.APIExecutable)
	}
	patterns := []string{filepath.Join(venv, "Lib", "site-packages", "pg0", "bin", executable("pg0")), filepath.Join(venv, "lib", "python*", "site-packages", "pg0", "bin", "pg0")}
	for _, pattern := range patterns {
		if matches, _ := filepath.Glob(pattern); len(matches) > 0 {
			rt.Pg0Executable = matches[0]
			break
		}
	}
	if rt.Pg0Executable == "" {
		return Runtime{}, fmt.Errorf("%w: pg0 is not in %s", ErrNotInstalled, venv)
	}
	return rt, nil
}

// ErrNoPython is returned when no usable Python is installed.
var ErrNoPython = errors.New("Python 3.11 or newer is needed to set up the search engine, and none was found. Install it from python.org, then try again")

// Python is an interpreter Hindsight could be installed with.
type Python struct {
	Path  string
	Minor int
}

// FindPythons returns every Python 3.11 or newer on this machine, the ones
// most likely to have prebuilt packages first. The newest Python is often
// ahead of the packages Hindsight depends on, so setup tries each in turn
// instead of trusting whichever one is the default.
func FindPythons(ctx context.Context) ([]Python, error) {
	probe := func(name string, args ...string) (Python, bool) {
		out, err := process.CommandContext(ctx, name, append(args, "-c", "import sys; print(sys.version_info[0], sys.version_info[1], sys.executable)")...).Output() //nolint:gosec // interpreter names and paths from the launcher's own list
		if err != nil {
			return Python{}, false
		}
		fields := strings.SplitN(strings.TrimSpace(string(out)), " ", 3)
		if len(fields) != 3 {
			return Python{}, false
		}
		major, _ := strconv.Atoi(fields[0])
		minor, _ := strconv.Atoi(fields[1])
		return Python{Path: fields[2], Minor: minor}, major == 3
	}
	var found []Python
	add := func(p Python, ok bool) {
		if ok {
			found = append(found, p)
		}
	}
	if runtime.GOOS == "windows" {
		// The launcher lists every installed interpreter, not only the default.
		if out, err := process.CommandContext(ctx, "py", "-0p").Output(); err == nil {
			for _, path := range launcherPaths(string(out)) {
				add(probe(path))
			}
		}
		add(probe("py", "-3"))
	} else {
		for _, name := range []string{"python3.12", "python3.13", "python3.14", "python3.11"} {
			add(probe(name))
		}
	}
	add(probe("python3"))
	add(probe("python"))
	ordered := orderPythons(found)
	if len(ordered) == 0 {
		return nil, ErrNoPython
	}
	return ordered, nil
}

// launcherPaths reads the interpreter paths out of `py -0p`, whose lines look
// like " -V:3.14 *        C:\Python314\python.exe".
func launcherPaths(listing string) []string {
	var paths []string
	for _, line := range strings.Split(listing, "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, `:\`); i > 0 && strings.HasPrefix(line, "-") {
			paths = append(paths, line[i-1:])
		}
	}
	return paths
}

// pythonPreference ranks minor versions: the releases that have been out long
// enough for every dependency to publish packages for them come first.
var pythonPreference = map[int]int{12: 0, 13: 1, 14: 2, 11: 3}

// orderPythons drops interpreters older than 3.11 and duplicates, and puts the
// rest in the order setup should try them.
func orderPythons(found []Python) []Python {
	seen := map[string]bool{}
	var out []Python
	for _, p := range found {
		key := strings.ToLower(filepath.Clean(p.Path))
		if p.Minor < 11 || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	rank := func(p Python) int {
		if r, ok := pythonPreference[p.Minor]; ok {
			return r
		}
		return len(pythonPreference) + p.Minor // newer, untested releases last, oldest of them first
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	return out
}

// Provision sets up the runtime under runtimeRoot from Requirements. It
// downloads packages from the Python package index. Progress goes to log. A
// runtime that is already complete is left alone.
func Provision(ctx context.Context, python, runtimeRoot string, log io.Writer) (Runtime, error) {
	if rt, _, err := Locate(runtimeRoot); err == nil {
		return rt, nil
	}
	dir := VersionDir(runtimeRoot)
	venv := filepath.Join(dir, "venv")
	// A half-built environment from an interrupted setup is rebuilt from nothing.
	if err := os.RemoveAll(venv); err != nil {
		return Runtime{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Runtime{}, err
	}
	run := func(name string, args ...string) error {
		cmd := process.CommandContext(ctx, name, args...) //nolint:gosec // interpreter found by FindPythons, fixed arguments
		cmd.Stdout, cmd.Stderr = log, log
		hideWindow(cmd)
		return cmd.Run()
	}
	if err := run(python, "-m", "venv", venv); err != nil {
		return Runtime{}, fmt.Errorf("create Python environment: %w", err)
	}
	bin := "bin"
	if runtime.GOOS == "windows" {
		bin = "Scripts"
	}
	venvPython := filepath.Join(venv, bin, executable("python"))
	if err := run(venvPython, append([]string{"-m", "pip", "install", "--disable-pip-version-check", "--no-input"}, Requirements...)...); err != nil {
		return Runtime{}, fmt.Errorf("install search engine packages: %w", err)
	}
	rt, err := FromVenv(venv, dir)
	if err != nil {
		return Runtime{}, err
	}
	data, _ := json.MarshalIndent(Installed{Version: Version, Python: python, InstalledAt: time.Now().UTC()}, "", "  ")
	// Written last: a runtime counts as installed only once everything above succeeded.
	if err := os.WriteFile(filepath.Join(dir, installedMarker), append(data, '\n'), 0o600); err != nil {
		return Runtime{}, err
	}
	return rt, nil
}
