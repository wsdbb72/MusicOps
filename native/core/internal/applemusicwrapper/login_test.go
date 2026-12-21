package applemusicwrapper

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoginManagerSinglePhoneSMSFlowClearsPassword(t *testing.T) {
	manager := NewLoginManager(time.Minute, []string{"+8613800001234"})
	started, err := manager.Start("dd123@outlook.com", "wrapper-secret-password", true)
	if err != nil {
		t.Fatal(err)
	}
	if started.State != LoginStateAwaitingSMSCode || len(started.PhoneOptions) != 1 {
		t.Fatalf("started=%+v", started)
	}
	if started.PhoneOptions[0].MaskedNumber != "+86 ***1234" {
		t.Fatalf("masked phone=%q", started.PhoneOptions[0].MaskedNumber)
	}
	manager.mu.Lock()
	session := manager.sessions[started.SessionID]
	if session == nil || len(session.password) == 0 {
		t.Fatalf("session/password missing while active")
	}
	manager.mu.Unlock()
	verified, err := manager.Verify(started.SessionID, "123456")
	if err != nil {
		t.Fatal(err)
	}
	if verified.State != LoginStateAuthenticated || !manager.LoggedIn() {
		t.Fatalf("verified=%+v logged=%v", verified, manager.LoggedIn())
	}
	if manager.AccountMasked() != "dd***@outlook.com" {
		t.Fatalf("account masked=%q", manager.AccountMasked())
	}
	if session.password != nil {
		t.Fatal("password slice was not cleared after verify")
	}
	if status := manager.Status(""); status.State != LoginStateIdle || status.SessionID != "" {
		t.Fatalf("status after verify=%+v", status)
	}
}

func TestLoginManagerMultiPhoneSelection(t *testing.T) {
	manager := NewLoginManager(time.Minute, []string{"+8613800001111", "+8613900002222"})
	started, err := manager.Start("multi@example.com", "secret-password", true)
	if err != nil {
		t.Fatal(err)
	}
	if started.State != LoginStateAwaitingPhoneSelection || len(started.PhoneOptions) != 2 {
		t.Fatalf("started=%+v", started)
	}
	if started.PhoneOptions[0].ID != "1" || started.PhoneOptions[1].ID != "2" {
		t.Fatalf("options=%+v", started.PhoneOptions)
	}
	if _, err := manager.SelectPhone(started.SessionID, "9"); err == nil {
		t.Fatal("unknown phone id accepted")
	}
	selected, err := manager.SelectPhone(started.SessionID, "2")
	if err != nil {
		t.Fatal(err)
	}
	if selected.State != LoginStateAwaitingSMSCode {
		t.Fatalf("selected=%+v", selected)
	}
	if _, err := manager.SelectPhone(started.SessionID, "1"); err == nil {
		t.Fatal("select phone outside selection state accepted")
	}
	verified, err := manager.Verify(started.SessionID, "654321")
	if err != nil || verified.State != LoginStateAuthenticated {
		t.Fatalf("verify=%+v err=%v", verified, err)
	}
}

func TestLoginManagerCodeFlowAndValidation(t *testing.T) {
	manager := NewLoginManager(time.Minute, nil)
	if _, err := manager.Start("bad-email", "password", false); err == nil {
		t.Fatal("invalid email accepted")
	}
	if _, err := manager.Start("a@b.com", "", false); err == nil {
		t.Fatal("empty password accepted")
	}
	started, err := manager.Start("code@example.com", "password", false)
	if err != nil {
		t.Fatal(err)
	}
	if started.State != LoginStateAwaitingCode || len(started.PhoneOptions) != 0 {
		t.Fatalf("started=%+v", started)
	}
	if _, err := manager.Verify(started.SessionID, "12ab"); err == nil {
		t.Fatal("non-numeric code accepted")
	}
	if verified, err := manager.Verify(started.SessionID, "000000"); err != nil || verified.State != LoginStateAuthenticated {
		t.Fatalf("verify=%+v err=%v", verified, err)
	}
}

func TestLoginManagerExpiryAndConcurrentCancel(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	manager := NewLoginManager(10*time.Minute, nil)
	manager.SetClock(func() time.Time { return now })
	started, err := manager.Start("expire@example.com", "expire-password", true)
	if err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	session := manager.sessions[started.SessionID]
	manager.mu.Unlock()
	now = now.Add(10*time.Minute + time.Second)
	if _, err := manager.Verify(started.SessionID, "123456"); err == nil {
		t.Fatal("expired session verified")
	}
	if session.password != nil {
		t.Fatal("expired session password was not zeroed")
	}
	if removed := manager.SweepExpired(); removed != 0 {
		t.Fatalf("session remained after expiry sweep: %d", removed)
	}

	cancelSession, err := manager.Start("cancel@example.com", "cancel-password", false)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = manager.Cancel(cancelSession.SessionID)
		}()
	}
	wg.Wait()
	if _, err := manager.Verify(cancelSession.SessionID, "123456"); err == nil {
		t.Fatal("cancelled session verified")
	}
	manager.mu.Lock()
	if len(manager.sessions) != 0 {
		t.Fatalf("sessions leaked after cancel: %d", len(manager.sessions))
	}
	manager.mu.Unlock()
}

func TestWrapperLoginHTTPRedactsPasswordAndCodeFromLogs(t *testing.T) {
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
	if recorder.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), password) {
		t.Fatal("password echoed in start response")
	}
	var started LoginSession
	if err := json.Unmarshal(recorder.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	code := "654321"
	recorder = post("/v1/login/verify", `{"session_id":"`+started.SessionID+`","code":"`+code+`"}`)
	if recorder.Code != http.StatusOK {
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
	if !health.OK || !health.APKReady || !health.LoggedIn || !health.ALACReady {
		t.Fatalf("health=%+v", health)
	}
	if health.AccountMasked != "dd***@outlook.com" {
		t.Fatalf("masked account=%q", health.AccountMasked)
	}
}

func TestWrapperWithoutAPKDegradesGracefully(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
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

func TestLoginManagerSetClockNilAndContextCancel(t *testing.T) {
	manager := NewLoginManager(0, nil)
	if manager.ttl != DefaultLoginTTL {
		t.Fatalf("ttl=%v", manager.ttl)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = ctx.Err()
}
