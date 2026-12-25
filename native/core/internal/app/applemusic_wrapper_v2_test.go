package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeWrapperV2 struct {
	mu          sync.Mutex
	server      *httptest.Server
	loggedIn    bool
	cancelCalls int
	challengeID string
	lastSecret  string
}

func newFakeWrapperV2(t *testing.T) *fakeWrapperV2 {
	t.Helper()
	fake := &fakeWrapperV2{challengeID: "challenge-1"}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serveHTTP))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeWrapperV2) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/healthz":
		http.NotFound(w, r)
	case "/health":
		_, _ = io.WriteString(w, `{"status":"ok","version":"1.0.1"}`)
	case "/info":
		_, _ = io.WriteString(w, `{"version":"1.0.1","protocol_version":1,"profile":"apple-music-1109-x86_64","architecture":"x86_64","decryption":"client_side","context_supported":true}`)
	case "/session":
		state := "logged_out"
		if f.loggedIn {
			state = "authenticated"
		}
		_, _ = fmt.Fprintf(w, `{"state":%q,"storefront":"143441"}`, state)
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
		f.lastSecret = body.Password
		switch body.Password {
		case "bad-secret-password":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"authentication_failed"}}`)
		case "direct-secret-password":
			f.loggedIn = true
			_, _ = io.WriteString(w, `{"state":"authenticated","storefront":"143441"}`)
		default:
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"status":"challenge","kind":"two_factor","challenge_id":%q}`, f.challengeID)
		}
	case "/session/challenge":
		var body struct {
			ChallengeID string `json:"challenge_id"`
			Code        string `json:"code"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Code == "" {
			f.cancelCalls++
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":{"code":"authentication_failed"}}`)
			return
		}
		if body.ChallengeID != f.challengeID || body.Code != "654321" {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":{"code":"authentication_failed"}}`)
			return
		}
		f.loggedIn = true
		_, _ = io.WriteString(w, `{"state":"authenticated","storefront":"143441"}`)
	default:
		http.NotFound(w, r)
	}
}

func TestAppleMusicWrapperV2TransientBusyDoesNotAlert(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			http.NotFound(w, r)
		case "/health":
			_, _ = io.WriteString(w, `{"status":"ok","version":"1.0.1"}`)
		case "/info":
			_, _ = io.WriteString(w, `{"version":"1.0.1","protocol_version":1,"profile":"apple-music-1109-x86_64","architecture":"x86_64","decryption":"client_side","context_supported":true}`)
		case "/session":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"worker_busy"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", server.URL)

	status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["healthy"] != true || status["logged_in"] != false || status["alac_ready"] != false {
		t.Fatalf("transient busy status=%v", status)
	}
	doc, err := application.appleMusicHealthSnapshot()
	if err != nil {
		t.Fatalf("health snapshot: %v", err)
	}
	if len(doc.Events) != 0 {
		t.Fatalf("transient worker_busy emitted health events: %+v", doc.Events)
	}

	// Simulate sustained worker_busy exceeding the 10-minute grace window:
	// must escalate to a health alert so a deadlocked worker is never masked forever.
	application.wrapperBusyMu.Lock()
	application.wrapperBusySince = application.now().Add(-11 * time.Minute)
	application.wrapperBusyMu.Unlock()
	_ = decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	doc, err = application.appleMusicHealthSnapshot()
	if err != nil {
		t.Fatalf("health snapshot after sustained busy: %v", err)
	}
	if len(doc.Events) == 0 {
		t.Fatalf("sustained worker_busy (>10m) failed to escalate health alert")
	}
}

func TestAppleMusicWrapperV2CachesProtocolAndAvoidsHealthzSpam(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	var healthzHits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			healthzHits++
			http.NotFound(w, r)
		case "/health":
			_, _ = io.WriteString(w, `{"status":"ok","version":"1.0.1"}`)
		case "/info":
			_, _ = io.WriteString(w, `{"version":"1.0.1","protocol_version":1,"profile":"apple-music-1109-x86_64","architecture":"x86_64","decryption":"client_side","context_supported":true}`)
		case "/session":
			_, _ = io.WriteString(w, `{"state":"authenticated","storefront":"143441"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", server.URL)

	for i := 0; i < 4; i++ {
		status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
		if status["healthy"] != true || status["logged_in"] != true {
			t.Fatalf("probe %d status=%v", i, status)
		}
	}
	if healthzHits != 1 {
		t.Fatalf("expected exactly 1 /healthz discovery hit for wrapper-v2, got %d", healthzHits)
	}
}

func TestAppleMusicWrapperV2StatusAndTwoFactorLogin(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	fake := newFakeWrapperV2(t)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)

	status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["configured"] != true || status["healthy"] != true || status["apk_ready"] != true ||
		status["logged_in"] != false || status["alac_ready"] != false {
		t.Fatalf("initial v2 status=%v", status)
	}

	password := "twofactor-secret-password"
	recorder := appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "dd123@outlook.com", "password": password, "prefer_sms": true,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), password) {
		t.Fatal("password leaked in v2 start response")
	}
	started := decodeBody(t, recorder)
	sessionID, _ := started["session_id"].(string)
	if sessionID != "challenge-1" || started["state"] != "awaiting_code" {
		t.Fatalf("v2 started=%v", started)
	}
	startMessage, _ := started["message"].(string)
	if !strings.Contains(startMessage, "受信任设备弹窗或短信验证码") || !strings.Contains(startMessage, "6 位验证码") {
		t.Fatalf("v2 start message not accurate: %q", startMessage)
	}
	if strings.Contains(startMessage, "短信验证码已发送") {
		t.Fatalf("v2 fabricated SMS confirmation: %q", startMessage)
	}

	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/verify", map[string]any{
		"session_id": sessionID, "code": "654321",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("verify status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "654321") || strings.Contains(recorder.Body.String(), password) {
		t.Fatal("login secret leaked in v2 verify response")
	}
	verified := decodeBody(t, recorder)
	if verified["state"] != "authenticated" || verified["healthy"] != true || verified["alac_ready"] != true {
		t.Fatalf("v2 verified=%v", verified)
	}
	status = decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["logged_in"] != true || status["healthy"] != true || status["alac_ready"] != true || status["apk_ready"] != true {
		t.Fatalf("v2 status after verify=%v", status)
	}
	if status["login_session"].(map[string]any)["state"] != "idle" {
		t.Fatalf("v2 login session not cleared: %v", status["login_session"])
	}
}

func TestAppleMusicWrapperV2DirectLoginAndErrorRedaction(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	fake := newFakeWrapperV2(t)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)

	badPassword := "bad-secret-password"
	recorder := appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "bad@outlook.com", "password": badPassword, "prefer_sms": true,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("bad login status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), badPassword) {
		t.Fatal("password leaked in failed v2 login response")
	}
	failed := decodeBody(t, recorder)
	if failed["state"] != "failed" || !strings.Contains(fmt.Sprint(failed["message"]), "认证失败") {
		t.Fatalf("failed v2 login=%v", failed)
	}

	directPassword := "direct-secret-password"
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "direct@outlook.com", "password": directPassword, "prefer_sms": false,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("direct login status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), directPassword) {
		t.Fatal("password leaked in direct v2 login response")
	}
	direct := decodeBody(t, recorder)
	if direct["state"] != "authenticated" {
		t.Fatalf("direct v2 login=%v", direct)
	}
	application.appleMusicLoginMu.Lock()
	authenticatedSessions := 0
	for _, session := range application.appleMusicLoginSessions {
		if session != nil && session.State == "authenticated" {
			authenticatedSessions++
		}
	}
	application.appleMusicLoginMu.Unlock()
	if authenticatedSessions != 0 {
		t.Fatalf("direct login sessions remain in memory: %d", authenticatedSessions)
	}
	status := decodeBody(t, getAuth(t, application, "/api/applemusic/wrapper/status"))
	if status["logged_in"] != true || status["alac_ready"] != true {
		t.Fatalf("direct v2 status=%v", status)
	}
}

func TestAppleMusicWrapperV2CancelPendingChallenge(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	fake := newFakeWrapperV2(t)
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", fake.server.URL)

	recorder := appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "cancel@outlook.com", "password": "cancel-secret-password", "prefer_sms": true,
	})
	sessionID, _ := decodeBody(t, recorder)["session_id"].(string)
	if sessionID == "" {
		t.Fatal("missing v2 challenge id")
	}
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/cancel", map[string]any{"session_id": sessionID})
	if recorder.Code != http.StatusOK {
		t.Fatalf("cancel status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	fake.mu.Lock()
	cancelCalls := fake.cancelCalls
	fake.mu.Unlock()
	if cancelCalls != 1 {
		t.Fatalf("v2 challenge cancel calls=%d", cancelCalls)
	}
	recorder = appJSONPost(t, application, "/api/applemusic/wrapper/login/verify", map[string]any{
		"session_id": sessionID, "code": "654321",
	})
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("verify after v2 cancel status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestAppleMusicWrapperLoginNotConfiguredNeverFakesSuccess(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	t.Setenv("MUSICOPS_WRAPPER_ENABLED", "0")
	t.Setenv("MUSICOPS_GAMDL_WRAPPER_URL", "")

	password := "no-wrapper-secret-password"
	recorder := appJSONPost(t, application, "/api/applemusic/wrapper/login/start", map[string]any{
		"email": "nobody@example.com", "password": password, "prefer_sms": true,
	})
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("start status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), password) {
		t.Fatal("password leaked in not-configured response")
	}
	body := decodeBody(t, recorder)
	if body["state"] != "failed" || body["code"] != "APPLEMUSIC_WRAPPER_LOGIN_NOT_CONFIGURED" {
		t.Fatalf("not-configured body=%v", body)
	}
	if !strings.Contains(fmt.Sprint(body["message"]), "尚未上传 Apple Music APK") || !strings.Contains(fmt.Sprint(body["message"]), "/am_auth") {
		t.Fatalf("not-configured message=%v", body)
	}
}

func TestAppleMusicWrapperV2LoginTransportErrorsAreRedactedAndClassified(t *testing.T) {
	if appleMusicWrapperLoginTimeout != 120*time.Second {
		t.Fatalf("login timeout=%s want 120s", appleMusicWrapperLoginTimeout)
	}
	cases := []struct {
		name   string
		err    error
		want   string
		forbid string
	}{
		{
			name:   "deadline",
			err:    fmt.Errorf("post http://secret-token@wrapper/session/login: %w", context.DeadlineExceeded),
			want:   "Apple Music 登录请求超时，请稍后重试",
			forbid: "secret-token",
		},
		{
			name:   "dns",
			err:    &net.DNSError{Err: "no such host", Name: "private-wrapper.internal"},
			want:   "地址解析失败",
			forbid: "private-wrapper.internal",
		},
		{
			name:   "dial",
			err:    &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("raw dial detail")},
			want:   "无法连接 Apple Music wrapper 服务",
			forbid: "raw dial detail",
		},
		{
			name:   "read",
			err:    &net.OpError{Op: "read", Net: "tcp", Err: io.ErrUnexpectedEOF},
			want:   "Apple Music wrapper 连接中断",
			forbid: "unexpected EOF",
		},
		{
			name:   "generic",
			err:    errors.New("raw transport detail secret-token"),
			want:   "网络异常",
			forbid: "secret-token",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := appleMusicWrapperV2LoginError(tc.err)
			if got == nil || !strings.Contains(got.Error(), tc.want) {
				t.Fatalf("got %v want message containing %q", got, tc.want)
			}
			if tc.forbid != "" && strings.Contains(got.Error(), tc.forbid) {
				t.Fatalf("error leaked %q: %v", tc.forbid, got)
			}
		})
	}
}
