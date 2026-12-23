package listening

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fixedNow() time.Time { return time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC) }

func TestTokenStoreOnlyPersistsHashAndRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	store := NewTokenStore(path, fixedNow)
	tok, err := store.Issue("u_1", "alice", "Alice", false, Profile{Timezone: "Asia/Shanghai", Sources: []string{"navidrome", "plex"}})
	if err != nil {
		t.Fatal(err)
	}
	if !ValidTokenFormat(tok) || !strings.HasPrefix(tok, TokenPrefix) {
		t.Fatalf("unexpected token format")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), tok) {
		t.Fatal("plaintext token persisted")
	}
	if !strings.Contains(string(raw), HashToken(tok)) {
		t.Fatal("SHA-256 digest missing")
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("unexpected token file mode: %v %v", info, err)
		}
	}
	prof, uid, ok := store.Authenticate(tok)
	if !ok || uid != "u_1" || prof.Username != "alice" {
		t.Fatalf("authenticate failed: %v %q %v", prof, uid, ok)
	}
	if _, err := store.Issue("u_1", "alice", "Alice", false, Profile{}); err == nil {
		t.Fatal("duplicate issue should require rotate")
	}
	rotated, err := store.Issue("u_1", "alice", "Alice", true, Profile{})
	if err != nil || rotated == tok {
		t.Fatalf("rotation failed: %v", err)
	}
	if _, _, ok := store.Authenticate(tok); ok {
		t.Fatal("old token still valid after rotation")
	}
	if revoked, err := store.Revoke("u_1"); err != nil || !revoked {
		t.Fatalf("revoke failed: %v %v", revoked, err)
	}
	if _, _, ok := store.Authenticate(rotated); ok {
		t.Fatal("token still valid after revoke")
	}
}

func TestDaysAndHistoryWithTimezoneCursorAndSafeArtwork(t *testing.T) {
	store := &EventStore{Now: fixedNow}
	events := []Event{
		{PlayID: "p2", UserID: "u_1", PlayedAt: "2026-12-22T23:30:00+08:00", Title: "B", Artist: "Y", Album: "A2", PlayedSeconds: 120, TrackDurationSeconds: 200, ArtworkKey: strings.Repeat("a", 64), Source: "plex"},
		{PlayID: "p1", UserID: "u_1", PlayedAt: "2026-12-22T21:00:00+08:00", Title: "A", Artist: "X", Album: "A1", PlayedSeconds: 269, TrackDurationSeconds: 269, ArtworkKey: "https://internal.example/token?x=secret", Source: "navidrome"},
		{PlayID: "p3", UserID: "u_2", PlayedAt: "2026-12-22T21:00:00+08:00", Title: "Other", PlayedSeconds: 999},
	}
	raw, _ := json.Marshal(events)
	path := filepath.Join(t.TempDir(), "events.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store.Path = path
	days, err := store.Days("u_1", "2026-12-21", "2026-12-23", "Asia/Shanghai", fixedNow())
	if err != nil {
		t.Fatal(err)
	}
	if days.Timezone != "Asia/Shanghai" || len(days.Days) != 3 {
		t.Fatalf("unexpected days: %+v", days)
	}
	if days.Days[0].DurationSeconds != 0 || days.Days[0].Finalized != true {
		t.Fatalf("empty day wrong: %+v", days.Days[0])
	}
	if days.Days[1].DurationSeconds != 389 || days.Days[1].PlayCount != 2 || days.Days[1].Finalized != true {
		t.Fatalf("settled day wrong: %+v", days.Days[1])
	}
	if days.Days[2].Finalized != false {
		t.Fatalf("current day should be unfinalized: %+v", days.Days[2])
	}
	if days.TotalDurationSeconds != 389 || days.TotalPlayCount != 2 {
		t.Fatalf("totals wrong: %+v", days)
	}
	hist, err := store.History("u_1", "", "", "", "", 1, fixedNow())
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Items) != 1 || hist.Items[0].PlayID != "p2" || !hist.Pagination.HasMore || hist.Pagination.NextCursor == nil {
		t.Fatalf("history page1 wrong: %+v", hist)
	}
	if hist.Items[0].ArtworkURL != "/v1/media/artwork/"+strings.Repeat("a", 64)+".jpg" {
		t.Fatalf("unsafe artwork: %q", hist.Items[0].ArtworkURL)
	}
	hist2, err := store.History("u_1", "", "", "", *hist.Pagination.NextCursor, 1, fixedNow())
	if err != nil || len(hist2.Items) != 1 || hist2.Items[0].PlayID != "p1" || hist2.Pagination.HasMore {
		t.Fatalf("history page2 wrong: %+v %v", hist2, err)
	}
	if hist2.Items[0].ArtworkURL != "" {
		t.Fatalf("unsafe artwork not stripped: %q", hist2.Items[0].ArtworkURL)
	}
}

func TestHTTPHandlersAuthValidationAndRateLimit(t *testing.T) {
	now := fixedNow
	tokens := NewTokenStore(filepath.Join(t.TempDir(), "tokens.json"), now)
	svc := &Service{Tokens: tokens, Events: &EventStore{Path: filepath.Join(t.TempDir(), "events.json"), Now: now}, Limit: NewRateLimiter(now), Now: now}
	tok, err := tokens.Issue("u_1", "alice", "Alice", false, Profile{})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		switch req.URL.Path {
		case "/v1/open/listening/me":
			svc.Me(w, req)
		case "/v1/open/listening/me/days":
			svc.Days(w, req)
		case "/v1/open/listening/me/history":
			svc.History(w, req)
		}
		return w
	}
	if w := call("GET", "/v1/open/listening/me", ""); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "AUTH_REQUIRED") {
		t.Fatalf("missing auth: %d %s", w.Code, w.Body.String())
	}
	if w := call("GET", "/v1/open/listening/me/days?from=2026-12-20&to=2026-12-22", tok); w.Code != http.StatusOK {
		t.Fatalf("days failed: %d %s", w.Code, w.Body.String())
	}
	if w := call("GET", "/v1/open/listening/me/days?from=2026-12-23&to=2026-12-20", tok); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_REQUEST") {
		t.Fatalf("invalid range: %d %s", w.Code, w.Body.String())
	}
	if w := call("GET", "/v1/open/listening/me/days?from=2026-01-01&to=2027-06-01", tok); w.Code != http.StatusBadRequest {
		t.Fatalf("range over 366 days: %d %s", w.Code, w.Body.String())
	}
	if w := call("GET", "/v1/open/listening/me/history?limit=201", tok); w.Code != http.StatusBadRequest {
		t.Fatalf("limit out of range: %d %s", w.Code, w.Body.String())
	}
	if w := call("GET", "/v1/open/listening/me/history?cursor=bad", tok); w.Code != http.StatusBadRequest {
		t.Fatalf("bad cursor: %d %s", w.Code, w.Body.String())
	}
	for i := 0; i < RateLimitRequests; i++ {
		call("GET", "/v1/open/listening/me", tok)
	}
	w := call("GET", "/v1/open/listening/me", tok)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("rate limit missing: %d %s", w.Code, w.Body.String())
	}
}
