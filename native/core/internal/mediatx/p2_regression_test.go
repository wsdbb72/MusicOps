package mediatx

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestPublishReplaceRecoversWhenOldFileLeftInHold(t *testing.T) {
	dir := t.TempDir()
	engine, err := dataengine.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	roots := Roots{
		Parent:   dir,
		Incoming: filepath.Join(dir, "incoming"),
		Work:     filepath.Join(dir, "work"),
		Library:  filepath.Join(dir, "library"),
		Backup:   filepath.Join(dir, "backup"),
	}
	store, err := New(engine, roots)
	if err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(roots.Library, "01-song.flac")
	if err := os.MkdirAll(roots.Library, 0o700); err != nil {
		t.Fatal(err)
	}
	oldBytes := []byte("old-audio-payload")
	if err := os.WriteFile(dest, oldBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	reqID := "replace-recover-1"
	newBytes := []byte("new-audio-payload")
	if _, err := store.Stage(Request{
		RequestID: reqID, Name: "01-song.flac", Content: newBytes, Replace: true, Synthetic: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 模拟上一次 Replace 在 os.Rename(dest, hold) 之后、os.Rename(temp, dest) 之前中断。
	hold := filepath.Join(roots.Library, ".musicops-"+reqID+".restore")
	if err := os.Rename(dest, hold); err != nil {
		t.Fatal(err)
	}

	res, err := store.Publish(reqID)
	if err != nil {
		t.Fatalf("Publish should self-heal when previous file is in hold, got: %v", err)
	}
	if res.State != "published" {
		t.Fatalf("state = %q, want published", res.State)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != string(newBytes) {
		t.Fatalf("dest content = %q err=%v, want %q", string(got), err, string(newBytes))
	}
	if _, err := store.Rollback(reqID); err != nil {
		t.Fatalf("Rollback after self-healed publish failed: %v", err)
	}
	restored, err := os.ReadFile(dest)
	if err != nil || string(restored) != string(oldBytes) {
		t.Fatalf("restored content = %q err=%v, want %q", string(restored), err, string(oldBytes))
	}
}
