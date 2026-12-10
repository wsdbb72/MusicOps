package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSafeIncomingName(t *testing.T) {
	valid := []string{"track01.wav", "album - 01.flac", "a.mp3"}
	for _, name := range valid {
		if !safeIncomingName(name) {
			t.Fatalf("expected valid incoming name %q", name)
		}
	}
	invalid := []string{"", " ", ".", "..", "../a.wav", `..\a.wav`, "sub/a.wav", "/abs.wav", " a.wav"}
	for _, name := range invalid {
		if safeIncomingName(name) {
			t.Fatalf("expected invalid incoming name %q to be rejected", name)
		}
	}
}

func TestLoopbackURLStrict(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:8080",
		"http://127.0.0.1/api",
		"http://localhost:1234",
		"http://[::1]:9000",
	}
	for _, u := range valid {
		if !loopbackURL(u) {
			t.Fatalf("expected loopback URL %q to be allowed", u)
		}
	}
	invalid := []string{
		"http://127.0.0.1@evil.example/",
		"http://localhost.evil.example/",
		"https://127.0.0.1/",
		"http://192.168.1.1/",
		"http://api.discogs.com/",
		"",
	}
	for _, u := range invalid {
		if loopbackURL(u) {
			t.Fatalf("expected non-loopback URL %q to be rejected", u)
		}
	}
}

func TestSameOriginMutationAllowed(t *testing.T) {
	// 无 Origin/Referer 的 CLI/桌面请求应放行
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/library/reindex", nil)
	if !sameOriginMutationAllowed(req) {
		t.Fatal("expected CLI/desktop POST without Origin/Referer to be allowed")
	}
	// 同源 Origin 放行
	reqSame := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/library/reindex", nil)
	reqSame.Header.Set("Origin", "http://127.0.0.1:8080")
	reqSame.Header.Set("Sec-Fetch-Site", "same-origin")
	if !sameOriginMutationAllowed(reqSame) {
		t.Fatal("expected same-origin POST to be allowed")
	}
	// 跨站 Origin 拒绝
	reqCross := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/library/reindex", nil)
	reqCross.Header.Set("Origin", "https://evil.example")
	if sameOriginMutationAllowed(reqCross) {
		t.Fatal("expected cross-origin POST to be rejected")
	}
	// Sec-Fetch-Site: cross-site 拒绝
	reqFetch := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/library/reindex", nil)
	reqFetch.Header.Set("Sec-Fetch-Site", "cross-site")
	if sameOriginMutationAllowed(reqFetch) {
		t.Fatal("expected Sec-Fetch-Site: cross-site POST to be rejected")
	}
	// text/plain Content-Type 被 decode 拒绝
	var out map[string]any
	reqText := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/jobs", strings.NewReader(`{"a":1}`))
	reqText.Header.Set("Content-Type", "text/plain")
	if err := decode(reqText, &out); err == nil {
		t.Fatal("expected decode to reject text/plain Content-Type")
	}
}
