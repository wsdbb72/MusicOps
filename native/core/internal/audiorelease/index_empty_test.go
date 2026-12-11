package audiorelease

import (
	"os"
	"path/filepath"
	"testing"
)

// Issue #12 P2: a zero-byte file used to be indexed as a verified publication;
// every empty file shares one digest, so Verify would always pass. It must be
// skipped without failing the surrounding scan or migration.
func TestIndexExistingSkipsEmptyFile(t *testing.T) {
	engine, _, library := openRelease(t)
	path := filepath.Join(library, "Empty Artist", "Empty Album", "01 empty.flac")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, metadataOnly := range []bool{false, true} {
		ok, err := IndexExisting(engine, Existing{
			RequestID: "rel-empty", RootID: "root-empty", Track: 1, Path: path,
			Library: library, Format: "flac", SourceName: "migrated", MetadataOnly: metadataOnly,
		})
		if err != nil || ok {
			t.Fatalf("metadataOnly=%v: empty file result ok=%v err=%v", metadataOnly, ok, err)
		}
	}
	if entries, err := List(engine); err != nil || len(entries) != 0 {
		t.Fatalf("empty file left a record: %+v err=%v", entries, err)
	}
}

func TestIndexSnapshotsSkipsEmptyFileWithoutFailing(t *testing.T) {
	engine, _, library := openRelease(t)
	empty := filepath.Join(library, "Artist", "Album", "01 empty.flac")
	real := filepath.Join(library, "Artist", "Album", "02 real.flac")
	if err := os.MkdirAll(filepath.Dir(empty), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, wav(32), 0o600); err != nil {
		t.Fatal(err)
	}
	added, err := IndexSnapshots(engine, []Existing{
		{RequestID: "snap-empty", RootID: "root-snap", Track: 1, Path: empty, Library: library, Format: "flac"},
		{RequestID: "snap-real", RootID: "root-snap", Track: 2, Path: real, Library: library, Format: "wav"},
	})
	if err != nil {
		t.Fatalf("batch aborted on an empty file: %v", err)
	}
	if added != 1 {
		t.Fatalf("added = %d, want 1 (the empty file must be skipped)", added)
	}
	entries, err := List(engine)
	if err != nil || len(entries) != 1 || entries[0].RequestID != "snap-real" {
		t.Fatalf("entries = %+v err=%v", entries, err)
	}
}
