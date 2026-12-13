package aiclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCompleteDoesNotRetryOn200ContractError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"completed","output":[]}`))
	}))
	defer srv.Close()

	client, err := New(srv.URL, "test-key", "gpt-test")
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	client.HTTPClient = srv.Client()
	prompt, _ := json.Marshal(map[string]any{
		"query":               map[string]any{"title": "Song"},
		"observed_candidates": []map[string]any{{"id": "c1", "title": "Song"}},
	})
	if _, err := client.Complete(context.Background(), prompt); err == nil {
		t.Fatal("expected contract error")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 call (no retry on 200 contract failure), got %d", calls.Load())
	}
}
