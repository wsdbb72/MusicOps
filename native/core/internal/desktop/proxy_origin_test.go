package desktop

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxyStripsWailsOriginAndRefererOnPost(t *testing.T) {
	var gotHost, gotOrigin, gotReferer, gotAuth string
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotOrigin = r.Header.Get("Origin")
		gotReferer = r.Header.Get("Referer")
		gotAuth = r.Header.Get("Authorization")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if gotOrigin != "" || gotReferer != "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer core.Close()

	proxy := NewProxy(core.URL, "secret-pass")
	req := httptest.NewRequest(http.MethodPost, "http://wails.localhost/v1/settings/download", nil)
	req.Host = "wails.localhost"
	req.Header.Set("Origin", "http://wails.localhost")
	req.Header.Set("Referer", "http://wails.localhost/settings")
	rec := httptest.NewRecorder()

	proxy.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from proxied Wails POST, got %d (body=%s)", rec.Code, rec.Body.String())
	}
	if gotOrigin != "" {
		t.Fatalf("expected Origin stripped, got %q", gotOrigin)
	}
	if gotReferer != "" {
		t.Fatalf("expected Referer stripped, got %q", gotReferer)
	}
	if gotHost == "" || gotHost == "wails.localhost" {
		t.Fatalf("expected Host rewritten to core address, got %q", gotHost)
	}
	if gotAuth == "" {
		t.Fatalf("expected Basic Authorization header injected")
	}
}
