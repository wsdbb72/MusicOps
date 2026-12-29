package listening

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHistorySingleSidedDateRange(t *testing.T) {
	dir := t.TempDir()
	eventsPath := filepath.Join(dir, "events.json")
	raw := `[
		{"play_id":"p3","user_id":"u1","played_at":"2026-12-25T10:00:00+08:00","title":"T3","artist":"A","album":"Al","played_seconds":100,"track_duration_seconds":200,"source":"plex"},
		{"play_id":"p2","user_id":"u1","played_at":"2026-12-15T10:00:00+08:00","title":"T2","artist":"A","album":"Al","played_seconds":100,"track_duration_seconds":200,"source":"plex"},
		{"play_id":"p1","user_id":"u1","played_at":"2026-12-01T10:00:00+08:00","title":"T1","artist":"A","album":"Al","played_seconds":100,"track_duration_seconds":200,"source":"plex"}
	]`
	if err := os.WriteFile(eventsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &EventStore{Path: eventsPath, Now: func() time.Time { return time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC) }}

	// Only from
	resFrom, err := store.History("u1", "2026-12-15", "", "Asia/Shanghai", "", 50, store.Now())
	if err != nil {
		t.Fatalf("from-only History error: %v", err)
	}
	if len(resFrom.Items) != 2 || resFrom.Items[0].PlayID != "p3" || resFrom.Items[1].PlayID != "p2" {
		t.Fatalf("unexpected from-only items: %+v", resFrom.Items)
	}

	// Only to
	resTo, err := store.History("u1", "", "2026-12-15", "Asia/Shanghai", "", 50, store.Now())
	if err != nil {
		t.Fatalf("to-only History error: %v", err)
	}
	if len(resTo.Items) != 2 || resTo.Items[0].PlayID != "p2" || resTo.Items[1].PlayID != "p1" {
		t.Fatalf("unexpected to-only items: %+v", resTo.Items)
	}
}

func TestHistoryEmptyPlayIDPaginationNoLoop(t *testing.T) {
	dir := t.TempDir()
	eventsPath := filepath.Join(dir, "events.json")
	raw := `[
		{"play_id":"","user_id":"u1","played_at":"2026-12-22T12:00:00+08:00","title":"T2","artist":"A","album":"Al","played_seconds":100,"track_duration_seconds":200,"source":"plex"},
		{"play_id":"   ","user_id":"u1","played_at":"2026-12-21T12:00:00+08:00","title":"T1","artist":"A","album":"Al","played_seconds":100,"track_duration_seconds":200,"source":"plex"}
	]`
	if err := os.WriteFile(eventsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	store := &EventStore{Path: eventsPath, Now: func() time.Time { return now }}

	page1, err := store.History("u1", "", "", "Asia/Shanghai", "", 1, now)
	if err != nil {
		t.Fatalf("page1 error: %v", err)
	}
	if len(page1.Items) != 1 || page1.Items[0].Title != "T2" || !page1.Pagination.HasMore || page1.Pagination.NextCursor == nil {
		t.Fatalf("unexpected page1: %+v", page1)
	}

	page2, err := store.History("u1", "", "", "Asia/Shanghai", *page1.Pagination.NextCursor, 1, now)
	if err != nil {
		t.Fatalf("page2 error: %v", err)
	}
	if len(page2.Items) != 1 || page2.Items[0].Title != "T1" || page2.Pagination.HasMore {
		t.Fatalf("unexpected page2 (possible repeat/loop): %+v", page2)
	}
}

func TestServiceDirectBearerAuthAndHistoryErrorCodes(t *testing.T) {
	dir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC) }
	tokens := NewTokenStore(filepath.Join(dir, "tokens.json"), now)
	tok, err := tokens.Issue("u1", "alice", "Alice", true, Profile{UserID: "u1", Username: "alice", DisplayName: "Alice"})
	if err != nil {
		t.Fatal(err)
	}
	eventsPath := filepath.Join(dir, "events.json")
	if err := os.WriteFile(eventsPath, []byte(`[{"play_id":"p1","user_id":"u1","played_at":"2026-12-22T12:00:00+08:00","title":"Song","artist":"Art","album":"Alb","played_seconds":60,"track_duration_seconds":180,"source":"plex"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		Tokens: tokens,
		Events: &EventStore{Path: eventsPath, Now: now},
		Limit:  NewRateLimiter(now),
		Now:    now,
	}

	// 1. Direct Me without pre-populated WithProfile must return authenticated profile
	req := httptest.NewRequest(http.MethodGet, "/v1/open/listening/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	svc.Me(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Me status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var meBody struct {
		OK      bool    `json:"ok"`
		Profile Profile `json:"profile"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &meBody); err != nil || meBody.Profile.UserID != "u1" {
		t.Fatalf("Me returned wrong profile: %s", rec.Body.String())
	}

	// 2. Direct Days without WithProfile must return user's data
	reqDays := httptest.NewRequest(http.MethodGet, "/v1/open/listening/me/days?from=2026-12-22&to=2026-12-22&tz=Asia/Shanghai", nil)
	reqDays.Header.Set("Authorization", "Bearer "+tok)
	recDays := httptest.NewRecorder()
	svc.Days(recDays, reqDays)
	if recDays.Code != http.StatusOK {
		t.Fatalf("Days status = %d, body=%s", recDays.Code, recDays.Body.String())
	}
	var daysBody DayResponse
	if err := json.Unmarshal(recDays.Body.Bytes(), &daysBody); err != nil || daysBody.TotalPlayCount != 1 {
		t.Fatalf("Days expected 1 play, got: %s", recDays.Body.String())
	}

	// 3. Direct History with invalid cursor -> 400 INVALID_REQUEST
	reqBadCursor := httptest.NewRequest(http.MethodGet, "/v1/open/listening/me/history?cursor=not-valid-base64!!!", nil)
	reqBadCursor.Header.Set("Authorization", "Bearer "+tok)
	recBadCursor := httptest.NewRecorder()
	svc.History(recBadCursor, reqBadCursor)
	if recBadCursor.Code != http.StatusBadRequest {
		t.Fatalf("bad cursor status = %d, want 400, body=%s", recBadCursor.Code, recBadCursor.Body.String())
	}

	// 4. Corrupt events store -> 503 UPSTREAM_UNAVAILABLE (not 400 INVALID_REQUEST)
	if err := os.WriteFile(eventsPath, []byte(`{corrupt json`), 0o600); err != nil {
		t.Fatal(err)
	}
	reqCorrupt := httptest.NewRequest(http.MethodGet, "/v1/open/listening/me/history", nil)
	reqCorrupt.Header.Set("Authorization", "Bearer "+tok)
	recCorrupt := httptest.NewRecorder()
	svc.History(recCorrupt, reqCorrupt)
	if recCorrupt.Code != http.StatusServiceUnavailable {
		t.Fatalf("corrupt store status = %d, want 503, body=%s", recCorrupt.Code, recCorrupt.Body.String())
	}
}

func TestIsPrivateHostAndNoRedirect(t *testing.T) {
	allowed := []string{"127.0.0.1", "10.0.0.1", "172.16.5.4", "172.31.255.1", "192.168.1.10", "::1", "fc00::1"}
	for _, h := range allowed {
		if !isPrivateHost(h) {
			t.Errorf("isPrivateHost(%q) = false, want true", h)
		}
	}
	rejected := []string{"10.example.com", "127.attacker.tld", "192.168.evil.com", "172.16.evil.com", "8.8.8.8", "172.32.0.1", "example.com"}
	for _, h := range rejected {
		if isPrivateHost(h) {
			t.Errorf("isPrivateHost(%q) = true, want false", h)
		}
	}

	// Upstream returning 302 must not be followed
	redirected := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"events":[]}`))
	}))
	defer target.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer upstream.Close()

	store := &EventStore{Upstream: upstream.URL, Key: "secret-upstream-key"}
	if _, err := store.readUpstream(); err == nil {
		t.Fatal("expected error on 302 redirect, got nil")
	}
	if redirected {
		t.Fatal("upstream client followed HTTP redirect")
	}
}
