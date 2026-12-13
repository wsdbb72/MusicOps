//go:build windows

package app

import (
	"os/exec"
	"syscall"
)

const solverCreateNoWindow = 0x08000000

// prepareSolverCommand hides the console window of the solver while preserving
// any existing SysProcAttr flags (such as process-group or job-object settings).
func prepareSolverCommand(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= solverCreateNoWindow
}
