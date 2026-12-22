package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

type credentialFakeWrapperV2 struct {
	mu         sync.Mutex
	server     *httptest.Server
	loginCalls int
	usernames  []string
	passwords  []string
}

func newCredentialFakeWrapperV2(t *testing.T) *credentialFakeWrapperV2 {
	t.Helper()
	fake := &credentialFakeWrapperV2{}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serveHTTP))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *credentialFakeWrapperV2) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/healthz":
		http.NotFound(w, r)
	case "/health":
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	case "/info":
		_, _ = io.WriteString(w, `{"version":"1.0.1","protocol_version":1,"profile":"apple-music-1109-x86_64","architecture":"x86_64","decryption":"client_side","context_supported":true}`)
	case "/session":
		state := "logged_out"
		if f.loginCalls > 0 {
			state = "authenticated"
		}
		_, _ = io.WriteString(w, `{"state":"`+state+`","storefront":"143441"}`)
	case "/session/login":
		var body struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Username == "" || body.Password == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"invalid_params"}}`)
			return
		}
		f.loginCalls++
		f.usernames = append(f.usernames, body.Username)
		f.passwords = append(f.passwords, body.Password)
		if strings.HasPrefix(body.Password, "invalid-") {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"authentication_failed"}}`)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"status":"challenge","kind":"two_factor","challenge_id":"cred-challenge-1"}`)
	case "/session/challenge":
		_, _ = io.WriteString(w, `{"state":"authenticated","storefront":"143441"}`)
	default:
		http.NotFound(w, r)
	}
}

func deleteAuth(t *testing.T, application *App, path string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodDelete, path, nil)
	request.SetBasicAuth("musicops", "test-password-16b")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	return recorder
}

func postAuthNoBody(t *testing.T, application *App, path string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, path, nil)
	request.SetBasicAuth("musicops", "test-password-16b")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	return recorder
}

func TestAppleMusicWrapperSavedCredentialsLifecycle(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	fake := newCredentialFakeWrapperV2(t)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)

	status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["saved_credentials_configured"] != false || status["saved_account_masked"] != "" {
		t.Fatalf("initial saved credentials status=%v", status)
	}

	const email = "user@example.com"
	const password = "fake-pass"
	recorder := appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": email, "password": password,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), password) || strings.Contains(recorder.Body.String(), email) {
		t.Fatal("login start response leaked account or password")
	}

	status = decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	masked := status["saved_account_masked"]
	if status["saved_credentials_configured"] != true || masked != "us***@example.com" {
		t.Fatalf("saved credentials status=%v", status)
	}
	if strings.Contains(recorder.Body.String(), password) || strings.Contains(fmtAny(status), password) || strings.Contains(fmtAny(status), email) {
		t.Fatal("status response leaked account or password")
	}

	vaultRaw, err := os.ReadFile(application.vault.Path())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(vaultRaw), email) || strings.Contains(string(vaultRaw), password) {
		t.Fatal("vault file contains plaintext credentials")
	}

	// Empty request body reuses the saved Vault credentials to trigger 2FA.
	recorder = postAuthNoBody(t, application, "/api/applemusic/wrapper/login/start")
	if recorder.Code != http.StatusOK {
		t.Fatalf("saved start status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	started := decodeBody(t, recorder)
	if started["state"] != "awaiting_code" {
		t.Fatalf("saved start body=%v", started)
	}
	fake.mu.Lock()
	calls := fake.loginCalls
	lastUser := ""
	lastPassword := ""
	if len(fake.usernames) > 0 && len(fake.passwords) > 0 {
		lastUser = fake.usernames[len(fake.usernames)-1]
		lastPassword = fake.passwords[len(fake.passwords)-1]
	}
	fake.mu.Unlock()
	if calls != 2 || lastUser != email || lastPassword != password {
		t.Fatalf("saved login calls=%d", calls)
	}

	// use_saved also works and explicit save_credentials=false does not overwrite.
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{"use_saved": true})
	if recorder.Code != http.StatusOK {
		t.Fatalf("use_saved status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "other@example.com", "password": "fake-pass-2", "save_credentials": false,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("no-save start status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	status = decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["saved_account_masked"] != "us***@example.com" {
		t.Fatalf("save_credentials=false overwrote saved account: %v", status)
	}

	// Explicit credentials endpoint updates and clears the Vault record.
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/credentials", map[string]any{
		"email": "user2@example.com", "password": password,
	})
	if recorder.Code != http.StatusOK || strings.Contains(recorder.Body.String(), password) || strings.Contains(recorder.Body.String(), "user2@example.com") {
		t.Fatalf("save credentials status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	status = decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["saved_credentials_configured"] != true || status["saved_account_masked"] != "us***@example.com" {
		t.Fatalf("updated saved status=%v", status)
	}

	recorder = deleteAuth(t, application, "/api/applemusic/wrapper/credentials")
	if recorder.Code != http.StatusOK {
		t.Fatalf("delete credentials status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	cleared := decodeBody(t, recorder)
	if cleared["saved_credentials_configured"] != false || cleared["saved_account_masked"] != "" {
		t.Fatalf("delete response=%v", cleared)
	}
	status = decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["saved_credentials_configured"] != false || status["saved_account_masked"] != "" {
		t.Fatalf("status after delete=%v", status)
	}

	// Without saved or supplied credentials the error is clear and leaks nothing.
	recorder = postAuthNoBody(t, application, "/api/applemusic/wrapper/login/start")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("missing credentials status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	missing := decodeBody(t, recorder)
	if !strings.Contains(fmtAny(missing["message"]), "尚未保存 Apple 账号凭据") || !strings.Contains(fmtAny(missing["message"]), "/am_auth") {
		t.Fatalf("missing credentials body=%v", missing)
	}
	if strings.Contains(recorder.Body.String(), password) || strings.Contains(recorder.Body.String(), email) {
		t.Fatal("missing credentials error leaked secrets")
	}
}

func TestAppleMusicWrapperFailedLoginDoesNotSaveCredentials(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	fake := newCredentialFakeWrapperV2(t)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)

	const email = "user@example.com"
	const password = "invalid-fake-pass"
	recorder := appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": email, "password": password,
	})
	if recorder.Code != http.StatusOK || strings.Contains(recorder.Body.String(), password) {
		t.Fatalf("failed login status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["saved_credentials_configured"] != false || status["saved_account_masked"] != "" {
		t.Fatalf("failed login saved credentials: %v", status)
	}
}

func fmtAny(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}
