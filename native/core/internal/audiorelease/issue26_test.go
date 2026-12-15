package audiorelease

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestIssue26_R2_RelocateRemovesOldPathIndexes(t *testing.T) {
	engine, incoming, library := openRelease(t)
	writeSource(t, incoming, "song.wav", wav(16))
	got, err := Release(context.Background(), engine, sample(incoming, library, "song.wav"))
	if err != nil || !got.LibraryPublished {
		t.Fatal(got, err)
	}
	published := filepath.Join(library, "Artist", "Album", "01 Title.wav")
	moved := filepath.Join(library, "Artist", "Album", "01 Title (moved).wav")
	if err := os.Rename(published, moved); err != nil {
		t.Fatal(err)
	}
	if err := Relocate(engine, "rel-1", moved); err != nil {
		t.Fatal(err)
	}
	if _, found, err := readRaw(engine, pathReleaseIndexKey(published, "rel-1")); err != nil || found {
		t.Fatalf("old release path index remained: found=%v err=%v", found, err)
	}
	if _, found, err := readRaw(engine, pathAlbumIndexKey(published, "rel-1", albumKey("rel-1", 1))); err != nil || found {
		t.Fatalf("old album path index remained: found=%v err=%v", found, err)
	}
	if _, found, err := readRaw(engine, pathReleaseIndexKey(moved, "rel-1")); err != nil || !found {
		t.Fatalf("new release path index missing: found=%v err=%v", found, err)
	}
}

func TestIssue26_R2_ReplaceAndPruneRemoveOldPathIndexes(t *testing.T) {
	engine, err := dataengine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	library := filepath.Join(t.TempDir(), "library")
	if err := os.MkdirAll(library, 0o700); err != nil {
		t.Fatal(err)
	}
	wavPath := filepath.Join(library, "01 Track.wav")
	flacPath := filepath.Join(library, "01 Track.flac")
	if err := os.WriteFile(wavPath, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flacPath, []byte("flac"), 0o600); err != nil {
		t.Fatal(err)
	}
	const root = "alb-r2"
	if added, err := IndexExisting(engine, Existing{
		RequestID: "old-req", RootID: root, Track: 1, Path: wavPath, Library: library,
		Format: "wav", SourceName: "wav-convert",
	}); err != nil || !added {
		t.Fatal(added, err)
	}
	if added, err := IndexExisting(engine, Existing{
		RequestID: "new-req", RootID: root, Track: 1, Path: flacPath, Library: library,
		Format: "flac", SourceName: "wav-convert",
	}); err != nil || !added {
		t.Fatal(added, err)
	}
	if _, found, err := readRaw(engine, pathReleaseIndexKey(wavPath, "old-req")); err != nil || found {
		t.Fatalf("replaced record old path release index remained: found=%v err=%v", found, err)
	}
	if _, found, err := readRaw(engine, pathAlbumIndexKey(wavPath, "old-req", albumKey(root, 1))); err != nil || found {
		t.Fatalf("replaced record old path album index remained: found=%v err=%v", found, err)
	}
	if err := os.Remove(flacPath); err != nil {
		t.Fatal(err)
	}
	if pruned, err := PruneMissingIndexed(engine, library); err != nil || pruned != 1 {
		t.Fatalf("pruned=%d err=%v", pruned, err)
	}
	if _, found, err := readRaw(engine, pathReleaseIndexKey(flacPath, "new-req")); err != nil || found {
		t.Fatalf("pruned record path release index remained: found=%v err=%v", found, err)
	}
	if _, found, err := readRaw(engine, pathAlbumIndexKey(flacPath, "new-req", albumKey(root, 1))); err != nil || found {
		t.Fatalf("pruned record path album index remained: found=%v err=%v", found, err)
	}
}
