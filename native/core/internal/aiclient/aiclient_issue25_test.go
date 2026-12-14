package aiclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestIssue25_L14_SuggestAliasDoesNotRetryOn200ContractFailure(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"output_text":"not-valid-json"}`))
	}))
	defer srv.Close()

	client, err := New(srv.URL, "gpt-test", "sk-test")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	client.HTTPClient = srv.Client()
	_, err = client.SuggestAlias(context.Background(), AliasRequest{Title: "Song", Artist: "Artist", Query: "Artist Song"})
	if err == nil {
		t.Fatal("expected contract error")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 call on 200 contract failure (no retry), got %d", got)
	}
}

func TestIssue25_L14_SuggestAliasRetriesOnSchema400Rejection(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"json_schema unsupported"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"output":[{"type":"message","content":[{"type":"output_text","text":"{\"query\":\"Song\",\"artist\":\"Artist\",\"aliases\":[\"Alt\"],\"confidence\":0.9,\"reason\":\"ok\"}"}]}]}`))
	}))
	defer srv.Close()

	client, err := New(srv.URL, "gpt-test", "sk-test")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	client.HTTPClient = srv.Client()
	got, err := client.SuggestAlias(context.Background(), AliasRequest{Title: "Song", Artist: "Artist", Query: "Artist Song"})
	if err != nil {
		t.Fatalf("expected fallback retry to succeed, got %v", err)
	}
	if calls.Load() != 2 || got.Query != "Song" {
		t.Fatalf("expected 2 calls and Song query, got calls=%d suggestion=%+v", calls.Load(), got)
	}
}
