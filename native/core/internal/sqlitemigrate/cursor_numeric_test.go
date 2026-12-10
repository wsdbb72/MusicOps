package sqlitemigrate

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	_ "modernc.org/sqlite"
)

func TestResumeNumericPrimaryKeyCursorDoesNotSkipRows(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err = db.Exec(`PRAGMA user_version = 2; CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT);`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	for i := 1; i <= 120; i++ {
		if _, err = db.Exec(`INSERT INTO items (id, name) VALUES (?, ?)`, i, "item"); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	engine, err := dataengine.Open(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	defer engine.Close()

	// Pause at cursor PK="9" where lexicographical comparison "10" <= "9" previously skipped rows 10..89.
	paused, err := importSource(engine, dbPath, 9)
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("expected ErrPaused, got %v", err)
	}
	if paused.Rows != 9 {
		t.Fatalf("expected 9 rows before pause, got %d", paused.Rows)
	}

	report, err := Import(engine, dbPath)
	if err != nil {
		t.Fatalf("resume import: %v", err)
	}
	if !report.Resumed {
		t.Fatalf("expected Resumed=true")
	}
	if report.Rows != 120 {
		t.Fatalf("expected all 120 rows imported after resume, got %d", report.Rows)
	}
	if report.Tables["items"] != 120 {
		t.Fatalf("expected items table count 120, got %d", report.Tables["items"])
	}
}
