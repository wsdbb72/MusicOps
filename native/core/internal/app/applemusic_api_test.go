package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeWrapperSession struct {
	State        string
	PhoneOptions []map[string]any
}

type fakeApplemusicWrapper struct {
	mu          sync.Mutex
	server      *httptest.Server
	multiPhones bool
	loggedIn    bool
	nextID      int
	sessions    map[string]*fakeWrapperSession
	cancelCalls int
	lastSecret  string
}

func newFakeApplemusicWrapper(t *testing.T, multiPhones bool) *fakeApplemusicWrapper {
	t.Helper()
	fake := &fakeApplemusicWrapper{multiPhones: multiPhones, sessions: map[string]*fakeWrapperSession{}}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serveHTTP))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeApplemusicWrapper) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/healthz":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "configured": true, "account_configured": false,
			"apk_ready": true, "logged_in": f.loggedIn, "alac_ready": f.loggedIn,
		})
	case "/v1/login/start":
		var body struct {
			Email     string `json:"email"`
			Password  string `json:"password"`
			PreferSMS bool   `json:"prefer_sms"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Email == "" || body.Password == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"code":"INVALID_REQUEST","error":"bad request"}`)
			return
		}
		f.lastSecret = body.Password
		f.nextID++
		id := fmt.Sprintf("wrap-%d", f.nextID)
		session := &fakeWrapperSession{}
		options := []map[string]any{}
		switch {
		case body.PreferSMS && f.multiPhones:
			session.State = "awaiting_phone_selection"
			options = []map[string]any{
				{"id": "1", "masked_number": "+86 ***1111"},
				{"id": "2", "masked_number": "+86 ***2222"},
			}
		case body.PreferSMS:
			session.State = "awaiting_sms_code"
			options = []map[string]any{{"id": "1", "masked_number": "+86 ***1234"}}
		default:
			session.State = "awaiting_code"
		}
		session.PhoneOptions = options
		f.sessions[id] = session
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": id, "state": session.State, "phone_options": options, "message": "started",
		})
	case "/v1/login/select-phone":
		var body struct {
			SessionID string `json:"session_id"`
			PhoneID   string `json:"phone_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		session := f.sessions[body.SessionID]
		if session == nil || session.State != "awaiting_phone_selection" || (body.PhoneID != "1" && body.PhoneID != "2") {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"ok":false,"code":"LOGIN_SESSION_INVALID_STATE","error":"invalid phone"}`)
			return
		}
		session.State = "awaiting_sms_code"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": body.SessionID, "state": "awaiting_sms_code", "message": "sms sent",
		})
	case "/v1/login/verify":
		var body struct {
			SessionID string `json:"session_id"`
			Code      string `json:"code"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		session := f.sessions[body.SessionID]
		if session == nil || body.Code == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"code":"LOGIN_FAILED","error":"invalid code"}`)
			return
		}
		f.loggedIn = true
		delete(f.sessions, body.SessionID)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": body.SessionID, "state": "authenticated", "message": "ok",
			"healthy": true, "alac_ready": true, "logged_in": true, "apk_ready": true,
		})
	case "/v1/login/cancel":
		f.cancelCalls++
		var body struct {
			SessionID string `json:"session_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		delete(f.sessions, body.SessionID)
		_, _ = io.WriteString(w, `{"ok":true}`)
	default:
		http.NotFound(w, r)
	}
}

func appJSONPost(t *testing.T, application *App, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	return recorder
}

func TestAppleMusicWrapperStatusShapeWithoutWrapper(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	t.Setenv("MUSICOPS_WRAPPER_ENABLED", "0")
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", "")
	recorder := getAuth(t, application, "/api/applemusic/wrapper/status")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	body := decodeBody(t, recorder)
	for _, key := range []string{"configured", "healthy", "alac_ready", "logged_in", "apk_ready", "account_masked", "login_session", "cookie_status"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("missing key %q in %v", key, body)
		}
	}
	login := body["login_session"].(map[string]any)
	if login["state"] != "idle" || login["session_id"] != "" {
		t.Fatalf("login_session=%v", login)
	}
	if options, ok := login["phone_options"].([]any); !ok || len(options) != 0 {
		t.Fatalf("phone_options=%v", login["phone_options"])
	}
	cookieStatus := body["cookie_status"].(map[string]any)
	for _, key := range []string{"valid", "storefront", "subscription_active", "error"} {
		if _, ok := cookieStatus[key]; !ok {
			t.Fatalf("missing cookie_status.%s in %v", key, cookieStatus)
		}
	}
	if body["configured"] != false || body["healthy"] != false || body["apk_ready"] != false || body["alac_ready"] != false {
		t.Fatalf("default wrapper status=%v", body)
	}
	// Admin authentication is required, the same as every management API.
	request := httptest.NewRequest(http.MethodGet, "/api/applemusic/wrapper/status", nil)
	unauthorized := httptest.NewRecorder()
	application.Handler().ServeHTTP(unauthorized, request)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d", unauthorized.Code)
	}
}

func TestAppleMusicWrapperLoginSinglePhoneAndVerify(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	fake := newFakeApplemusicWrapper(t, false)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)

	password := "super-secret-apple-password"
	recorder := appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "dd123@outlook.com", "password": password, "prefer_sms": true,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), password) {
		t.Fatal("password leaked in start response")
	}
	started := decodeBody(t, recorder)
	sessionID, _ := started["session_id"].(string)
	if sessionID == "" || started["state"] != "awaiting_sms_code" {
		t.Fatalf("started=%v", started)
	}
	options := started["phone_options"].([]any)
	if len(options) != 1 || options[0].(map[string]any)["masked_number"] != "+86 ***1234" {
		t.Fatalf("phone_options=%v", options)
	}
	status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["account_masked"] != "dd***@outlook.com" {
		t.Fatalf("account_masked=%v", status["account_masked"])
	}
	if status["login_session"].(map[string]any)["state"] != "awaiting_sms_code" {
		t.Fatalf("status login_session=%v", status["login_session"])
	}
	if strings.Contains(fmt.Sprint(status), password) {
		t.Fatal("password leaked in status response")
	}

	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/verify", map[string]any{
		"session_id": sessionID, "code": "123456",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("verify status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), password) || strings.Contains(recorder.Body.String(), "123456") {
		t.Fatal("login secret leaked in verify response")
	}
	verified := decodeBody(t, recorder)
	if verified["session_id"] != sessionID || verified["state"] != "authenticated" ||
		verified["healthy"] != true || verified["alac_ready"] != true {
		t.Fatalf("verified=%v", verified)
	}
	status = decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["logged_in"] != true || status["healthy"] != true || status["alac_ready"] != true {
		t.Fatalf("status after verify=%v", status)
	}
	if status["login_session"].(map[string]any)["state"] != "idle" {
		t.Fatalf("session not cleared after verify: %v", status["login_session"])
	}
	application.appleMusicLoginMu.Lock()
	remaining := len(application.appleMusicLoginSessions)
	application.appleMusicLoginMu.Unlock()
	if remaining != 0 {
		t.Fatalf("login sessions remain in memory: %d", remaining)
	}
}

func TestAppleMusicWrapperLoginMultiPhoneSelection(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	fake := newFakeApplemusicWrapper(t, true)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)

	recorder := appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "multi@outlook.com", "password": "multi-secret-password", "prefer_sms": true,
	})
	started := decodeBody(t, recorder)
	sessionID, _ := started["session_id"].(string)
	if started["state"] != "awaiting_phone_selection" || len(started["phone_options"].([]any)) != 2 {
		t.Fatalf("started=%v", started)
	}
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/select-phone", map[string]any{
		"session_id": sessionID, "phone_id": "9",
	})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid phone status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/select-phone", map[string]any{
		"session_id": sessionID, "phone_id": "2",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("select status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	selected := decodeBody(t, recorder)
	if selected["session_id"] != sessionID || selected["state"] != "awaiting_sms_code" {
		t.Fatalf("selected=%v", selected)
	}
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/verify", map[string]any{
		"session_id": sessionID, "code": "654321",
	})
	if recorder.Code != http.StatusOK || decodeBody(t, recorder)["state"] != "authenticated" {
		t.Fatalf("verify status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestAppleMusicWrapperLoginCancelConcurrentAndExpiry(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	fake := newFakeApplemusicWrapper(t, false)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)

	recorder := appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "cancel@outlook.com", "password": "cancel-secret-password", "prefer_sms": false,
	})
	started := decodeBody(t, recorder)
	sessionID, _ := started["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("missing session id: %v", started)
	}
	application.appleMusicLoginMu.Lock()
	session := application.appleMusicLoginSessions[sessionID]
	application.appleMusicLoginMu.Unlock()
	if session == nil || len(session.Password) == 0 {
		t.Fatal("in-memory session missing password before cancel")
	}
	results := make(chan int, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, _ := json.Marshal(map[string]any{"session_id": sessionID})
			request := httptest.NewRequest(http.MethodPost, "/api/applemusic/wrapper/login/cancel", bytes.NewReader(raw))
			request.SetBasicAuth("musicops", "test-password-16b")
			request.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			application.Handler().ServeHTTP(rec, request)
			results <- rec.Code
		}()
	}
	wg.Wait()
	close(results)
	for code := range results {
		if code != http.StatusOK {
			t.Fatalf("concurrent cancel status=%d", code)
		}
	}
	if session.Password != nil {
		t.Fatal("password was not cleared on cancel")
	}
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/verify", map[string]any{
		"session_id": sessionID, "code": "123456",
	})
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("verify after cancel status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	// TTL expiry clears the password and removes the in-memory session.
	application.appleMusicLoginTTLOverride = 30 * time.Millisecond
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "expire@outlook.com", "password": "expire-secret-password", "prefer_sms": true,
	})
	expired := decodeBody(t, recorder)
	expiredID, _ := expired["session_id"].(string)
	application.appleMusicLoginMu.Lock()
	expiredSession := application.appleMusicLoginSessions[expiredID]
	application.appleMusicLoginMu.Unlock()
	time.Sleep(90 * time.Millisecond)
	status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["login_session"].(map[string]any)["state"] != "idle" {
		t.Fatalf("expired session still active: %v", status["login_session"])
	}
	if expiredSession != nil && expiredSession.Password != nil {
		t.Fatal("expired session password was not cleared")
	}
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/verify", map[string]any{
		"session_id": expiredID, "code": "123456",
	})
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("verify expired status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestAppleMusicWrapperAPKUploadValidation(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", "")

	upload := func(field, filename string, content []byte) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		part, err := writer.CreateFormFile(field, filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(content)
		_ = writer.Close()
		request := httptest.NewRequest(http.MethodPost, "/api/applemusic/wrapper/apk", &buf)
		request.SetBasicAuth("musicops", "test-password-16b")
		request.Header.Set("Content-Type", writer.FormDataContentType())
		recorder := httptest.NewRecorder()
		application.Handler().ServeHTTP(recorder, request)
		return recorder
	}

	if recorder := upload("file", "apple-music.zip", []byte("not-an-apk")); recorder.Code != http.StatusBadRequest {
		t.Fatalf("wrong extension status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder := upload("file", "empty.apk", nil); recorder.Code != http.StatusBadRequest {
		t.Fatalf("empty apk status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder := upload("file", "../../escape.apk", []byte("fake-apk-bytes")); recorder.Code != http.StatusOK {
		t.Fatalf("valid apk status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	body := decodeBody(t, uploadValidReplay(application, "file", "apple-music.apk", []byte("second-apk")))
	if body["ok"] != true || body["apk_ready"] != false {
		t.Fatalf("upload body=%v", body)
	}
	apkPath := application.appleMusicWrapperAPKPath()
	if !strings.HasPrefix(apkPath, filepath.Clean(application.Dir)+string(filepath.Separator)) {
		t.Fatalf("apk path escaped state dir: %s", apkPath)
	}
	info, err := os.Stat(apkPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("apk not stored: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("apk mode=%o", info.Mode().Perm())
	}
	if entries, _ := os.ReadDir(filepath.Dir(filepath.Dir(apkPath))); len(entries) > 0 {
		for _, entry := range entries {
			if entry.Name() == "escape.apk" {
				t.Fatalf("upload escaped into parent directory")
			}
		}
	}
	status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["apk_ready"] != false || status["alac_ready"] != false {
		t.Fatalf("unverified APK must not report ready: status=%v", status)
	}
	big := httptest.NewRequest(http.MethodPost, "/api/applemusic/wrapper/apk", bytes.NewReader(nil))
	big.ContentLength = appleMusicWrapperMaxAPK + (1 << 20) + 1
	big.SetBasicAuth("musicops", "test-password-16b")
	big.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, big)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized apk status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func uploadValidReplay(application *App, field, filename string, content []byte) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, _ := writer.CreateFormFile(field, filename)
	_, _ = part.Write(content)
	_ = writer.Close()
	request := httptest.NewRequest(http.MethodPost, "/api/applemusic/wrapper/apk", &buf)
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", writer.FormDataContentType())
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	return recorder
}

func TestAppleMusicCookiesRefreshJSONAndNetscape(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	cookiePath := filepath.Join(t.TempDir(), "cookies.txt")
	t.Setenv("MUSICOPS_GAMDL_COOKIES_PATH", cookiePath)
	t.Setenv("MUSICOPS_APPLE_DEVELOPER_TOKEN", "test-developer-token")
	amp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/me/account" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Media-User-Token") != "apple-refresh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"attributes":{"storefront":"tr","subscription":{"active":true}}}}`)
	}))
	defer amp.Close()
	application.appleMusicBases = map[string]string{"amp": amp.URL, "web": amp.URL}

	// Seed an invalid alert so a valid refresh must clear cooldown state and
	// emit the recovery event.
	application.recordAppleMusicCookieInvalid("APPLEMUSIC_COOKIE_EXPIRED", "old cookie")
	jsonExport := `[
 {"name":"media-user-token","value":"apple-refresh-token","domain":"music.apple.com","path":"/","secure":true,"httpOnly":true,"expirationDate":2000000000},
 {"name":"dsid","value":"123456","domain":"music.apple.com","path":"/","secure":true,"expirationDate":2000000000}
]`
	recorder := appJSONPost(t, application, "/api/applemusic/cookies/refresh", map[string]any{
		"content": jsonExport, "format": "auto",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	body := decodeBody(t, recorder)
	if body["ok"] != true || body["valid"] != true || body["storefront"] != "tr" || body["subscription_active"] != true {
		t.Fatalf("refresh body=%v", body)
	}
	if strings.Contains(recorder.Body.String(), "apple-refresh-token") {
		t.Fatal("cookie value leaked in refresh response")
	}
	info, err := os.Stat(cookiePath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("cookie file mode=%o", info.Mode().Perm())
	}
	written, err := os.ReadFile(cookiePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), "media-user-token\tapple-refresh-token") || !strings.HasPrefix(string(written), "# Netscape HTTP Cookie File") {
		t.Fatalf("cookies file content invalid: %q", written)
	}
	if raw, found, err := application.vault.Get(applemusicStreamingRef, applemusicHost); err != nil || !found || !strings.Contains(raw, "apple-refresh-token") {
		t.Fatalf("vault not updated: found=%v err=%v", found, err)
	}
	events := decodeBody(t, getAuth(t, application, "/v1/events"))
	if events["count"] != float64(2) {
		t.Fatalf("recovery event missing: %v", events)
	}
	eventList := events["events"].([]any)
	last := eventList[len(eventList)-1].(map[string]any)
	if last["name"] != "streaming.applemusic.cookie_recovered" {
		t.Fatalf("recovery event=%v", last)
	}
	status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	cookieStatus := status["cookie_status"].(map[string]any)
	if cookieStatus["valid"] != true || cookieStatus["storefront"] != "tr" || cookieStatus["subscription_active"] != true || cookieStatus["error"] != "" {
		t.Fatalf("cookie_status=%v", cookieStatus)
	}

	netscape := "# Netscape HTTP Cookie File\n.music.apple.com\tTRUE\t/\tTRUE\t2000000000\tmedia-user-token\tapple-refresh-token\n"
	recorder = appJSONPost(t, application, "/api/applemusic/cookies/refresh", map[string]any{
		"content": netscape, "format": "auto",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("netscape refresh status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	body = decodeBody(t, recorder)
	if body["valid"] != true || body["storefront"] != "tr" || body["subscription_active"] != true {
		t.Fatalf("netscape body=%v", body)
	}

	for _, tc := range []struct {
		name    string
		content string
		format  string
	}{
		{"bad-json", `[{"name":"media-user-token"`, "auto"},
		{"missing-token", `[{"name":"dsid","value":"1","domain":"music.apple.com"}]`, "json"},
		{"bad-format", jsonExport, "xml"},
		{"other-domain", "# Netscape HTTP Cookie File\n.example.com\tTRUE\t/\tFALSE\t0\tmedia-user-token\tx\n", "netscape"},
	} {
		recorder := appJSONPost(t, application, "/api/applemusic/cookies/refresh", map[string]any{"content": tc.content, "format": tc.format})
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d body=%s", tc.name, recorder.Code, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), "apple-refresh-token") {
			t.Fatalf("%s leaked cookie value", tc.name)
		}
	}
}

func TestBuiltinWrapperListenMustBeLoopback(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:18080", "localhost:18080", "[::1]:18080"} {
		if err := validateBuiltinWrapperListen(addr); err != nil {
			t.Fatalf("%q rejected: %v", addr, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:18080", "8.8.8.8:18080", ":18080", "127.0.0.1:0", "127.0.0.1"} {
		if err := validateBuiltinWrapperListen(addr); err == nil {
			t.Fatalf("%q accepted", addr)
		}
	}
	env := wrapperChildEnv("127.0.0.1:18080", "/tmp/apple-music.apk")
	joined := strings.Join(env, "\n")
	for _, want := range []string{"MUSICOPS_WRAPPER_LISTEN=127.0.0.1:18080", "MUSICOPS_WRAPPER_APK_PATH=/tmp/apple-music.apk"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("child env missing %q", want)
		}
	}
}

func TestAppleMusicCookieRefreshFallsBackToInPlaceBindMountedFile(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	dir := t.TempDir()
	cookiePath := filepath.Join(dir, "cookies.txt")
	if err := os.WriteFile(cookiePath, []byte("old-cookie-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUSICOPS_GAMDL_COOKIES_PATH", cookiePath)
	t.Setenv("MUSICOPS_APPLE_DEVELOPER_TOKEN", "test-developer-token")
	amp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/me/account" || r.Header.Get("Media-User-Token") != "fresh-refresh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"attributes":{"storefront":"tr","subscription":{"active":true}}}}`)
	}))
	defer amp.Close()
	application.appleMusicBases = map[string]string{"amp": amp.URL, "web": amp.URL}

	previousWrite := atomicReplaceCookieFile
	atomicReplaceCookieFile = func(string, []byte, os.FileMode) error {
		return errors.New("simulated read-only parent / bind mount EBUSY")
	}
	t.Cleanup(func() { atomicReplaceCookieFile = previousWrite })

	export := `[{"name":"media-user-token","value":"fresh-refresh-token","domain":"music.apple.com","path":"/","secure":true,"httpOnly":true,"expirationDate":2000000000}]`
	recorder := appJSONPost(t, application, "/api/applemusic/cookies/refresh", map[string]any{
		"content": export, "format": "auto",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	body := decodeBody(t, recorder)
	if body["valid"] != true {
		t.Fatalf("refresh body=%v", body)
	}
	written, err := os.ReadFile(cookiePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), "media-user-token\tfresh-refresh-token") {
		t.Fatalf("cookie file not refreshed in place: %q", written)
	}
	info, err := os.Stat(cookiePath)
	if err != nil || info == nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("cookie file mode check failed: err=%v", err)
	}
}
