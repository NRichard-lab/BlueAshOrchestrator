package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories"
	memoriessvc "github.com/aoagents/agent-orchestrator/backend/internal/service/memories"
)

// memoriesRuntimeDirEnv moves the search engine's rebuildable runtime, for
// tests and isolated test installs.
const memoriesRuntimeDirEnv = "AO_MEMORIES_RUNTIME_DIR"

// startMemories opens the user's Memories store when one is configured and
// ready. It never creates one: an unconfigured or missing store leaves the
// feature off, and the API says why. It always returns a service.
func startMemories(ctx context.Context, cfg config.Config, log *slog.Logger) *memoriessvc.Service {
	pointer, err := memories.DefaultPointerStore()
	if err != nil {
		// The service still exists and reports why memories cannot be used.
		log.Warn("memories unavailable: pointer cannot be read", "err", err)
		pointer = brokenPointer{err: err}
	}
	runtimeRoot := strings.TrimSpace(os.Getenv(memoriesRuntimeDirEnv))
	if runtimeRoot == "" || !filepath.IsAbs(runtimeRoot) {
		if runtimeRoot, err = memories.RuntimeDir(); err != nil {
			log.Warn("memories search engine disabled: no runtime folder", "err", err)
		}
	}
	svc := memoriessvc.New(memoriessvc.Config{
		Pointer:     pointer,
		Reserved:    memoriessvc.DefaultReserved(cfg.DataDir, cfg.StateDir),
		DataDir:     cfg.DataDir,
		RuntimeRoot: runtimeRoot,
		Logger:      log,
	})
	svc.Open(ctx)
	return svc
}

// brokenPointer stands in when the per-user pointer cannot be located at all.
// Every read fails, so the store is reported as damaged and nothing is created.
type brokenPointer struct{ err error }

func (p brokenPointer) Read() (memories.Pointer, bool, error) {
	return memories.Pointer{}, false, p.err
}
func (p brokenPointer) Write(memories.Pointer) error { return p.err }
func (p brokenPointer) Location() string             { return "unavailable" }
