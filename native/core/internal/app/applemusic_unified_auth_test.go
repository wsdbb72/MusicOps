package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type unifiedFakeWrapper struct {
	server *httptest.Server
	cookie string
}

func newUnifiedFakeWrapper(t *testing.T, cookie string) *unifiedFakeWrapper {
	t.Helper()
	f := &unifiedFakeWrapper{cookie: cookie}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			http.NotFound(w, r)
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/info":
			_, _ = w.Write([]byte(`{"version":"1.0.1","protocol_version":1,"profile":"apple-music-1109-x86_64","architecture":"x86_64","decryption":"client_side","context_supported":true}`))
		case "/session":
			_, _ = w.Write([]byte(`{"state":"authenticated","storefront":"143441"}`))
		case "/session/login":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"status":"challenge","kind":"two_factor","challenge_id":"unified-1"}`))
		case "/session/challenge":
			_, _ = w.Write([]byte(`{"state":"authenticated","storefront":"143441"}`))
		case "/session/cookies":
			if f.cookie == "" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"cookies": f.cookie})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func authJSON(t *testing.T, a *App, method, path string, body any) map[string]any {
	t.Helper()
	var reader *strings.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = strings.NewReader(string(raw))
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	req.SetBasicAuth("musicops", "test-password-16b")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

func TestUnifiedAppleMusicAuthStatusBooleansAndCookieSync(t *testing.T) {
	vaultKey(t)
	cookie := `{"name":"media-user-token","value":"fake-test-value","domain":"music.apple.com","path":"/","secure":true,"httpOnly":true,"expirationDate":2000000000}`
	fake := newUnifiedFakeWrapper(t, cookie)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)
	application := newApp(t)

	status := authJSON(t, application, http.MethodGet, "/api/applemusic/wrapper/status", nil)
	for _, key := range []string{"wrapper_logged_in", "alac_ready", "cookie_valid", "saved_credentials_configured"} {
		if _, ok := status[key].(bool); !ok {
			t.Fatalf("status missing boolean %s: %v", key, status)
		}
	}

	saved := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/credentials",
		map[string]any{"email": "shared@example.test", "password": "shared-secret-not-real"})
	if saved["saved_credentials_configured"] != true {
		t.Fatalf("credentials save failed: %v", saved)
	}
	start := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/login/start",
		map[string]any{"use_saved": true})
	if start["state"] != "awaiting_code" || start["session_id"] == "" {
		t.Fatalf("unified start failed: %v", start)
	}
	verified := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/login/verify",
		map[string]any{"session_id": start["session_id"], "code": "123456"})
	if verified["wrapper_logged_in"] != true || verified["saved_credentials_configured"] != true {
		t.Fatalf("unified verify booleans wrong: %v", verified)
	}
	for _, key := range []string{"alac_ready", "cookie_valid", "cookie_synced"} {
		if _, ok := verified[key].(bool); !ok {
			t.Fatalf("verify missing boolean %s: %v", key, verified)
		}
	}
}

func TestUnifiedAppleMusicAuthHonestCookieFailure(t *testing.T) {
	vaultKey(t)
	fake := newUnifiedFakeWrapper(t, "")
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)
	application := newApp(t)
	start := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/login/start",
		map[string]any{"email": "shared@example.test", "password": "shared-secret-not-real"})
	verified := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/login/verify",
		map[string]any{"session_id": start["session_id"], "code": "123456"})
	if verified["wrapper_logged_in"] != true || verified["cookie_synced"] != false {
		t.Fatalf("unexpected unified verify result: %v", verified)
	}
	if !strings.Contains(str(verified["message"]), "Cookie") {
		t.Fatalf("missing honest cookie hint: %v", verified)
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
