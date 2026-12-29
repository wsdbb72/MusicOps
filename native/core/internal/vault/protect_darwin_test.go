//go:build darwin

package vault

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDarwinKeyFileSafety(t *testing.T) {
	t.Run("truncated key file returns error without panic", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "short.key")
		if err := os.WriteFile(keyPath, []byte("too-short"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MUSICOPS_VAULT_KEY_FILE", keyPath)
		if _, err := Protect([]byte("secret")); err == nil {
			t.Fatal("expected error for truncated key file, got nil")
		}
	})

	t.Run("symlink key file is rejected", func(t *testing.T) {
		dir := t.TempDir()
		realPath := filepath.Join(dir, "real.key")
		if err := os.WriteFile(realPath, make([]byte, 32), 0o600); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(dir, "link.key")
		if err := os.Symlink(realPath, linkPath); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MUSICOPS_VAULT_KEY_FILE", linkPath)
		if _, err := Protect([]byte("secret")); err == nil {
			t.Fatal("expected error for symlink key file, got nil")
		}
	})

	t.Run("wide permission key file is rejected", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "wide.key")
		if err := os.WriteFile(keyPath, make([]byte, 32), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(keyPath, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MUSICOPS_VAULT_KEY_FILE", keyPath)
		if _, err := Protect([]byte("secret")); err == nil {
			t.Fatal("expected error for 0644 key file, got nil")
		}
	})

	t.Run("relative key file path is rejected", func(t *testing.T) {
		t.Setenv("MUSICOPS_VAULT_KEY_FILE", "relative.key")
		if _, err := Protect([]byte("secret")); err == nil {
			t.Fatal("expected error for relative key file path, got nil")
		}
	})
}
