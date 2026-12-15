package musicservers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReviewFix_OriginValidatorsRejectForceQueryAndEmptyFragment(t *testing.T) {
	bad := []string{
		"http://localhost:32400?",
		"http://localhost:32400#",
		"http://localhost:32400?#",
		"https://plex.example.com?",
		"https://plex.example.com#",
	}
	for _, raw := range bad {
		if err := ValidatePlexURL(raw); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("ValidatePlexURL(%q) = %v, want ErrInvalidInput", raw, err)
		}
	}
	navBad := []string{
		"http://localhost:4533?",
		"http://localhost:4533#",
		"http://localhost:4533?#",
		"https://navidrome.example.com?",
	}
	for _, raw := range navBad {
		if err := ValidateNavidromeURL(raw); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("ValidateNavidromeURL(%q) = %v, want ErrInvalidInput", raw, err)
		}
	}
}

func TestReviewFix_NavidromeAuthErrorCodeMapsAuthFailed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"subsonic-response": map[string]any{
				"status":  "failed",
				"version": "1.16.1",
				"error":   map[string]any{"code": 40, "message": "Wrong username or password"},
			},
		})
	}))
	defer server.Close()
	if err := NavidromePing(context.Background(), server.URL, "alice", "wrong"); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("subsonic code 40: err=%v, want ErrAuthFailed", err)
	}

	unauthorized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer unauthorized.Close()
	err := NavidromePing(context.Background(), unauthorized.URL, "alice", "wrong")
	if !errors.Is(err, ErrAuthFailed) || !errors.Is(err, ErrAccessBlocked) {
		t.Fatalf("HTTP 401: err=%v, want both ErrAuthFailed and ErrAccessBlocked", err)
	}
}
