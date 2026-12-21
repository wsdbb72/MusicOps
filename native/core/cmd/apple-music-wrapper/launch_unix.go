//go:build !windows

package main

import "syscall"

// execWrapperV2 replaces the lightweight wrapper process with the pinned real
// wrapper-v2 supervisor. It only returns on failure.
func execWrapperV2(binary string, env []string) error {
	return syscall.Exec(binary, []string{binary}, env)
}
