package qbittorrent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoginBanned403BodyTruncated(t *testing.T) {
	huge := "Your IP is banned: " + strings.Repeat("x", 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(huge))
	}))
	defer srv.Close()

	client, err := NewClient(Config{BaseURL: srv.URL, Username: "admin", Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	err = client.Login(context.Background())
	if !errors.Is(err, ErrBanned) {
		t.Fatalf("expected ErrBanned, got %v", err)
	}
	if len(err.Error()) > 300 {
		t.Fatalf("expected truncated error, got len=%d", len(err.Error()))
	}
	if !strings.HasSuffix(err.Error(), "...") {
		t.Fatalf("expected ellipsis suffix, got %q", err.Error())
	}
}
