package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestDuplicateRestoreReturnsErrorWhenReceiptCASLoses(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})

	from := filepath.Join(library, "Artist", "Album", "02 Song.wav")
	quarantine := filepath.Join(application.Dir, "quarantine", "merge-cas", "Artist", "Album", "02 Song.wav")
	if err := os.MkdirAll(filepath.Dir(quarantine), 0o700); err != nil {
		t.Fatal(err)
	}
	body := []byte("restorable audio bytes")
	if err := os.WriteFile(quarantine, body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	mergeID := "merge-cas-conflict"
	receipt := mergeReceipt{
		MergeID: mergeID,
		GroupID: "group-" + mergeID,
		Moved:   []mergeMove{{From: from, Quarantine: quarantine, SHA256: hex.EncodeToString(sum[:])}},
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := application.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: mergeReceiptKey(mergeID), Absent: true}},
		[]dataengine.Mutation{{Key: mergeReceiptKey(mergeID), Value: encoded}},
	); err != nil || !ok {
		t.Fatalf("seed receipt ok=%v err=%v", ok, err)
	}

	previous := mergeReceiptCompareAndSwap
	mergeReceiptCompareAndSwap = func(*dataengine.Engine, []dataengine.Condition, []dataengine.Mutation) (bool, error) {
		return false, nil
	}
	t.Cleanup(func() { mergeReceiptCompareAndSwap = previous })

	code, decoded := mediaPost(t, application, "/v1/library/duplicates/restore", map[string]any{"merge_id": mergeID})
	if code != http.StatusServiceUnavailable || decoded["ok"] != false {
		t.Fatalf("restore with conflicting receipt CAS: code=%d body=%v", code, decoded)
	}
	stored, found, err := application.readMergeReceipt(mergeID)
	if err != nil || !found || stored.Restored {
		t.Fatalf("receipt unexpectedly marked restored: found=%v restored=%v err=%v", found, stored.Restored, err)
	}
}
