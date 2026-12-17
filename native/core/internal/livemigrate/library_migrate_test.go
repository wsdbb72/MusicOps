package livemigrate

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestImportLibraryUsesMetadataOnlyAndSkipsMissingOrUnsupported(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "old.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE library_files (payload TEXT)`); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(dir, "library")
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(lib, "track.flac")
	if err := os.WriteFile(good, []byte("fLaC-audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	unsupported := filepath.Join(lib, "cover.txt")
	if err := os.WriteFile(unsupported, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(lib, "gone.flac")
	for i, p := range []string{good, missing, unsupported} {
		payload, _ := json.Marshal(map[string]any{
			"path": p, "albumartist": "Artist", "artist": "Artist", "album": "Album", "tracknumber": i + 1,
		})
		if _, err := db.Exec(`INSERT INTO library_files(payload) VALUES (?)`, string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	engine, err := dataengine.Open(filepath.Join(dir, "engine"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	files, count, notes, err := importLibrary(engine, db, lib)
	if err != nil {
		t.Fatalf("importLibrary failed on isolated bad rows: %v", err)
	}
	if count != 1 || len(files) != 1 {
		t.Fatalf("count=%d files=%+v, want 1", count, files)
	}
	if len(notes) < 2 || !strings.Contains(strings.Join(notes, "\n"), missing) || !strings.Contains(strings.Join(notes, "\n"), unsupported) {
		t.Fatalf("skipped rows were not recorded in notes: %v", notes)
	}
	entries, err := audiorelease.List(engine)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].SHA256 != "" || !entries[0].HasIndexedStat() {
		t.Fatalf("migration did not use metadata-only snapshot: %+v", entries)
	}
}

func TestImportLibrarySkipsRecordConflictAndRecordsNote(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "old.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE library_files (payload TEXT)`); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(dir, "library")
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(lib, "bad.flac")
	good := filepath.Join(lib, "good.flac")
	for _, p := range []string{bad, good} {
		if err := os.WriteFile(p, []byte("fLaC-audio"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	engine, err := dataengine.Open(filepath.Join(dir, "engine"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	// 为坏条目预置损坏的 release 记录：IndexExisting 会返回 ErrConflict，
	// 迁移应跳过该条并记入 Notes，而不是中止整次迁移。
	badRequest := safeID("file-", bad, 80)
	if ok, err := engine.CompareAndSwap(
		[]dataengine.Condition{{Key: []byte("library/audio/" + badRequest), Absent: true}},
		[]dataengine.Mutation{{Key: []byte("library/audio/" + badRequest), Value: []byte("{corrupt")}},
	); err != nil || !ok {
		t.Fatalf("seed corrupt record ok=%v err=%v", ok, err)
	}
	for i, p := range []string{bad, good} {
		payload, _ := json.Marshal(map[string]any{
			"path": p, "albumartist": "Artist", "artist": "Artist", "album": "Album", "tracknumber": i + 1,
		})
		if _, err := db.Exec(`INSERT INTO library_files(payload) VALUES (?)`, string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	files, count, notes, err := importLibrary(engine, db, lib)
	if err != nil {
		t.Fatalf("importLibrary aborted on per-record conflict: %v", err)
	}
	if count != 1 || len(files) != 1 {
		t.Fatalf("count=%d files=%+v, want 1", count, files)
	}
	if !strings.Contains(strings.Join(notes, "\n"), bad) {
		t.Fatalf("conflict record not recorded in notes: %v", notes)
	}
	entries, err := audiorelease.List(engine)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || filepath.Join(lib, entries[0].File) != good {
		t.Fatalf("good record not imported after conflict skip: %+v", entries)
	}
}

func TestLibraryDirReportsMalformedConfigPayload(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "bad.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE config_versions (id TEXT, payload TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO config_versions(id, payload) VALUES ('1', 'not-json')`); err != nil {
		t.Fatal(err)
	}
	if _, err := libraryDir(db); err == nil {
		t.Fatal("libraryDir swallowed malformed config payload error")
	}
}
