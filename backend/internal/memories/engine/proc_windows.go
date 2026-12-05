//go:build windows

package engine

import (
	"os/exec"
	"strconv"
	"syscall"

	"github.com/aoagents/agent-orchestrator/backend/internal/process"
)

const createNoWindow = 0x08000000

// hideWindow keeps the server from opening a console window on the desktop.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// killTree ends the server and the Python children it started. PostgreSQL is
// not among them: pg0 detaches it, and Stop shuts it down properly afterwards.
func killTree(cmd *exec.Cmd) {
	kill := process.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F") //nolint:gosec // fixed arguments
	hideWindow(kill)
	if err := kill.Run(); err != nil {
		_ = cmd.Process.Kill()
	}
}
