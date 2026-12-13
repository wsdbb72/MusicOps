//go:build !windows

package app

import (
	"os"
	"os/exec"
	"syscall"
)

// configureManagedCommand places each managed engine in its own process group
// so stopping or closing the app can terminate the entire child process tree
// (e.g. FlareSolverr + Chromium grandchildren) rather than leaving orphans.
func configureManagedCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// prepareManagedChild is a no-op on Unix; process-group teardown is handled
// by configureManagedCommand and killManagedProcess.
func prepareManagedChild() error { return nil }

func attachManagedChild(_ *os.Process) error { return nil }

// killManagedProcess terminates the managed engine's entire process group.
func killManagedProcess(process *os.Process) error {
	if process == nil || process.Pid <= 0 {
		return nil
	}
	if err := syscall.Kill(-process.Pid, syscall.SIGKILL); err == nil || err == syscall.ESRCH {
		return nil
	}
	return process.Kill()
}
