package audiorelease

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestIssue25_L15_RemoveIndexedDeletesPathAlbumIndex(t *testing.T) {
	dir := t.TempDir()
	engine, err := dataengine.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer engine.Close()

	lib := filepath.Join(dir, "library")
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	audioPath := filepath.Join(lib, "track.flac")
	if err := os.WriteFile(audioPath, []byte("fLaCtest"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok, err := IndexExisting(engine, Existing{
		RequestID: "req-l15", RootID: "alb-l15", Track: 1,
		Path: audioPath, Library: lib, Format: "flac", SourceName: "migrated",
	})
	if err != nil || !ok {
		t.Fatalf("IndexExisting: ok=%v err=%v", ok, err)
	}
	// M3: LookupIndexedTrack finds the existing indexed track
	foundTrack, found, err := LookupIndexedTrack(engine, "req-l15", "alb-l15", audioPath, "migrated", 1, 20)
	if err != nil || !found || foundTrack != 1 {
		t.Fatalf("LookupIndexedTrack: track=%d found=%v err=%v", foundTrack, found, err)
	}
	if err := RemoveIndexed(engine, "req-l15", "alb-l15", 1); err != nil {
		t.Fatalf("RemoveIndexed: %v", err)
	}
	if _, relFound, err := readRaw(engine, pathReleaseIndexKey(audioPath, "req-l15")); err != nil || relFound {
		t.Fatalf("expected pathReleaseIndexKey removed, found=%v err=%v", relFound, err)
	}
	if _, albFound, err := readRaw(engine, pathAlbumIndexKey(audioPath, "req-l15", albumKey("alb-l15", 1))); err != nil || albFound {
		t.Fatalf("expected pathAlbumIndexKey removed, found=%v err=%v", albFound, err)
	}
}
