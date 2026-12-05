//go:build windows

package app

import (
	"os/exec"
	"syscall"
)

// hideChildWindow 在 Windows 下隐藏外部命令行子进程（如 ffmpeg/ffprobe/flac）的控制台黑框。
func hideChildWindow(cmd *exec.Cmd) *exec.Cmd {
	if cmd == nil {
		return nil
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= 0x08000000 // CREATE_NO_WINDOW
	return cmd
}
