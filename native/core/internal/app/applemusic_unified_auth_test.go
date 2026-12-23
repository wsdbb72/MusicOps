package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

type unifiedRefreshFakeWrapper struct {
	mu                   sync.Mutex
	server               *httptest.Server
	loggedIn             bool
	credentialsAvailable bool
	token                string
	loginCalls           int
	closeCalls           int
}

func newUnifiedRefreshFakeWrapper(t *testing.T, loggedIn, credentialsAvailable bool, token string) *unifiedRefreshFakeWrapper {
	t.Helper()
	f := &unifiedRefreshFakeWrapper{loggedIn: loggedIn, credentialsAvailable: credentialsAvailable, token: token}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/healthz":
			http.NotFound(w, r)
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok","version":"1.0.1"}`))
		case "/info":
			_, _ = w.Write([]byte(`{"version":"1.0.1","protocol_version":1,"profile":"apple-music-1109-x86_64","architecture":"x86_64","decryption":"client_side","context_supported":true}`))
		case "/session":
			state := "logged_out"
			if f.loggedIn {
				state = "authenticated"
			}
			_, _ = w.Write([]byte(`{"state":"` + state + `","storefront":"143441"}`))
		case "/session/credentials":
			if !f.loggedIn || !f.credentialsAvailable || f.token == "" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dev_token": "fake-dev-token", "music_user_token": f.token,
			})
		case "/session/login":
			if f.loggedIn {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"already_authenticated"}}`))
				return
			}
			f.loginCalls++
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"status":"challenge","kind":"two_factor","challenge_id":"refresh-1"}`))
		case "/session/close":
			f.closeCalls++
			f.loggedIn = false
			_, _ = w.Write([]byte(`{"state":"closed"}`))
		case "/session/challenge":
			var body struct {
				ChallengeID string `json:"challenge_id"`
				Code        string `json:"code"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.ChallengeID != "refresh-1" || body.Code != "654321" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"authentication_failed"}}`))
				return
			}
			f.loggedIn = true
			_, _ = w.Write([]byte(`{"state":"authenticated","storefront":"143441"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func pointUnifiedAppleMusicProbeAtToken(t *testing.T, application *App, token string) {
	t.Helper()
	t.Setenv("MUSICOPS_APPLE_DEVELOPER_TOKEN", "test-developer-token")
	amp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/me/account" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Media-User-Token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"attributes":{"storefront":"tr","subscription":{"active":true}}}}`))
	}))
	t.Cleanup(amp.Close)
	application.appleMusicBases = map[string]string{"amp": amp.URL, "web": amp.URL}
}

func TestUnifiedAppleMusicAuthLoggedInWrapperExportsCookieWithoutError(t *testing.T) {
	vaultKey(t)
	const freshToken = "fresh-wrapper-token"
	fake := newUnifiedRefreshFakeWrapper(t, true, true, freshToken)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)
	cookiePath := filepath.Join(t.TempDir(), "cookies.txt")
	t.Setenv("MUSICOPS_GAMDL_COOKIES_PATH", cookiePath)
	if err := os.WriteFile(cookiePath, []byte(`[{"name":"media-user-token","value":"stale-token","domain":"music.apple.com","path":"/","secure":true,"httpOnly":true}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	application := newApp(t)
	pointUnifiedAppleMusicProbeAtToken(t, application, freshToken)

	saved := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/credentials",
		map[string]any{"email": "shared@example.test", "password": "shared-secret-not-real"})
	if saved["saved_credentials_configured"] != true {
		t.Fatalf("credentials save failed: %v", saved)
	}
	start := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/login/start",
		map[string]any{"use_saved": true})
	if start["state"] != "authenticated" || start["wrapper_logged_in"] != true ||
		start["cookie_valid"] != true || start["cookie_synced"] != true ||
		start["saved_credentials_configured"] != true {
		t.Fatalf("already-logged-in unified refresh failed: %v", start)
	}
	if strings.Contains(str(start["message"]), "失败") || strings.Contains(str(start["message"]), "单独更新 Cookie") {
		t.Fatalf("unexpected blocking message: %v", start)
	}
	if strings.Contains(strings.ToLower(str(start["message"])), freshToken) {
		t.Fatal("wrapper token leaked in response")
	}
	fake.mu.Lock()
	loginCalls, closeCalls := fake.loginCalls, fake.closeCalls
	fake.mu.Unlock()
	if loginCalls != 0 || closeCalls != 0 {
		t.Fatalf("existing wrapper session should be reused: loginCalls=%d closeCalls=%d", loginCalls, closeCalls)
	}
	status := authJSON(t, application, http.MethodGet, "/api/applemusic/wrapper/status", nil)
	if status["wrapper_logged_in"] != true || status["cookie_valid"] != true || status["saved_credentials_configured"] != true {
		t.Fatalf("status after reuse wrong: %v", status)
	}
	written, err := os.ReadFile(cookiePath)
	if err != nil || !strings.Contains(string(written), "media-user-token\t"+freshToken) {
		t.Fatalf("fresh cookie not written: err=%v", err)
	}
}

func TestUnifiedAppleMusicAuthLoggedInWrapperResetsAndRefreshesBothWithOneCode(t *testing.T) {
	vaultKey(t)
	const freshToken = "fresh-after-relogin-token"
	fake := newUnifiedRefreshFakeWrapper(t, true, false, "")
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)
	cookiePath := filepath.Join(t.TempDir(), "cookies.txt")
	t.Setenv("MUSICOPS_GAMDL_COOKIES_PATH", cookiePath)
	application := newApp(t)
	pointUnifiedAppleMusicProbeAtToken(t, application, freshToken)

	saved := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/credentials",
		map[string]any{"email": "shared@example.test", "password": "shared-secret-not-real"})
	if saved["saved_credentials_configured"] != true {
		t.Fatalf("credentials save failed: %v", saved)
	}
	start := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/login/start",
		map[string]any{"use_saved": true})
	if start["state"] != "awaiting_code" || start["session_id"] == "" || start["saved_credentials_configured"] != true {
		t.Fatalf("relogin start failed: %v", start)
	}
	if strings.Contains(strings.ToLower(fmtAny(start)), "shared-secret") || strings.Contains(strings.ToLower(fmtAny(start)), "shared@example.test") {
		t.Fatal("saved credentials leaked in start response")
	}
	fake.mu.Lock()
	if fake.loginCalls != 1 || fake.closeCalls != 1 {
		fake.mu.Unlock()
		t.Fatalf("expected close+one fresh login: %+v", fake)
	}
	fake.loggedIn = true
	fake.credentialsAvailable = true
	fake.token = freshToken
	fake.mu.Unlock()

	verified := authJSON(t, application, http.MethodPost, "/api/applemusic/wrapper/login/verify",
		map[string]any{"session_id": start["session_id"], "code": "654321"})
	if verified["state"] != "authenticated" || verified["wrapper_logged_in"] != true ||
		verified["alac_ready"] != true || verified["cookie_valid"] != true ||
		verified["cookie_synced"] != true || verified["saved_credentials_configured"] != true {
		t.Fatalf("unified relogin verify failed: %v", verified)
	}
	if strings.Contains(fmtAny(verified), "654321") || strings.Contains(fmtAny(verified), freshToken) ||
		strings.Contains(strings.ToLower(fmtAny(verified)), "shared-secret") {
		t.Fatal("secret leaked in verify response")
	}
	fake.mu.Lock()
	loginCalls, closeCalls := fake.loginCalls, fake.closeCalls
	fake.mu.Unlock()
	if loginCalls != 1 || closeCalls != 1 {
		t.Fatalf("should require exactly one 2FA login: loginCalls=%d closeCalls=%d", loginCalls, closeCalls)
	}
	status := authJSON(t, application, http.MethodGet, "/api/applemusic/wrapper/status", nil)
	if status["wrapper_logged_in"] != true || status["cookie_valid"] != true || status["saved_credentials_configured"] != true {
		t.Fatalf("status after unified relogin wrong: %v", status)
	}
	written, err := os.ReadFile(cookiePath)
	if err != nil || !strings.Contains(string(written), "media-user-token\t"+freshToken) {
		t.Fatalf("fresh cookie not written after relogin: err=%v", err)
	}
}
