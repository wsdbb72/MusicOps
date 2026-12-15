package smoke

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func issue26Runner(t *testing.T, payload string) *runner {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	return &runner{ctx: context.Background(), baseURL: server.URL, client: server.Client()}
}

func TestIssue26_R4_MissingProtocolFieldsFailSmokeChecks(t *testing.T) {
	r := issue26Runner(t, `{"ok":true,"python":false}`)
	if err := r.checkJobsEmpty(); err == nil {
		t.Fatal("missing jobs field was accepted")
	}
	r = issue26Runner(t, `{"ok":true,"python":false,"jobs":"wrong"}`)
	if err := r.checkJobsEmpty(); err == nil {
		t.Fatal("wrong jobs type was accepted")
	}
	r = issue26Runner(t, `{"ok":true}`)
	if err := r.checkLibraryEmpty(); err == nil {
		t.Fatal("missing count field was accepted")
	}
	r = issue26Runner(t, `{"ok":true,"count":"0"}`)
	if err := r.checkDuplicatesEmpty(); err == nil {
		t.Fatal("wrong count type was accepted")
	}
	r = issue26Runner(t, `{"ok":true,"python":false,"jobs":[]}`)
	if err := r.checkJobsEmpty(); err != nil {
		t.Fatal(err)
	}
}

func TestIssue26_R4_TranscodeReceiptMustMatchOutputFileHash(t *testing.T) {
	stateDir := t.TempDir()
	out := filepath.Join(stateDir, "out.flac")
	if err := os.WriteFile(out, []byte("actual audio bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong := strings.Repeat("0", 64)
	receiptBytes, err := json.Marshal(map[string]any{
		"ok": true,
		"receipts": []any{map[string]any{
			"request_id": "smoke-tc-1",
			"sha256":     wrong,
			"pcm_sha256": wrong,
			"output":     out,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	receipt := string(receiptBytes)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		_, _ = w.Write([]byte(receipt))
	}))
	t.Cleanup(server.Close)
	r := &runner{ctx: context.Background(), baseURL: server.URL, client: server.Client()}
	if err := r.checkTranscode(stateDir); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}
}

func TestIssue26_R4_ValidSHA256Helper(t *testing.T) {
	if validSHA256Hex("") || validSHA256Hex(strings.Repeat("z", 64)) || validSHA256Hex("abc") {
		t.Fatal("invalid hash accepted")
	}
	if !validSHA256Hex(strings.Repeat("a", 64)) {
		t.Fatal("valid hash rejected")
	}
}
