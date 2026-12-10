package livemigrate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestRollbackCleansPartialMigratedRecordsWithoutReceipt(t *testing.T) {
	dir := t.TempDir()
	engine, err := dataengine.Open(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	defer engine.Close()

	libraryDir := filepath.Join(dir, "library")
	if err := os.MkdirAll(libraryDir, 0o700); err != nil {
		t.Fatalf("mkdir library: %v", err)
	}
	audioPath := filepath.Join(libraryDir, "track.flac")
	if err := os.WriteFile(audioPath, []byte("fLaC"), 0o600); err != nil {
		t.Fatalf("write dummy audio: %v", err)
	}

	ok, err := audiorelease.IndexExisting(engine, audiorelease.Existing{
		RequestID:  "file-partial-1",
		RootID:     "alb-partial-1",
		Track:      1,
		Path:       audioPath,
		Library:    libraryDir,
		Format:     "flac",
		SourceName: "migrated",
	})
	if err != nil || !ok {
		t.Fatalf("index partial migrated file: ok=%v err=%v", ok, err)
	}

	// Rollback without receipt should clean the partial migrated live data.
	if err := Rollback(engine, nil, nil); err != nil {
		t.Fatalf("Rollback on partial migrated state failed: %v", err)
	}
	entries, err := audiorelease.List(engine)
	if err != nil {
		t.Fatalf("list after rollback: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 migrated entries after partial rollback, got %d", len(entries))
	}

	// Second rollback with nothing left should report missing receipt.
	if err := Rollback(engine, nil, nil); err == nil {
		t.Fatalf("expected error when neither receipt nor partial migrated data exists")
	}
}
