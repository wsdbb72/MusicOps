package library

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

type registeredRoot struct {
	ID, Path   string
	Exclusions []string
	filter     scanFilter
}

func writeFixtureFile(t *testing.T, root registeredRoot, relativePath string, data []byte) {
	t.Helper()
	path := filepath.Join(root.Path, filepath.FromSlash(relativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create fixture directory: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write fixture file: %v", err)
	}
	stable := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, stable, stable); err != nil {
		t.Fatal(err)
	}
}
