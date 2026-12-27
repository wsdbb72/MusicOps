package sqlitemigrate

import (
	"path/filepath"
	"testing"
)

func TestImportAndProjectVerifiedReplaySkipFullRescan(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "musicops.sqlite")
	createLegacy(t, source, 2)
	engine := openEngine(t)

	imported, err := Import(engine, source)
	if err != nil || !imported.Verified || imported.Replayed {
		t.Fatalf("initial import: %+v err=%v", imported, err)
	}
	projected, err := Project(engine, 0)
	if err != nil || !projected.Verified || projected.Replayed {
		t.Fatalf("initial project: %+v err=%v", projected, err)
	}

	replayedImport, err := Import(engine, source)
	if err != nil || !replayedImport.Replayed || !replayedImport.Verified || replayedImport.Rows != imported.Rows {
		t.Fatalf("replayed import: %+v err=%v", replayedImport, err)
	}
	replayedProject, err := Project(engine, 0)
	if err != nil || !replayedProject.Replayed || !replayedProject.Verified || replayedProject.Rows != projected.Rows {
		t.Fatalf("replayed project: %+v err=%v", replayedProject, err)
	}

	// Explicit Verify still runs full verification cleanly.
	verified, err := Verify(engine, source)
	if err != nil || !verified.Verified || verified.Rows != imported.Rows {
		t.Fatalf("explicit verify: %+v err=%v", verified, err)
	}
}
