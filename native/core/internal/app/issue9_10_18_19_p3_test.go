package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func openP3TestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(dir, "vault.key"))
	application, err := Open(filepath.Join(dir, "state"), filepath.Join(dir, "backups"), "test-password-16b")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })
	return application
}

func TestIssue9P3_LoopbackLyricsAuthSaved(t *testing.T) {
	app := openP3TestApp(t)
	settings := lyricsSettings{
		BaseURL:        "http://127.0.0.1:28883",
		LyricsPath:     "/lyrics",
		CandidatesPath: "/jsonapi",
		CoverPath:      "/cover",
		AuthHeader:     "Authorization",
		WriteMode:      "sidecar",
	}
	host := lyricsServiceHost(settings.BaseURL)
	if host != "127.0.0.1" {
		t.Fatalf("unexpected loopback host: %q", host)
	}
	if _, err := app.vault.Set(lyricsAuthRef, "secret-token", host); err != nil {
		t.Fatalf("vault.Set failed: %v", err)
	}
	saved, rev := app.lyricsAuthSaved(settings)
	if !saved || rev < 1 {
		t.Fatalf("expected loopback HTTP lyrics auth_saved=true, got saved=%v rev=%d", saved, rev)
	}
}

func TestIssue10P3_ConcurrentCookieSiteUpdatePreservesBoth(t *testing.T) {
	app := openP3TestApp(t)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := app.updateCookieSiteState("open.cd", cookieSiteState{Saved: true, Revision: 1, UpdatedNS: 1}); err != nil {
			t.Errorf("open.cd update failed: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := app.updateCookieSiteState("dicmusic", cookieSiteState{Saved: true, Revision: 2, UpdatedNS: 2}); err != nil {
			t.Errorf("dicmusic update failed: %v", err)
		}
	}()
	wg.Wait()

	got, err := app.loadCookieSettings()
	if err != nil {
		t.Fatalf("loadCookieSettings failed: %v", err)
	}
	if !got.Sites["open.cd"].Saved || !got.Sites["dicmusic"].Saved {
		t.Fatalf("expected both sites saved, got %+v", got.Sites)
	}
}

func TestIssue19P3_ConcurrentDownloadSettingsUpdatePreservesBoth(t *testing.T) {
	app := openP3TestApp(t)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := app.updateDownloadSettings(func(s *downloadSettings) {
			s.StreamingEnabled = true
		}); err != nil {
			t.Errorf("streaming update failed: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := app.updateDownloadSettings(func(s *downloadSettings) {
			s.TokenBudget = 42
		}); err != nil {
			t.Errorf("token_budget update failed: %v", err)
		}
	}()
	wg.Wait()

	got, err := app.loadDownloadSettings()
	if err != nil {
		t.Fatalf("loadDownloadSettings failed: %v", err)
	}
	if !got.StreamingEnabled || got.TokenBudget != 42 {
		t.Fatalf("expected both streaming_enabled=true and token_budget=42, got %+v", got)
	}
}

func TestIssue19P3_ValidateSolverURLRejectsOutOfRangePort(t *testing.T) {
	if err := validateSolverURL("http://127.0.0.1:65536"); err == nil {
		t.Fatal("expected port 65536 to be rejected")
	}
	if err := validateSolverURL("http://127.0.0.1:0"); err == nil {
		t.Fatal("expected port 0 to be rejected")
	}
	if err := validateSolverURL("http://127.0.0.1:8191"); err != nil {
		t.Fatalf("expected valid loopback solver URL, got %v", err)
	}
}

func TestIssue19P3_RecoverNeteasePlaylistIDsCanceledCtxReturnsFalse(t *testing.T) {
	app := openP3TestApp(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	plan := &SearchPlan{}
	if app.recoverNeteasePlaylistIDs(ctx, "pl-netease-12345", plan) {
		t.Fatal("expected false when context is canceled")
	}
}

func TestIssue10P3_LoadMigratedRoonSettings(t *testing.T) {
	app := openP3TestApp(t)
	raw, _ := json.Marshal(map[string]any{"enabled": true, "host": "192.168.1.50", "port": 9330})
	if _, err := app.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: roonSettingsKey, Absent: true}},
		[]dataengine.Mutation{{Key: roonSettingsKey, Value: raw}},
	); err != nil {
		t.Fatalf("seed roon settings failed: %v", err)
	}
	view := app.roonStatusView()
	if view["saved_host"] != "192.168.1.50" || view["saved_port"] != 9330 {
		t.Fatalf("expected migrated roon host/port in status view, got %+v", view)
	}
}

func TestIssue19P3_RecordPanicConcurrent(t *testing.T) {
	app := openP3TestApp(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			app.recordPanic("boom", "stack")
		}()
	}
	wg.Wait()
	// Ensure HTTP cookie check endpoint still responds cleanly with no saved cookies.
	req := httptest.NewRequest(http.MethodGet, "/v1/settings/cookies/check", nil)
	rec := httptest.NewRecorder()
	app.cookieCheck(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from cookieCheck, got %d", rec.Code)
	}
}
