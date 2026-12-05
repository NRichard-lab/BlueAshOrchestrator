package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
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

// FindPython returns a Python 3.11 or newer on this machine, which Hindsight needs.
func FindPython(ctx context.Context) (string, error) {
	candidates := [][]string{{"python3"}, {"python"}}
	if runtime.GOOS == "windows" {
		candidates = [][]string{{"py", "-3"}, {"python"}, {"python3"}}
	}
	for _, c := range candidates {
		out, err := exec.CommandContext(ctx, c[0], append(c[1:], "-c", "import sys; print(sys.version_info[0], sys.version_info[1], sys.executable)")...).Output() //nolint:gosec // fixed interpreter names
		if err != nil {
			continue
		}
		fields := strings.SplitN(strings.TrimSpace(string(out)), " ", 3)
		if len(fields) != 3 {
			continue
		}
		major, _ := strconv.Atoi(fields[0])
		minor, _ := strconv.Atoi(fields[1])
		if major == 3 && minor >= 11 {
			return fields[2], nil
		}
	}
	return "", errors.New("Python 3.11 or newer is needed to set up the search engine, and none was found")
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
		cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // interpreter found by FindPython, fixed arguments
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
