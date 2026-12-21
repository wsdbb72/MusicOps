package applemusicwrapper

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoginManagerNeverFabricatesAuthentication(t *testing.T) {
	manager := NewLoginManager(time.Minute, []string{"+8613800001234"})
	if _, err := manager.Start("dd123@outlook.com", "wrapper-secret-password", true); err == nil {
		t.Fatal("lightweight wrapper fabricated a login session")
	} else if !strings.Contains(err.Error(), LoginNotConfiguredMessage) {
		t.Fatalf("start error=%q", err.Error())
	}
	if _, err := manager.SelectPhone("sess_1", "1"); err == nil || !strings.Contains(err.Error(), LoginNotConfiguredMessage) {
		t.Fatalf("select-phone error=%v", err)
	}
	if _, err := manager.Verify("sess_1", "123456"); err == nil || !strings.Contains(err.Error(), LoginNotConfiguredMessage) {
		t.Fatalf("verify error=%v", err)
	}
	if manager.LoggedIn() {
		t.Fatal("lightweight wrapper reported logged in")
	}
	if manager.AccountMasked() != "" {
		t.Fatalf("account masked=%q", manager.AccountMasked())
	}
	if status := manager.Status(""); status.State != LoginStateIdle || status.Message != LoginNotConfiguredMessage {
		t.Fatalf("status=%+v", status)
	}
}

func TestMaskingHelpers(t *testing.T) {
	if got := MaskEmail("dd123@outlook.com"); got != "dd***@outlook.com" {
		t.Fatalf("masked email=%q", got)
	}
	if got := MaskPhoneNumber("+8613800001234"); got != "+86 ***1234" {
		t.Fatalf("masked phone=%q", got)
	}
	if got := MaskPhoneNumber("+86 ***1234"); got != "+86 ***1234" {
		t.Fatalf("already masked phone=%q", got)
	}
}

func TestWrapperLoginHTTPRejectsFakeFlowAndRedactsSecrets(t *testing.T) {
	apk := filepath.Join(t.TempDir(), "apple-music.apk")
	if err := os.WriteFile(apk, []byte("fake-apk"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	server := New(Config{Listen: "127.0.0.1:0", APKPath: apk, LoginPhones: []string{"+8613800001234"}}, nil, log.New(&logs, "", 0))
	handler := server.Handler()
	post := func(path, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	password := "super-secret-wrapper-password"
	recorder := post("/v1/login/start", `{"email":"dd123@outlook.com","password":"`+password+`","prefer_sms":true}`)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("start status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), password) {
		t.Fatal("password echoed in start response")
	}
	var started struct {
		OK      bool   `json:"ok"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.OK || started.Code != LoginStatusNotConfigured || !strings.Contains(started.Message, "build 1109 x86_64") {
		t.Fatalf("started=%+v", started)
	}
	code := "654321"
	recorder = post("/v1/login/verify", `{"session_id":"sess_1","code":"`+code+`"}`)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("verify status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), code) || strings.Contains(recorder.Body.String(), password) {
		t.Fatal("secret echoed in verify response")
	}
	// A malformed request must not echo its body either.
	recorder = post("/v1/login/start", `{"email":"`+password+`"`)
	if recorder.Code != http.StatusBadRequest || strings.Contains(recorder.Body.String(), password) {
		t.Fatalf("malformed status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(logs.String(), password) || strings.Contains(logs.String(), code) {
		t.Fatalf("secret leaked in wrapper logs: %q", logs.String())
	}
	healthRecorder := httptest.NewRecorder()
	handler.ServeHTTP(healthRecorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health Status
	if err := json.Unmarshal(healthRecorder.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if !health.OK || health.APKReady || health.LoggedIn || health.ALACReady {
		t.Fatalf("health=%+v", health)
	}
	if health.Code != "APPLEMUSIC_WRAPPER_RUNTIME_NOT_CONFIGURED" {
		t.Fatalf("health code=%q", health.Code)
	}
}

func TestWrapperLoginWithoutAPKReturnsExactUploadHint(t *testing.T) {
	server := New(Config{Listen: "127.0.0.1:0", APKPath: filepath.Join(t.TempDir(), "apple-music.apk")}, nil, nil)
	handler := server.Handler()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/login/start", strings.NewReader(`{"email":"dd123@outlook.com","password":"secret-password","prefer_sms":true}`))
	request.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var started struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.Code != LoginStatusNotConfigured || !strings.Contains(started.Message, MissingAPKMessage) || !strings.Contains(started.Message, "/am_auth") {
		t.Fatalf("started=%+v", started)
	}
	if strings.Contains(recorder.Body.String(), "未配置真实 Apple 登录组件") || strings.Contains(recorder.Body.String(), "secret-password") {
		t.Fatalf("unexpected message: %s", recorder.Body.String())
	}
	healthRecorder := httptest.NewRecorder()
	handler.ServeHTTP(healthRecorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health Status
	if err := json.Unmarshal(healthRecorder.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health.Code != "APPLEMUSIC_WRAPPER_APK_MISSING" || !strings.Contains(health.Message, "/am_auth") {
		t.Fatalf("health=%+v", health)
	}
}

func TestWrapperWithoutAPKDegradesGracefully(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	server := New(Config{Listen: "127.0.0.1:0", AccountURL: upstream.URL}, upstream.Client(), nil)
	handler := server.Handler()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health Status
	if err := json.Unmarshal(recorder.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if !health.OK || health.APKReady || health.ALACReady {
		t.Fatalf("health without APK=%+v", health)
	}
	if health.Code != "APPLEMUSIC_WRAPPER_APK_MISSING" {
		t.Fatalf("code=%q", health.Code)
	}
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/account", nil))
	var account Status
	if err := json.Unmarshal(recorder.Body.Bytes(), &account); err != nil {
		t.Fatal(err)
	}
	if !account.LoggedIn || account.ALACReady || account.APKReady {
		t.Fatalf("account without APK=%+v", account)
	}
}
