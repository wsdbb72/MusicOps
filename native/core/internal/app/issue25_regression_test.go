package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/netproxy"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

func TestIssue25_H1_RoonStoredTargetReadsRealHostAndLegacyFallback(t *testing.T) {
	a := openP3TestApp(t)
	if _, _, ok := a.storedRoonTarget(); ok {
		t.Fatal("expected no target when vault has no roon token")
	}
	// 1. Real host binding (e.g. 192.168.1.42)
	if _, err := a.vault.Set(roonTokenRef, "tok-real", "192.168.1.42"); err != nil {
		t.Fatalf("vault.Set real host: %v", err)
	}
	host, port, ok := a.storedRoonTarget()
	if !ok || host != "192.168.1.42" || port != 9330 {
		t.Fatalf("expected (192.168.1.42, 9330, true), got (%q, %d, %v)", host, port, ok)
	}
	// 2. Legacy literal "roon" binding still triggers auto-connect
	if _, err := a.vault.Set(roonTokenRef, "tok-legacy", "roon"); err != nil {
		t.Fatalf("vault.Set legacy: %v", err)
	}
	host, port, ok = a.storedRoonTarget()
	if !ok || host != "127.0.0.1" || port != 9330 {
		t.Fatalf("expected legacy fallback (127.0.0.1, 9330, true), got (%q, %d, %v)", host, port, ok)
	}
}

func TestIssue25_M4_BareAlbumUpgradeSearchNotConfirmedAsSingleTrack(t *testing.T) {
	a := openP3TestApp(t)
	tok := taskrepo.Token{ID: "t-1", Fence: 1}
	for _, scene := range []string{"search", "upgrade", "playlist"} {
		plan := &SearchPlan{
			RootJobID:        "job-album-" + scene,
			Scene:            scene,
			Query:            "Kind of Blue",
			ExpectedTitle:    "Kind of Blue",
			ExpectedArtist:   "Miles Davis",
			StreamingEnabled: true,
		}
		if a.confirmExternalSearchIdentity(context.Background(), tok, plan) {
			t.Fatalf("scene=%q bare album search must not be confirmed as single track", scene)
		}
		if plan.NeteaseTrackOnly || plan.Identity.TracklistVerified {
			t.Fatalf("scene=%q bare album search mutated track-only/identity: %+v", scene, plan)
		}
	}
}

func TestIssue25_M6_QBittorrentLoginMigratesLegacyHostRef(t *testing.T) {
	a := openP3TestApp(t)
	baseURL := "http://127.0.0.1:8080"
	if _, err := a.saveQBittorrentSettings(qbittorrentSettings{BaseURL: baseURL}); err != nil {
		t.Fatalf("saveQBittorrentSettings: %v", err)
	}
	legacyRef := vaultUserRef("qbt", "127.0.0.1")
	payload, _ := json.Marshal(qbtLogin{Username: "admin", Password: "secret-password"})
	if _, err := a.vault.Set(legacyRef, string(payload), "127.0.0.1"); err != nil {
		t.Fatalf("vault.Set legacy qbt ref: %v", err)
	}
	login, gotBase, ok := a.savedQBittorrentLogin()
	if !ok || gotBase != baseURL || login.Username != "admin" || login.Password != "secret-password" {
		t.Fatalf("expected legacy qbt login to load, got ok=%v base=%q login=%+v", ok, gotBase, login)
	}
	newRef, host, err := qbtLoginRef(baseURL)
	if err != nil {
		t.Fatalf("qbtLoginRef: %v", err)
	}
	if _, found, err := a.vault.Get(newRef, host); err != nil || !found {
		t.Fatalf("expected legacy qbt login migrated to %s, found=%v err=%v", newRef, found, err)
	}
	saved, rev := a.qbtLoginSaved()
	if !saved || rev < 1 {
		t.Fatalf("expected qbtLoginSaved=(true, >=1), got (%v, %d)", saved, rev)
	}
}

func TestIssue25_M7_IntakeClientUsesConfiguredNetproxy(t *testing.T) {
	prev, _ := netproxy.Current()
	t.Cleanup(func() { _, _ = netproxy.Configure(prev) })

	if _, err := netproxy.Configure("http://127.0.0.1:17890"); err != nil {
		t.Fatalf("netproxy.Configure: %v", err)
	}
	client := newSafeIntakeHTTPClient(5 * time.Second)
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("expected *http.Transport with netproxy Proxy func")
	}
	req, _ := http.NewRequest(http.MethodGet, "https://music.163.com/song?id=1", nil)
	proxyURL, err := tr.Proxy(req)
	if err != nil || proxyURL == nil || proxyURL.Host != "127.0.0.1:17890" {
		t.Fatalf("expected proxy 127.0.0.1:17890, got %v (err=%v)", proxyURL, err)
	}
	if !isConfiguredProxyDialAddr("127.0.0.1:17890") {
		t.Fatal("expected configured proxy dial address to be allowed")
	}
	if isConfiguredProxyDialAddr("127.0.0.1:9999") {
		t.Fatal("expected non-proxy loopback address to remain blocked")
	}
}

func TestIssue25_L1_ForgetCleansAllSecretKeys(t *testing.T) {
	a := openP3TestApp(t)
	a.remember("root-1", "session-cookie")
	a.rememberDownload("root-1", "dicmusic", "dic-auth")
	a.rememberDownload("root-1", "orpheus", "ops-auth")
	a.forget("root-1")
	if got := a.secret("root-1"); got != "" {
		t.Fatalf("expected cleared session secret, got %q", got)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.secrets["root-1/dicmusic"]; ok {
		t.Fatal("expected dicmusic secret cleared")
	}
	if _, ok := a.secrets["root-1/orpheus"]; ok {
		t.Fatal("expected orpheus secret cleared")
	}
}

func TestIssue25_L3_AppleMusicPlaylistPaginates(t *testing.T) {
	a := openP3TestApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer apple-api-token" {
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		}
		if strings.Contains(r.URL.RawQuery, "offset=2") {
			_, _ = w.Write([]byte(`{"data":[{"attributes":{"name":"Track 3","artistName":"Artist C","albumName":"Album C","durationInMillis":180000}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"pl.u-123","attributes":{"name":"AM Test"},"relationships":{"tracks":{"data":[{"attributes":{"name":"Track 1","artistName":"Artist A","albumName":"Album A","durationInMillis":120000}},{"attributes":{"name":"Track 2","artistName":"Artist B","albumName":"Album B","durationInMillis":150000}}],"next":"/v1/catalog/us/playlists/pl.u-123/tracks?offset=2"}}}]}`))
	}))
	defer srv.Close()
	spec := remotePlatform{Name: "Apple Music", Host: "api.music.apple.com", Origin: srv.URL, Path: appleMusicPlaylistPath("us")}
	got, err := a.fetchAppleMusicWithCredentials(context.Background(), spec, srv.URL, "us", "pl.u-123", "", "apple-api-token")
	if err != nil {
		t.Fatalf("fetchAppleMusicWithCredentials applemusic: %v", err)
	}
	if got.Truncated {
		t.Fatalf("expected complete paginated Apple Music playlist, got Truncated=true")
	}
	if len(got.Tracks) != 3 {
		t.Fatalf("expected 3 tracks across 2 pages, got %d: %+v", len(got.Tracks), got.Tracks)
	}
	if got.Storefront != "us" {
		t.Fatalf("storefront = %q, want us", got.Storefront)
	}
}

func TestIssue25_L4_XLSXAcceptsWideColumnAbove256(t *testing.T) {
	if _, col, ok := cellPosition("JA1"); !ok || col != 261 {
		t.Fatalf("expected column JA (261, 1-based) to be accepted, got col=%d ok=%v", col, ok)
	}
	if _, _, ok := cellPosition("XFD1"); !ok {
		t.Fatal("expected Excel max column XFD (16384) to be accepted")
	}
	if _, _, ok := cellPosition("XFE1"); ok {
		t.Fatal("expected column beyond XFD (>16384) to be rejected")
	}
}

func TestIssue25_L5_L7_CopyIncomingStreamsAndNoTempLeft(t *testing.T) {
	a := openP3TestApp(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "seed.flac")
	dst := filepath.Join(dir, "dl-1-01-seed.flac")
	content := []byte("fLaC" + strings.Repeat("A", 128*1024))
	if err := os.WriteFile(src, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.copyIncoming(src, dst); err != nil {
		t.Fatalf("first copyIncoming failed: %v", err)
	}
	// Idempotent re-copy
	if err := a.copyIncoming(src, dst); err != nil {
		t.Fatalf("idempotent copyIncoming failed: %v", err)
	}
	if _, err := os.Stat(dst + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("expected no .tmp file left behind, err=%v", err)
	}
	// Conflict with different file
	other := filepath.Join(dir, "other.flac")
	if err := os.WriteFile(other, []byte("fLaC-different"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.copyIncoming(other, dst); err == nil {
		t.Fatal("expected conflict error when dest holds different bytes")
	}
}

func TestIssue25_L13_IncomingNameValidationConsistent(t *testing.T) {
	for _, name := range []string{" track.wav", "track.wav ", "  ", "../a.wav", "a/b.wav"} {
		if validIncomingName(name) != safeIncomingName(name) || validIncomingName(name) {
			t.Fatalf("name %q: valid=%v safe=%v, expected both false", name, validIncomingName(name), safeIncomingName(name))
		}
	}
	if !validIncomingName("track.wav") || !safeIncomingName("track.wav") {
		t.Fatal("expected plain basename track.wav to be accepted by both")
	}
}
