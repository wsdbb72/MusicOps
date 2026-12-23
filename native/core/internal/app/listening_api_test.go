package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListeningPersonalTokenHTTPEndpoints(t *testing.T) {
	listeningMu.Lock()
	previous := listeningInstance
	listeningInstance = nil
	listeningMu.Unlock()
	t.Cleanup(func() {
		listeningMu.Lock()
		listeningInstance = previous
		listeningMu.Unlock()
	})

	dir := t.TempDir()
	events := `[{"play_id":"p2","user_id":"u_1","played_at":"2026-12-22T23:30:00+08:00","title":"B","artist":"Y","album":"A2","played_seconds":120,"track_duration_seconds":200,"artwork_key":"` + strings.Repeat("a", 64) + `","source":"plex"}]`
	eventsPath := filepath.Join(dir, "events.json")
	if err := os.WriteFile(eventsPath, []byte(events), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUSICOPS_LISTENING_EVENTS_PATH", eventsPath)
	a := newApp(t)
	a.Dir = dir
	h := a.Handler()

	call := func(method, path string, body string, basic, bearer bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if basic {
			req.SetBasicAuth("musicops", "test-password-16b")
		}
		if bearer {
			req.Header.Set("Authorization", "Bearer "+issuedToken)
		}
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	iw := call(http.MethodPost, "/v1/open/listening/tokens",
		`{"user_id":"u_1","username":"alice","display_name":"Alice","rotate":true}`, true, false)
	if iw.Code != http.StatusOK {
		t.Fatalf("issue failed: %d %s", iw.Code, iw.Body.String())
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(iw.Body.Bytes(), &issued); err != nil || !strings.HasPrefix(issued.Token, "mops_") {
		t.Fatalf("bad issue body: %s", iw.Body.String())
	}
	issuedToken = issued.Token

	if w := call(http.MethodGet, "/v1/open/listening/me", "", false, true); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"user_id":"u_1"`) {
		t.Fatalf("me failed: %d %s", w.Code, w.Body.String())
	}
	if w := call(http.MethodGet, "/v1/open/listening/me/days?from=2026-12-22&to=2026-12-22", "", false, true); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"duration_seconds":120`) {
		t.Fatalf("days failed: %d %s", w.Code, w.Body.String())
	}
	if w := call(http.MethodGet, "/v1/open/listening/me/history?limit=1", "", false, true); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"play_id":"p2"`) {
		t.Fatalf("history failed: %d %s", w.Code, w.Body.String())
	}
	if w := call(http.MethodGet, "/v1/open/listening/me", "", false, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("missing bearer must be 401: %d %s", w.Code, w.Body.String())
	}
	if w := call(http.MethodGet, "/v1/open/listening/me", "", true, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("admin basic must not access personal endpoint: %d %s", w.Code, w.Body.String())
	}
	if w := call(http.MethodGet, "/v1/jobs", "", false, true); w.Code != http.StatusUnauthorized {
		t.Fatalf("personal token must not access admin endpoints: %d %s", w.Code, w.Body.String())
	}
	if w := call(http.MethodDelete, "/v1/open/listening/tokens/u_1", "", true, false); w.Code != http.StatusOK {
		t.Fatalf("revoke failed: %d %s", w.Code, w.Body.String())
	}
	if w := call(http.MethodGet, "/v1/open/listening/me", "", false, true); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token must be 401: %d %s", w.Code, w.Body.String())
	}
}

var issuedToken string
