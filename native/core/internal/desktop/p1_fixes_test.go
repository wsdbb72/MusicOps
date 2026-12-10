package desktop

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDynamicProxyFollowsHandleUpdate(t *testing.T) {
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pass, _ := r.BasicAuth()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("srv1:" + pass))
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pass, _ := r.BasicAuth()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("srv2:" + pass))
	}))
	defer srv2.Close()

	current := &CoreHandle{URL: srv1.URL, Password: "p1"}
	proxy := NewDynamicProxy(func() *CoreHandle { return current })

	rec1 := httptest.NewRecorder()
	proxy.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec1.Code != http.StatusOK || rec1.Body.String() != "srv1:p1" {
		t.Fatalf("unexpected first proxy response: %d %q", rec1.Code, rec1.Body.String())
	}

	current = &CoreHandle{URL: srv2.URL, Password: "p2"}
	rec2 := httptest.NewRecorder()
	proxy.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec2.Code != http.StatusOK || rec2.Body.String() != "srv2:p2" {
		t.Fatalf("unexpected second proxy response after restart: %d %q", rec2.Code, rec2.Body.String())
	}
}

func TestAttachCoreClearsStaleIncompleteRendezvous(t *testing.T) {
	profile := t.TempDir()
	stateDir := filepath.Dir(coreJSONPath(profile))
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// 仅写入一个不存在 PID 的 core.json，且不写 core-password
	if err := os.WriteFile(coreJSONPath(profile), []byte(`{"url":"http://127.0.0.1:1","pid":99999999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	core, err := attachCore(profile)
	if err != nil {
		t.Fatalf("expected stale incomplete rendezvous to be cleared, got error: %v", err)
	}
	if core != nil {
		t.Fatalf("expected nil core for dead PID, got %+v", core)
	}
	if _, statErr := os.Stat(coreJSONPath(profile)); !os.IsNotExist(statErr) {
		t.Fatalf("expected core.json to be removed")
	}
}
