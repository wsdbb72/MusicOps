//go:build !windows

package app

import "os/exec"

func hideChildWindow(cmd *exec.Cmd) *exec.Cmd {
	return cmd
}
