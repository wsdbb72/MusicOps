package qobuz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCrossHostRedirectStripsAuthToken(t *testing.T) {
	var leakedToken string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedToken = r.Header.Get("X-User-Auth-Token")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/next", http.StatusFound)
	}))
	defer origin.Close()

	client := NewClient(Config{HTTPClient: origin.Client()})
	_, status, err := client.getBytes(context.Background(), origin.URL+"/start", map[string]string{
		"X-User-Auth-Token": "secret-qobuz-token",
	}, 1024)
	if err != nil || status != http.StatusOK {
		t.Fatalf("unexpected error=%v status=%d", err, status)
	}
	if leakedToken != "" {
		t.Fatalf("expected X-User-Auth-Token stripped on cross-host redirect, got %q", leakedToken)
	}
}
