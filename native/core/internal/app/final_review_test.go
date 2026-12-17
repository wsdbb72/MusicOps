package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

func TestDiscogsOverrideRejectedInProductionAndNeverSendsVaultToken(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	post(t, application, "/v1/settings/discogs", map[string]any{"token": "discogs-token-123"})

	var mu sync.Mutex
	seenAuth := []string{}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"title":"Some Artist - First Album","id":42}]}`)
	}))
	defer server.Close()

	fake := newFakeMusicBrainz(t, catalogSearchJSON, catalogDetailJSON, http.StatusOK)
	clock := &catalogFakeClock{t: time.Date(2026, 11, 9, 5, 0, 0, 0, time.UTC)}
	withCatalogClient(t, newCatalogTestClient(t, fake, clock.Now))

	body := catalogBody(catalogTrack("Opening", 200))
	body["discogs_base_url"] = server.URL
	status, decoded := callIdentify(t, application, body)
	if status != http.StatusBadRequest || calls != 0 {
		t.Fatalf("production identify override: status=%d calls=%d body=%v", status, calls, decoded)
	}
	if message, _ := decoded["error"].(string); !strings.Contains(message, "Discogs") {
		t.Fatalf("production identify override lacks clear error: %v", decoded)
	}
	rec := postCode(t, application, "/v1/settings/discogs/test", map[string]any{"base_url": server.URL})
	if rec.Code != http.StatusBadRequest || calls != 0 {
		t.Fatalf("production testDiscogs override: code=%d calls=%d body=%s", rec.Code, calls, rec.Body.String())
	}

	// 测试 seam 放行覆盖地址，但覆盖地址绝不读取或发送 Vault Token。
	application.allowDiscogsLoopbackOverride = true
	status, decoded = callIdentify(t, application, body)
	if status != http.StatusOK {
		t.Fatalf("seed identify override: status=%d body=%v", status, decoded)
	}
	mu.Lock()
	if calls == 0 {
		mu.Unlock()
		t.Fatal("seam override never reached the local Discogs server")
	}
	for _, auth := range seenAuth {
		if auth != "" {
			mu.Unlock()
			t.Fatalf("override address received Vault credentials: Authorization=%q", auth)
		}
	}
	mu.Unlock()
	if hits, _ := decoded["discogs"].([]any); len(hits) != 1 {
		t.Fatalf("seam override did not return candidates: %v", decoded)
	}
}

func newLyricsTestServer(t *testing.T, seen *[]string, mu *sync.Mutex) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*seen = append(*seen, r.Header.Get("Authorization"))
		mu.Unlock()
		switch r.URL.Path {
		case "/jsonapi":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"id":"1","title":"童年","artist":"罗大佑","album":"之乎者也","lyrics":"[00:01.00]hello"}]`)
		case "/lyrics":
			_, _ = io.WriteString(w, "[00:01.00]hello")
		case "/cover":
			http.Error(w, "not found", http.StatusNotFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestLyricsOverrideSameHostOtherPortRequiresAuthAndNeverReusesSavedCredential(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	var mu sync.Mutex
	seen1, seen2 := []string{}, []string{}
	server1 := newLyricsTestServer(t, &seen1, &mu)
	server2 := newLyricsTestServer(t, &seen2, &mu)
	saveLyricsService(t, application, server1.URL, "Authorization", "secret-one")
	// 保存后正常读取与连接测试仍使用已保存凭据。
	settingsBody := decodeBody(t, getAuth(t, application, "/v1/settings/lyrics"))["lyrics"].(map[string]any)
	if settingsBody["auth_saved"] != true {
		t.Fatalf("saved lyrics auth is not reported: %v", settingsBody)
	}
	tested := post(t, application, "/v1/settings/lyrics/test", map[string]any{})
	if tested["ok"] != true {
		t.Fatalf("saved lyrics test failed: %v", tested)
	}
	mu.Lock()
	if len(seen1) != 1 || seen1[0] != "secret-one" || len(seen2) != 0 {
		mu.Unlock()
		t.Fatalf("saved test auth hit: server1=%v server2=%v", seen1, seen2)
	}
	mu.Unlock()

	// 覆盖到同主机不同端口：HTTP 也必须显式提供鉴权值，且不得复用旧凭据。
	rec := postCode(t, application, "/v1/settings/lyrics/test", map[string]any{"base_url": server2.URL})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "地址已改变") {
		t.Fatalf("same-host other-port override without auth: code=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	if len(seen2) != 0 {
		mu.Unlock()
		t.Fatalf("rejected override still contacted other port with auth: %v", seen2)
	}
	mu.Unlock()

	fresh := post(t, application, "/v1/settings/lyrics/test", map[string]any{
		"base_url": server2.URL, "authorization": "fresh-two",
	})
	if fresh["ok"] != true {
		t.Fatalf("override with explicit auth failed: %v", fresh)
	}
	mu.Lock()
	if len(seen2) != 1 || seen2[0] != "fresh-two" {
		mu.Unlock()
		t.Fatalf("other port saw auth %v, want fresh-two only", seen2)
	}
	mu.Unlock()

	// artwork 读取已保存服务仍使用按 host:port 绑定的凭据。
	if lyrics, _, err := application.fetchArtwork("", "", "Artist", "Album", "Song"); err != nil || !strings.Contains(lyrics, "hello") {
		t.Fatalf("saved artwork fetch failed: lyrics=%q err=%v", lyrics, err)
	}
	ref1, host1, err := lyricsAuthRefFor(server1.URL)
	if err != nil {
		t.Fatal(err)
	}
	ref2, _, err := lyricsAuthRefFor(server2.URL)
	if err != nil {
		t.Fatal(err)
	}
	if ref1 == ref2 {
		t.Fatalf("lyrics Vault refs do not bind host:port: %q", ref1)
	}
	if raw, found, err := application.vault.Get(ref1, host1); err != nil || !found || raw != "secret-one" {
		t.Fatalf("saved credential not bound to host:port: raw=%q found=%v err=%v", raw, found, err)
	}
	if _, found, _ := application.vault.Get(ref2, host1); found {
		t.Fatal("credential was stored for the override port")
	}
	mu.Lock()
	for _, auth := range seen2 {
		if auth == "secret-one" {
			mu.Unlock()
			t.Fatal("saved credential leaked to the override port")
		}
	}
	mu.Unlock()
}

func TestLyricsLegacyHostOnlyCredentialMigratesToHostPort(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	var mu sync.Mutex
	seen1, seen2 := []string{}, []string{}
	server1 := newLyricsTestServer(t, &seen1, &mu)
	server2 := newLyricsTestServer(t, &seen2, &mu)
	settings := defaultLyricsSettings()
	settings.BaseURL = server1.URL
	if _, err := application.saveLyricsSettings(settings); err != nil {
		t.Fatalf("saveLyricsSettings: %v", err)
	}
	// 模拟升级前只按 hostname 绑定的旧记录。
	if _, err := application.vault.Set(lyricsAuthRef, "legacy-secret", "127.0.0.1"); err != nil {
		t.Fatalf("set legacy credential: %v", err)
	}
	rec := getAuth(t, application, "/v1/settings/lyrics")
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body.String())
	}
	view := decodeBody(t, rec)["lyrics"].(map[string]any)
	if view["auth_saved"] != true {
		t.Fatalf("legacy credential not readable after migration: %v", view)
	}
	ref, host, err := lyricsAuthRefFor(server1.URL)
	if err != nil {
		t.Fatal(err)
	}
	if raw, found, err := application.vault.Get(ref, host); err != nil || !found || raw != "legacy-secret" {
		t.Fatalf("legacy credential not migrated to %s/%s: raw=%q found=%v err=%v", ref, host, raw, found, err)
	}
	if _, found, _ := application.vault.Get(lyricsAuthRef, "127.0.0.1"); found {
		t.Fatal("legacy host-only credential was not removed after migration")
	}
	post(t, application, "/v1/settings/lyrics/test", map[string]any{})
	mu.Lock()
	if len(seen1) != 1 || seen1[0] != "legacy-secret" {
		mu.Unlock()
		t.Fatalf("migrated credential not sent to saved service: %v", seen1)
	}
	mu.Unlock()
	// 迁移后同主机换端口覆盖仍不得复用旧凭据。
	override := postCode(t, application, "/v1/settings/lyrics/test", map[string]any{"base_url": server2.URL})
	if override.Code != http.StatusBadRequest {
		t.Fatalf("post-migration other-port override: code=%d body=%s", override.Code, override.Body.String())
	}
	mu.Lock()
	if len(seen2) != 0 {
		mu.Unlock()
		t.Fatalf("other port contacted: %v", seen2)
	}
	mu.Unlock()
}

func TestCatalogBaseURLWhitelistAllowsConfiguredLocalMusicBrainzWithClearErrors(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	application.allowCatalogLoopbackOverride = false
	fake := newFakeCompletionCatalog(t, catalogCompletionDetail, "")
	other := newFakeCompletionCatalog(t, catalogCompletionDetail, "")
	apiPath, _ := writeTaggedFLAC(t, application, "catalog-whitelist.flac", flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", TrackNumber: 1,
	})
	baseBody := func(base string) map[string]any {
		return map[string]any{
			"path": apiPath, "artist": "Some Artist", "album": "First Album", "title": "Opening",
			"catalog_base_url": base,
		}
	}

	code, decoded := mediaPost(t, application, "/v1/library/metadata", baseBody(fake.server.URL))
	if code != http.StatusBadRequest || decoded["ok"] != false {
		t.Fatalf("unconfigured catalog override: code=%d body=%v", code, decoded)
	}
	if message, _ := decoded["error"].(string); !strings.Contains(message, "本机 MusicBrainz") || !strings.Contains(message, "MUSICOPS_CATALOG_BASE_URL") {
		t.Fatalf("unconfigured catalog override lacks clear error: %v", decoded)
	}

	if rec := postCode(t, application, "/v1/settings/library", map[string]any{"catalog_base_url": fake.server.URL}); rec.Code != http.StatusOK {
		t.Fatalf("save catalog whitelist: code=%d body=%s", rec.Code, rec.Body.String())
	}
	settingsView := decodeBody(t, postCode(t, application, "/v1/settings/library", map[string]any{}))["library"].(map[string]any)
	if settingsView["catalog_base_url"] != fake.server.URL || settingsView["effective_catalog_base_url"] != fake.server.URL {
		t.Fatalf("saved whitelist not exposed: %v", settingsView)
	}

	code, decoded = mediaPost(t, application, "/v1/library/metadata", baseBody(fake.server.URL))
	if code != http.StatusOK || decoded["written"] != true {
		t.Fatalf("whitelisted catalog override failed: code=%d body=%v", code, decoded)
	}

	// 不在白名单中的另一个本机端口必须返回明确中文错误，不能静默 400。
	badBody := baseBody(other.server.URL)
	code, decoded = mediaPost(t, application, "/v1/library/metadata", badBody)
	if code != http.StatusBadRequest {
		t.Fatalf("other loopback port accepted: code=%d body=%v", code, decoded)
	}
	if message, _ := decoded["error"].(string); !strings.Contains(message, "目录地址未被允许") {
		t.Fatalf("other loopback port lacks clear error: %v", decoded)
	}
	scrapeCode, scrapeDecoded := scrapePost(t, application, map[string]any{
		"paths": []string{apiPath}, "catalog_base_url": other.server.URL,
	})
	if scrapeCode != http.StatusBadRequest {
		t.Fatalf("scrape other loopback port accepted: code=%d body=%v", scrapeCode, scrapeDecoded)
	}
	if message, _ := scrapeDecoded["error"].(string); !strings.Contains(message, "目录地址未被允许") {
		t.Fatalf("scrape other loopback port lacks clear error: %v", scrapeDecoded)
	}

	// /v1/library 向 WebUI 提供当前允许的地址；环境变量白名单也生效。
	libView := decodeBody(t, getAuth(t, application, "/v1/library"))
	if libView["catalog_base_url"] != fake.server.URL {
		t.Fatalf("/v1/library catalog_base_url = %v, want %s", libView["catalog_base_url"], fake.server.URL)
	}
	if rec := postCode(t, application, "/v1/settings/library", map[string]any{"catalog_base_url": ""}); rec.Code != http.StatusOK {
		t.Fatalf("clear catalog whitelist: code=%d body=%s", rec.Code, rec.Body.String())
	}
	t.Setenv(catalogBaseEnv, other.server.URL)
	if base, err := application.catalogOverrideBase(other.server.URL); err != nil || base != other.server.URL {
		t.Fatalf("env whitelist not applied: base=%q err=%v", base, err)
	}
	if rec := postCode(t, application, "/v1/settings/library", map[string]any{"catalog_base_url": "http://example.com"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("public HTTP catalog whitelist accepted: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(appJS, "library-catalog-url") || !strings.Contains(appJS, "须先在设置中保存同一地址") {
		t.Fatal("WebUI lacks the local MusicBrainz whitelist field or its guidance")
	}
}

func decodeRecorderJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return decoded
}

func TestAISettingsConcurrentURLAndKeyStayConsistent(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	if rec := postCode(t, application, "/v1/settings/ai", map[string]any{"base_url": "https://ai-initial.example", "model": "m"}); rec.Code != http.StatusOK {
		t.Fatalf("seed AI settings: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 8; i++ {
		newBase := fmt.Sprintf("https://ai-%d.example", i)
		key := fmt.Sprintf("key-%d-abcdefgh", i)
		start := make(chan struct{})
		var tokenRec, urlRec *httptest.ResponseRecorder
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			tokenRec = postCode(t, application, "/v1/settings/ai", map[string]any{"api_key": key})
		}()
		go func() {
			defer wg.Done()
			<-start
			urlRec = postCode(t, application, "/v1/settings/ai", map[string]any{"base_url": newBase})
		}()
		close(start)
		wg.Wait()
		if tokenRec.Code != http.StatusOK || urlRec.Code != http.StatusOK {
			t.Fatalf("iteration %d: token=%d %s url=%d %s", i, tokenRec.Code, tokenRec.Body.String(), urlRec.Code, urlRec.Body.String())
		}
		tokenView := decodeRecorderJSON(t, tokenRec)["ai"].(map[string]any)
		finalView := decodeRecorderJSON(t, getAuth(t, application, "/v1/settings/ai"))["ai"].(map[string]any)
		finalBase, _ := finalView["base_url"].(string)
		if finalBase != newBase {
			t.Fatalf("final AI URL = %q, want %s", finalBase, newBase)
		}
		if tokenView["base_url"] == finalBase {
			if tokenView["key_saved"] != true || finalView["key_saved"] != true {
				t.Fatalf("iteration %d: concurrent token/url mismatch: token=%v final=%v", i, tokenView, finalView)
			}
			_, host, _ := cleanURL(finalBase, false)
			if raw, found, err := application.vault.Get(aiKeyRef, host); err != nil || !found || raw != key {
				t.Fatalf("iteration %d: key not stored for final host %s: raw=%q found=%v err=%v", i, host, raw, found, err)
			}
		}
	}
}

func TestLyricsSettingsConcurrentURLAndAuthStayConsistent(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	if rec := postCode(t, application, "/v1/settings/lyrics", map[string]any{
		"base_url": "https://lyrics-initial.example", "lyrics_path": "/lyrics",
		"candidates_path": "/jsonapi", "cover_path": "/cover", "auth_header": "Authorization", "write_mode": "sidecar",
	}); rec.Code != http.StatusOK {
		t.Fatalf("seed lyrics settings: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 8; i++ {
		newBase := fmt.Sprintf("https://lyrics-%d.example", i)
		authValue := fmt.Sprintf("token-%d-secret", i)
		start := make(chan struct{})
		var tokenRec, urlRec *httptest.ResponseRecorder
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			tokenRec = postCode(t, application, "/v1/settings/lyrics", map[string]any{"authorization": authValue})
		}()
		go func() {
			defer wg.Done()
			<-start
			urlRec = postCode(t, application, "/v1/settings/lyrics", map[string]any{"base_url": newBase})
		}()
		close(start)
		wg.Wait()
		if tokenRec.Code != http.StatusOK || urlRec.Code != http.StatusOK {
			t.Fatalf("iteration %d: token=%d %s url=%d %s", i, tokenRec.Code, tokenRec.Body.String(), urlRec.Code, urlRec.Body.String())
		}
		tokenView := decodeRecorderJSON(t, tokenRec)["lyrics"].(map[string]any)
		finalView := decodeRecorderJSON(t, getAuth(t, application, "/v1/settings/lyrics"))["lyrics"].(map[string]any)
		finalBase, _ := finalView["base_url"].(string)
		if finalBase != newBase {
			t.Fatalf("final lyrics URL = %q, want %s", finalBase, newBase)
		}
		if tokenView["base_url"] == finalBase {
			if tokenView["auth_saved"] != true || finalView["auth_saved"] != true {
				t.Fatalf("iteration %d: concurrent lyrics auth/url mismatch: token=%v final=%v", i, tokenView, finalView)
			}
			ref, host, err := lyricsAuthRefFor(finalBase)
			if err != nil {
				t.Fatal(err)
			}
			if raw, found, err := application.vault.Get(ref, host); err != nil || !found || raw != authValue {
				t.Fatalf("iteration %d: auth not stored for final host:port %s: raw=%q found=%v err=%v", i, ref, raw, found, err)
			}
		}
	}
}

func TestQBittorrentSettingsConcurrentURLAndLoginStayConsistent(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	if rec := postCode(t, application, "/v1/settings/qbittorrent", map[string]any{"base_url": "https://qbt-initial.example"}); rec.Code != http.StatusOK {
		t.Fatalf("seed qbt settings: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 8; i++ {
		newBase := fmt.Sprintf("https://qbt-%d.example", i)
		password := fmt.Sprintf("pw-%d-secret", i)
		start := make(chan struct{})
		var loginRec, urlRec *httptest.ResponseRecorder
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			loginRec = postCode(t, application, "/v1/settings/qbittorrent", map[string]any{"username": "admin", "password": password})
		}()
		go func() {
			defer wg.Done()
			<-start
			urlRec = postCode(t, application, "/v1/settings/qbittorrent", map[string]any{"base_url": newBase})
		}()
		close(start)
		wg.Wait()
		if loginRec.Code != http.StatusOK || urlRec.Code != http.StatusOK {
			t.Fatalf("iteration %d: login=%d %s url=%d %s", i, loginRec.Code, loginRec.Body.String(), urlRec.Code, urlRec.Body.String())
		}
		loginView := decodeRecorderJSON(t, loginRec)["qbittorrent"].(map[string]any)
		finalView := decodeRecorderJSON(t, getAuth(t, application, "/v1/settings/qbittorrent"))["qbittorrent"].(map[string]any)
		finalBase, _ := finalView["base_url"].(string)
		if finalBase != newBase {
			t.Fatalf("final qbt URL = %q, want %s", finalBase, newBase)
		}
		if loginView["base_url"] == finalBase {
			if loginView["login_saved"] != true || finalView["login_saved"] != true {
				t.Fatalf("iteration %d: concurrent qbt login/url mismatch: login=%v final=%v", i, loginView, finalView)
			}
			ref, host, err := qbtLoginRef(finalBase)
			if err != nil {
				t.Fatal(err)
			}
			raw, found, err := application.vault.Get(ref, host)
			if err != nil || !found || !strings.Contains(raw, password) {
				t.Fatalf("iteration %d: qbt login not stored for final origin: raw=%q found=%v err=%v", i, raw, found, err)
			}
		}
	}
}

func TestMusicServerSettingsConcurrentURLCredentialStayConsistent(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		key      string
		initURL  string
		nextURL  func(int) string
		secret   map[string]any
		viewPath string
		server   string
		savedKey string
	}{
		{
			name: "plex", path: "/v1/settings/servers/plex",
			initURL:  "https://plex-initial.example",
			nextURL:  func(i int) string { return fmt.Sprintf("https://plex-%d.example", i) },
			secret:   map[string]any{"token": "plex-token"},
			viewPath: "/v1/settings/servers", server: "plex", savedKey: "token_saved",
		},
		{
			name: "navidrome", path: "/v1/settings/servers/navidrome",
			initURL:  "https://nav-initial.example",
			nextURL:  func(i int) string { return fmt.Sprintf("https://nav-%d.example", i) },
			secret:   map[string]any{"username": "admin", "password": "nav-password"},
			viewPath: "/v1/settings/servers", server: "navidrome", savedKey: "password_saved",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vaultKey(t)
			application := newApp(t)
			if rec := postCode(t, application, tc.path, map[string]any{"url": tc.initURL}); rec.Code != http.StatusOK {
				t.Fatalf("seed %s: %d %s", tc.name, rec.Code, rec.Body.String())
			}
			for i := 0; i < 6; i++ {
				newBase := tc.nextURL(i)
				start := make(chan struct{})
				var secretRec, urlRec *httptest.ResponseRecorder
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					secretRec = postCode(t, application, tc.path, tc.secret)
				}()
				go func() {
					defer wg.Done()
					<-start
					urlRec = postCode(t, application, tc.path, map[string]any{"url": newBase})
				}()
				close(start)
				wg.Wait()
				if secretRec.Code != http.StatusOK || urlRec.Code != http.StatusOK {
					t.Fatalf("iteration %d: secret=%d %s url=%d %s", i, secretRec.Code, secretRec.Body.String(), urlRec.Code, urlRec.Body.String())
				}
				secretView := decodeRecorderJSON(t, secretRec)["servers"].(map[string]any)[tc.server].(map[string]any)
				finalRoot := decodeRecorderJSON(t, getAuth(t, application, tc.viewPath))["servers"].(map[string]any)
				finalView := finalRoot[tc.server].(map[string]any)
				finalURL, _ := finalView["url"].(string)
				if finalURL != newBase {
					t.Fatalf("final %s URL = %q, want %s", tc.name, finalURL, newBase)
				}
				if secretView["url"] == finalURL {
					if secretView[tc.savedKey] != true || finalView[tc.savedKey] != true {
						t.Fatalf("iteration %d: concurrent %s secret/url mismatch: secret=%v final=%v", i, tc.name, secretView, finalView)
					}
				}
			}
		})
	}
}

func TestLyricsSavingNewURLDoesNotCarryLegacyHostOnlyCredential(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	var mu sync.Mutex
	seen1, seen2 := []string{}, []string{}
	server1 := newLyricsTestServer(t, &seen1, &mu)
	server2 := newLyricsTestServer(t, &seen2, &mu)
	settings := defaultLyricsSettings()
	settings.BaseURL = server1.URL
	if _, err := application.saveLyricsSettings(settings); err != nil {
		t.Fatalf("saveLyricsSettings: %v", err)
	}
	if _, err := application.vault.Set(lyricsAuthRef, "legacy-secret", "127.0.0.1"); err != nil {
		t.Fatalf("set legacy credential: %v", err)
	}
	post(t, application, "/v1/settings/lyrics", map[string]any{"base_url": server2.URL})
	view := decodeBody(t, getAuth(t, application, "/v1/settings/lyrics"))["lyrics"].(map[string]any)
	if view["auth_saved"] != false {
		t.Fatalf("changing URL without auth kept a saved credential: %v", view)
	}
	post(t, application, "/v1/settings/lyrics/test", map[string]any{})
	mu.Lock()
	defer mu.Unlock()
	if len(seen2) != 1 || seen2[0] != "" {
		t.Fatalf("new URL inherited legacy credential: %v", seen2)
	}
}
