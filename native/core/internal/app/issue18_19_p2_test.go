package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

func TestCleanControlledPublishName(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{"slashes", "AC/DC \\ Live"},
		{"windows illegal", `Track: *?"<>| Name.`},
		{"reserved device", "CON"},
		{"overlong ascii", strings.Repeat("a", 150)},
		{"overlong utf8", strings.Repeat("音乐", 50)},
		{"empty", "   "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cleanControlledPublishName(tc.input)
			if got == "" || got == "." || got == ".." {
				t.Fatalf("unexpected empty/dot result: %q", got)
			}
			if len(got) > 80 {
				t.Fatalf("result exceeds 80 bytes: len=%d %q", len(got), got)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result is not valid UTF-8: %q", got)
			}
			if strings.ContainsAny(got, `/\<>:"|?*`) {
				t.Fatalf("result still contains illegal path chars: %q", got)
			}
		})
	}
}

func TestDetectMediaURLKindRejectsSubstringSpoofing(t *testing.T) {
	spoofed := []string{
		"http://127.0.0.1:8080/qobuz.com/album/123",
		"http://169.254.169.254/latest/meta-data/?r=open.spotify.com/track/1",
		"https://evil-qobuz.com/album/123",
		"file:///etc/passwd?qobuz.com/album/1",
	}
	for _, raw := range spoofed {
		_, platform := detectMediaURLKind(raw)
		if platform != "auto" {
			t.Fatalf("expected spoofed URL %q to be classified as auto, got %q", raw, platform)
		}
		if _, err := validateIntakeFetchURL(raw); err == nil {
			t.Fatalf("expected validateIntakeFetchURL to reject %q", raw)
		}
	}

	valid := []struct {
		url      string
		wantKind string
		wantPlat string
	}{
		{"https://open.qobuz.com/album/abc123", "album", "qobuz"},
		{"https://open.spotify.com/track/xyz", "track", "spotify"},
		{"https://music.163.com/#/song?id=12345", "track", "netease"},
		{"https://music.apple.com/us/album/test/123?i=456", "track", "apple"},
	}
	for _, tc := range valid {
		kind, plat := detectMediaURLKind(tc.url)
		if kind != tc.wantKind || plat != tc.wantPlat {
			t.Fatalf("detectMediaURLKind(%q) = (%q,%q), want (%q,%q)", tc.url, kind, plat, tc.wantKind, tc.wantPlat)
		}
		if _, err := validateIntakeFetchURL(tc.url); err != nil {
			t.Fatalf("validateIntakeFetchURL(%q) unexpectedly failed: %v", tc.url, err)
		}
	}
}

func TestConfirmExternalSearchIdentitySkipsBareAlbumSearch(t *testing.T) {
	application := &App{}
	plan := SearchPlan{
		Scene:            "search",
		Query:            "Artist Album",
		ExpectedTitle:    "Some Album Name",
		ExpectedArtist:   "Some Artist",
		StreamingEnabled: true,
	}
	ok := application.confirmExternalSearchIdentity(context.Background(), taskrepo.Token{ID: "t1", Fence: 1}, &plan)
	if ok {
		t.Fatal("expected bare album search not to be auto-confirmed as a single track")
	}
	if plan.Identity.IdentityConfirmed || plan.Identity.TracklistVerified {
		t.Fatal("expected bare album search identity to remain unconfirmed")
	}
}

func TestEngineProcessHasExitedSynchronized(t *testing.T) {
	ch := make(chan struct{})
	p := &engineProcess{exited: ch}
	if p.hasExited() {
		t.Fatal("expected running engineProcess not to report exited")
	}
	close(ch)
	if !p.hasExited() {
		t.Fatal("expected closed engineProcess to report exited")
	}
}

func TestLibraryDirUsesCachedSettingOnStoreReadError(t *testing.T) {
	dir := t.TempDir()
	backup := t.TempDir()
	application, err := Open(dir, backup, "test-password-16-chars")
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	customLib := t.TempDir()
	customWork := t.TempDir()
	if _, err := application.saveLibrarySettings(librarySettings{
		LibraryDir: customLib,
		WorkDir:    customWork,
	}); err != nil {
		t.Fatal(err)
	}
	// Corrupt the stored JSON so loadLibrarySettings returns an error.
	if _, err := application.engine.CompareAndSwap(nil, []dataengine.Mutation{{
		Key:   librarySettingsKey,
		Value: []byte("{corrupt-json"),
	}}); err != nil {
		t.Fatal(err)
	}
	if got := application.libraryDir(); got != customLib {
		t.Fatalf("libraryDir() = %q, want cached %q instead of silent fallback", got, customLib)
	}
	if got := application.workDir(); got != customWork {
		t.Fatalf("workDir() = %q, want cached %q instead of silent fallback", got, customWork)
	}
}

func TestEngineHealthyBlocksRedirectsAndNonLoopback(t *testing.T) {
	if engineHealthy("https://example.com", "secret-token") {
		t.Fatal("expected non-loopback engine URL to be rejected")
	}

	var redirectedHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	var seenToken string
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken = r.Header.Get(engineTokenHeader)
		http.Redirect(w, r, target.URL+"/leak", http.StatusFound)
	}))
	defer redirecting.Close()

	if engineHealthy(redirecting.URL, "secret-token") {
		t.Fatal("expected 302 redirect health response to be treated as unhealthy")
	}
	if seenToken != "secret-token" {
		t.Fatalf("expected loopback probe to send service token, got %q", seenToken)
	}
	if redirectedHits.Load() != 0 {
		t.Fatalf("expected redirect target not to be contacted, got %d hits", redirectedHits.Load())
	}

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" || r.Header.Get(engineTokenHeader) != "ok-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer healthy.Close()

	if !engineHealthy(healthy.URL, "ok-token") {
		t.Fatal("expected healthy loopback engine with matching token to pass")
	}
}
