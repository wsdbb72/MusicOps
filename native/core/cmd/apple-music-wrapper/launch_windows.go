//go:build windows

package main

import (
	"os"
	"os/exec"
)

// execWrapperV2 starts wrapper-v2 on Windows desktop/test layouts where a
// compatible runtime is present. On success the process exits with its code.
func execWrapperV2(binary string, env []string) error {
	cmd := exec.Command(binary)
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
