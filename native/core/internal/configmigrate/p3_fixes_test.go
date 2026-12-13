package configmigrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLiteReadOnlyDSNEscapesSpecialChars(t *testing.T) {
	dsn := sqliteReadOnlyDSN("/tmp/dir#1/a?b%20/source.sqlite")
	if !strings.Contains(dsn, "%23") || !strings.Contains(dsn, "%3F") || !strings.Contains(dsn, "%25") {
		t.Fatalf("expected URI special characters to be escaped, got %q", dsn)
	}
	if !strings.HasSuffix(dsn, "?mode=ro&_pragma=query_only(1)") {
		t.Fatalf("unexpected DSN suffix: %q", dsn)
	}
}

func TestNativeStorePresentRequiresNonEmptyDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "native")
	if nativeStorePresent(dir) {
		t.Fatal("missing dir must not report present")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if nativeStorePresent(dir) {
		t.Fatal("empty dir must not report present")
	}
	if err := os.WriteFile(filepath.Join(dir, "CURRENT"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !nativeStorePresent(dir) {
		t.Fatal("non-empty dir should report present")
	}
}
