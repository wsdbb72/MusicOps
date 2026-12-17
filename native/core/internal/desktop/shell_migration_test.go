//go:build windows || darwin

package desktop

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileMigrationFailureLogsAndDoesNotAbort(t *testing.T) {
	profile := t.TempDir()
	state := filepath.Join(profile, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "musicops.sqlite"), []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	migrateProfileBestEffort(profile, log.New(&buf, "", 0))
	if !strings.Contains(buf.String(), "profile migration failed") {
		t.Fatalf("migration failure was not logged: %q", buf.String())
	}
}
