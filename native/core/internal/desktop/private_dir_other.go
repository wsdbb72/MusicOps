//go:build !windows

package desktop

import (
	"errors"
	"os"
)

// hardenPrivateDirectory enforces 0700 permissions and current-user ownership on Unix.
func hardenPrivateDirectory(path string) error {
	if err := os.Chmod(path, 0700); err != nil {
		return err
	}
	if info, err := os.Stat(path); err == nil {
		if st, ok := statUID(info); ok && st != os.Getuid() {
			return errors.New("private runtime directory does not belong to the current user")
		}
	}
	return nil
}
