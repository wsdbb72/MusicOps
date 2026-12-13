package audiopublish

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRenameFileWithRetryTransientPermission(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.tmp")
	dst := filepath.Join(dir, "dst.wav")
	if err := os.WriteFile(src, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := renameFile
	t.Cleanup(func() { renameFile = orig })

	attempts := 0
	renameFile = func(oldPath, newPath string) error {
		attempts++
		if attempts < 3 {
			return os.ErrPermission
		}
		return orig(oldPath, newPath)
	}

	if err := renameFileWithRetry(src, dst); err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if attempts != 3 {
		t.Fatalf("expected 3 attempts, got %d", attempts)
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("expected destination file to exist: %v", err)
	}
}

func TestRenameFileWithRetryNonPermissionFailsImmediately(t *testing.T) {
	orig := renameFile
	t.Cleanup(func() { renameFile = orig })

	attempts := 0
	wantErr := errors.New("boom")
	renameFile = func(oldPath, newPath string) error {
		attempts++
		return wantErr
	}

	if err := renameFileWithRetry("a", "b"); !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
	if attempts != 1 {
		t.Fatalf("expected 1 attempt for non-permission error, got %d", attempts)
	}
}
