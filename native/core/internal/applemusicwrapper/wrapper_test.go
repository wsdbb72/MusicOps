package applemusicwrapper

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestConfigFromEnvDefaultsAndValidates(t *testing.T) {
	env := map[string]string{}
	cfg, err := ConfigFromEnv(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != DefaultListen || cfg.AccountURL != "" {
		t.Fatalf("default cfg=%+v", cfg)
	}
	env["MUSICOPS_WRAPPER_LISTEN"] = "0.0.0.0:8090"
	env["MUSICOPS_WRAPPER_ACCOUNT_URL"] = "https://account.example.test/me"
	env["MUSICOPS_WRAPPER_ACCOUNT_TOKEN"] = "secret-account-token"
	env["MUSICOPS_WRAPPER_DECRYPT_URL"] = "https://decrypt.example.test/v1/decrypt"
	cfg, err = ConfigFromEnv(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "0.0.0.0:8090" || cfg.AccountToken != "secret-account-token" {
		t.Fatalf("cfg=%+v", cfg)
	}
	env["MUSICOPS_WRAPPER_LISTEN"] = "8.8.8.8:8090"
	if _, err := ConfigFromEnv(func(key string) string { return env[key] }); err == nil {
		t.Fatal("public listen address accepted")
	}
	env["MUSICOPS_WRAPPER_LISTEN"] = "127.0.0.1:8090"
	env["MUSICOPS_WRAPPER_ACCOUNT_URL"] = "https://user:pass@account.example.test/me"
	if _, err := ConfigFromEnv(func(key string) string { return env[key] }); err == nil {
		t.Fatal("credential-bearing URL accepted")
	}
}

func TestValidateListenRejectsPublicHosts(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8090", "localhost:8090", "[::1]:8090", "0.0.0.0:8090", "10.0.0.5:8090"} {
		if err := ValidateListen(addr); err != nil {
			t.Fatalf("%q rejected: %v", addr, err)
		}
	}
	for _, addr := range []string{"8.8.8.8:8090", "example.com:8090", ":8090", "127.0.0.1:0"} {
		if err := ValidateListen(addr); err == nil {
			t.Fatalf("%q accepted", addr)
		}
	}
}

func TestHealthAndAccountProbeWithoutLeakingToken(t *testing.T) {
	apk := filepath.Join(t.TempDir(), "apple-music.apk")
	if err := os.WriteFile(apk, []byte("fake-apk"), 0o600); err != nil {
		t.Fatal(err)
	}
	authorized := atomic.Bool{}
	authorized.Store(true)
	var sawAuth atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer wrapper-account-secret" {
			sawAuth.Store(true)
		}
		if !authorized.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"wrapper-account-secret"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	var logs bytes.Buffer
	cfg := Config{Listen: "127.0.0.1:0", AccountURL: upstream.URL, AccountToken: "wrapper-account-secret", APKPath: apk}
	server := New(cfg, upstream.Client(), log.New(&logs, "", 0))
	handler := server.Handler()

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz?token=query-secret", nil))
	var health Status
	if err := json.Unmarshal(recorder.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if !health.OK || !health.Configured || !health.AccountConfigured || health.ALACReady || health.APKReady {
		t.Fatalf("health without verified wrapper-v2 rootfs=%+v", health)
	}

	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/account", nil))
	var account Status
	if err := json.Unmarshal(recorder.Body.Bytes(), &account); err != nil {
		t.Fatal(err)
	}
	if !account.OK || !account.LoggedIn || account.ALACReady || !sawAuth.Load() {
		t.Fatalf("account=%+v sawAuth=%v", account, sawAuth.Load())
	}

	authorized.Store(false)
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/account", nil))
	if strings.Contains(recorder.Body.String(), "wrapper-account-secret") {
		t.Fatalf("token leaked in account response: %s", recorder.Body.String())
	}
	account = Status{}
	if err := json.Unmarshal(recorder.Body.Bytes(), &account); err != nil {
		t.Fatal(err)
	}
	if account.OK || account.LoggedIn || account.ALACReady || account.Code != "APPLEMUSIC_WRAPPER_AUTH_FAILED" {
		t.Fatalf("expired account=%+v", account)
	}
	if strings.Contains(logs.String(), "wrapper-account-secret") || strings.Contains(logs.String(), "query-secret") {
		t.Fatalf("secret leaked in logs: %q", logs.String())
	}
}

func TestDecryptProxyAndBounds(t *testing.T) {
	var received string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received = string(body)
		w.Header().Set("Content-Type", "audio/flac")
		_, _ = w.Write([]byte("FLACDATA"))
	}))
	defer upstream.Close()
	cfg := Config{Listen: "127.0.0.1:0", DecryptURL: upstream.URL}
	handler := New(cfg, upstream.Client(), nil).Handler()

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/decrypt", strings.NewReader("ciphertext")))
	if recorder.Code != http.StatusOK || recorder.Body.String() != "FLACDATA" || received != "ciphertext" {
		t.Fatalf("code=%d body=%q received=%q", recorder.Code, recorder.Body.String(), received)
	}
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/decrypt", nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /v1/decrypt code=%d", recorder.Code)
	}
	unconfigured := New(Config{Listen: "127.0.0.1:0"}, nil, nil).Handler()
	recorder = httptest.NewRecorder()
	unconfigured.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/decrypt", strings.NewReader("x")))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured decrypt code=%d", recorder.Code)
	}
}

func TestServeStopsOnContextCancel(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Listen: listener.Addr().String()}
	server := New(cfg, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.serveListener(ctx, listener) }()
	if err := Healthcheck(ctx, cfg); err != nil {
		cancel()
		t.Fatalf("healthcheck: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve returned %v", err)
	}
}
