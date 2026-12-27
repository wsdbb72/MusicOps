package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func decodeNeteaseWeapiForm(t *testing.T, r *http.Request, secret []byte) map[string]any {
	t.Helper()
	if err := r.ParseForm(); err != nil {
		t.Errorf("parse weapi form: %v", err)
		return nil
	}
	values := url.Values{
		"params":    {r.PostForm.Get("params")},
		"encSecKey": {r.PostForm.Get("encSecKey")},
	}
	if values.Get("params") == "" || values.Get("encSecKey") == "" {
		t.Errorf("missing weapi params/encSecKey: %+v", r.PostForm)
		return nil
	}
	if want := neteaseWeapiRSASecret(secret); values.Get("encSecKey") != want {
		t.Errorf("encSecKey mismatch: got=%q want=%q", values.Get("encSecKey"), want)
	}
	raw, err := neteaseWeapiDecryptWithSecret(values, secret)
	if err != nil {
		t.Errorf("decrypt weapi payload: %v", err)
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Errorf("decode weapi JSON: %v (raw=%s)", err, raw)
		return nil
	}
	return payload
}

func TestNeteaseWeapiEncryptDecryptRoundTrip(t *testing.T) {
	secret := []byte("abcdefghijklmnop")
	payload := map[string]any{"key": "qr-key-1", "type": 1, "noCheckToken": true, "csrf_token": ""}
	values, err := neteaseWeapiEncryptWithSecret(payload, secret)
	if err != nil {
		t.Fatal(err)
	}
	if values.Get("params") == "" || values.Get("encSecKey") == "" {
		t.Fatalf("weapi form missing fields: %+v", values)
	}
	if len(values.Get("encSecKey")) != 256 {
		t.Fatalf("encSecKey length=%d, want 256", len(values.Get("encSecKey")))
	}
	if values.Get("encSecKey") != neteaseWeapiRSASecret(secret) {
		t.Fatal("encSecKey does not match RSA(reversed secret)")
	}
	raw, err := neteaseWeapiDecryptWithSecret(values, secret)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["key"] != "qr-key-1" || decoded["type"] != float64(1) || decoded["noCheckToken"] != true {
		t.Fatalf("round-trip payload mismatch: %+v", decoded)
	}
	// A different secret must not decrypt the payload.
	if _, err := neteaseWeapiDecryptWithSecret(values, []byte("ponmlkjihgfedcba")); err == nil {
		t.Fatal("decrypt with wrong secret should fail")
	}
}

func TestNeteaseQRRejectedAndSessionCookiePassThrough(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	secret := []byte("0123456789abcdef")
	application.neteaseWeapiTestSecret = secret

	var stage string
	var pollCookies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/weapi/login/qrcode/unikey":
			_ = decodeNeteaseWeapiForm(t, r, secret)
			http.SetCookie(w, &http.Cookie{Name: "NMTID", Value: "session-nmtid-abc", Domain: ".music.163.com", Path: "/"})
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "unikey": "qr-key-reject"})
		case "/weapi/login/qrcode/client/login":
			pollCookies = append(pollCookies, r.Header.Get("Cookie"))
			switch stage {
			case "rejected":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 8821, "message": "请切换其他登录方式或升级新版本再试"})
			case "auth":
				http.SetCookie(w, &http.Cookie{Name: "MUSIC_U", Value: "merged-music-u", Domain: ".music.163.com", Path: "/", HttpOnly: true})
				http.SetCookie(w, &http.Cookie{Name: "__csrf", Value: "merged-csrf", Domain: ".music.163.com", Path: "/"})
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 803, "message": "授权登录成功"})
			}
		case "/api/w/nuser/account/get":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "profile": nil})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	application.neteaseBases = map[string]string{"api": server.URL}

	started := post(t, application, "/v1/settings/streaming/netease/qr/start", map[string]any{})
	if started["key"] != "qr-key-reject" {
		t.Fatalf("qr start=%+v", started)
	}

	stage = "rejected"
	rejected := post(t, application, "/v1/settings/streaming/netease/qr/poll", map[string]any{"key": "qr-key-reject"})
	if rejected["ok"] != true || rejected["status"] != "rejected" || rejected["code"] != float64(8821) || rejected["message"] != "请切换其他登录方式或升级新版本再试" {
		t.Fatalf("rejected response=%+v", rejected)
	}
	if len(pollCookies) != 1 || !strings.Contains(pollCookies[0], "NMTID=session-nmtid-abc") {
		t.Fatalf("expected qr/poll to carry qr/start NMTID, got %v", pollCookies)
	}
	if _, ok := application.neteaseQRGetSession("qr-key-reject"); ok {
		t.Fatal("rejected session should be cleared")
	}

	// Fresh start then 803 without poll-side NMTID must merge start NMTID with poll cookies.
	started = post(t, application, "/v1/settings/streaming/netease/qr/start", map[string]any{})
	if started["key"] != "qr-key-reject" {
		t.Fatalf("second qr start=%+v", started)
	}
	stage = "auth"
	authorized := post(t, application, "/v1/settings/streaming/netease/qr/poll", map[string]any{"key": "qr-key-reject"})
	if authorized["status"] != "authorized" || authorized["saved"] != true {
		t.Fatalf("auth response=%+v", authorized)
	}
	rawVault, found, err := application.vault.Get(neteaseStreamingRef, neteaseHost)
	if err != nil || !found {
		t.Fatalf("vault missing: found=%v err=%v", found, err)
	}
	header := application.neteaseCookie()
	for _, want := range []string{"MUSIC_U=merged-music-u", "__csrf=merged-csrf", "NMTID=session-nmtid-abc", "os=pc", "appver=" + neteaseQRDesktopAppver} {
		if !strings.Contains(header, want) {
			t.Fatalf("vault cookie missing %q: %q (raw=%d bytes)", want, header, len(rawVault))
		}
	}
	if _, ok := application.neteaseQRGetSession("qr-key-reject"); ok {
		t.Fatal("authorized session should be cleared")
	}
}

func TestNeteaseQRSessionCacheExpires(t *testing.T) {
	now := time.Now()
	application := &App{now: func() time.Time { return now }}
	application.neteaseQRPutSession("expired-key", "NMTID=old")
	now = now.Add(neteaseQRSessionTTL + time.Second)
	if _, ok := application.neteaseQRGetSession("expired-key"); ok {
		t.Fatal("expired qr session should be evicted")
	}
	if len(application.neteaseQRSessions) != 0 {
		t.Fatalf("expired sessions not cleaned: %d", len(application.neteaseQRSessions))
	}
}
