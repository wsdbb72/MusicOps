package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
)

func TestPublicPlaylistFetchAndSubscriptionStayMetadataOnly(t *testing.T) {
	var songs atomic.Value
	songs.Store(`{"code":0,"cdlist":[{"disstid":123,"dissname":"公开歌单","songnum":1,"songlist":[{"name":"第一首","singer":[{"name":"甲"}],"albumname":"甲专","interval":200}]}]}`)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg" || r.URL.Query().Get("disstid") != "123" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Cookie") != "" {
			t.Errorf("public fetch sent a cookie: %s", r.Header.Get("Cookie"))
		}
		_, _ = w.Write([]byte(songs.Load().(string)))
	}))
	defer server.Close()
	application := newApp(t)
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "qqmusic", "playlist_id": "123", "base_url": server.URL, "save": true, "subscribe": true,
	})
	if fetched["downloaded"] != false || fetched["imported"] != false || fetched["track_count"] != float64(1) || fetched["playlist_id"] != "qqmusic-123" {
		t.Fatal(fetched)
	}
	application.playlistBases = map[string]string{"qqmusic": server.URL}
	first := post(t, application, "/v1/subscriptions/check", map[string]any{"playlist_id": "qqmusic-123"})
	if first["queued"] != float64(0) || first["downloaded"] != false {
		t.Fatal(first)
	}
	songs.Store(`{"code":0,"cdlist":[{"disstid":123,"dissname":"公开歌单","songnum":2,"songlist":[{"name":"第一首","singer":[{"name":"甲"}],"albumname":"甲专","interval":200},{"name":"第二首","singer":[{"name":"乙"}],"albumname":"乙专","interval":180}]}]}`)
	second := post(t, application, "/v1/subscriptions/check", map[string]any{"playlist_id": "qqmusic-123"})
	if second["downloaded"] != false || second["queued"] == float64(0) {
		t.Fatal(second)
	}
	message, _ := second["message"].(string)
	if message == "" || !contains(message, "尚未下载") {
		t.Fatal(second)
	}
	if calls.Load() < 3 {
		t.Fatal(calls.Load())
	}
}

func TestPlaylistFetchRefusesRemoteBaseAndMissingCookie(t *testing.T) {
	var called atomic.Bool
	var seenCookie atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Store(true)
		seenCookie.Store(r.Header.Get("Cookie"))
		_, _ = w.Write([]byte(`{"code":200,"data":{"id":"9","name":"酷我公开","total":1,"musicList":[{"name":"夜曲","artist":"周杰伦","album":"十一月","duration":230}]}}`))
	}))
	defer server.Close()
	application := newApp(t)
	remote := postCode(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "qqmusic", "playlist_id": "123", "base_url": "https://c.y.qq.com",
	})
	if remote.Code != http.StatusBadGateway || called.Load() {
		t.Fatal(remote.Code, remote.Body.String(), called.Load())
	}
	if err := application.casSaveJSON([]byte("app/settings/playlist-sources"), []byte(`{"kuwo":{"credential_ref":"vault://playlist/kuwo"}}`)); err != nil {
		t.Fatal(err)
	}
	missing := postCode(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "kuwo", "playlist_id": "9", "base_url": server.URL,
	})
	if missing.Code != http.StatusOK || !called.Load() {
		t.Fatal(missing.Code, missing.Body.String(), called.Load())
	}
	// 请求体 base_url 覆盖不得携带 Vault 凭据。
	if cookie, _ := seenCookie.Load().(string); cookie != "" {
		t.Fatalf("base_url override leaked Vault credential cookie: %q", cookie)
	}
}

func TestPlaylistBaseOverrideNeverSendsVaultToken(t *testing.T) {
	vaultKey(t)
	var seenAuth atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth.Store(r.Header.Get("Authorization"))
		if r.URL.Path != "/cn/playlist/pl.abc" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`<!doctype html><script type="application/json" id="serialized-server-data">[{"id":"pl.abc","type":"playlist","name":"Apple","sections":[{"items":[{"id":"t1","type":"song","title":"歌","artistName":"甲","tertiaryLinks":[{"title":"专"}],"duration":200000}]}]}]</script>`))
	}))
	defer server.Close()
	application := newApp(t)
	if _, err := application.vault.Set("vault://playlist/apple", "appletoken", "api.music.apple.com"); err != nil {
		t.Fatal(err)
	}
	if err := application.casSaveJSON([]byte("app/settings/playlist-sources"), []byte(`{"applemusic":{"credential_ref":"vault://playlist/apple"}}`)); err != nil {
		t.Fatal(err)
	}
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "applemusic", "playlist_id": "pl.abc", "base_url": server.URL,
	})
	if fetched["track_count"] != float64(1) || fetched["name"] != "Apple" {
		t.Fatal(fetched)
	}
	if auth, _ := seenAuth.Load().(string); auth != "" {
		t.Fatalf("base_url override leaked Vault Authorization: %q", auth)
	}
}

func TestKuwoPlaylistReadsThePublicPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/newh5app/wapi/api/www/playlist/playListInfo" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"id":"9","name":"酷我公开","total":1,"musicList":[{"name":"夜曲","artist":"周杰伦","album":"十一月","duration":230}]}}`))
	}))
	defer server.Close()
	application := newApp(t)
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "kuwo", "playlist_id": "9", "base_url": server.URL,
	})
	if fetched["downloaded"] != false || fetched["track_count"] != float64(1) || fetched["name"] != "酷我公开" {
		t.Fatal(fetched)
	}
}

func TestPlaylistFetchInfersPlatformFromAQQShareLink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg" || r.URL.Query().Get("disstid") != "123" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"cdlist":[{"disstid":123,"dissname":"链接歌单","songnum":1,"songlist":[{"name":"第一首","singer":[{"name":"甲"}],"albumname":"甲专","interval":200}]}]}`))
	}))
	defer server.Close()
	application := newApp(t)
	found, locateErr := parsePlaylistLocator("https://y.qq.com/n/ryqq/playlist/123", "auto")
	if locateErr != nil || len(found) != 1 || found[0].Platform != "qqmusic" || found[0].PlaylistID != "123" {
		t.Fatalf("locator=%+v err=%v", found, locateErr)
	}
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"playlist_id": "https://y.qq.com/n/ryqq/playlist/123", "base_url": server.URL, "save": true,
	})
	if fetched["platform"] != "qqmusic" || fetched["playlist_id"] != "qqmusic-123" || fetched["track_count"] != float64(1) {
		t.Fatal(fetched)
	}
	mismatch := postCode(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "netease", "playlist_id": "https://y.qq.com/n/ryqq/playlist/123", "base_url": server.URL, "save": true,
	})
	if mismatch.Code != http.StatusBadRequest {
		t.Fatal(mismatch.Code, mismatch.Body.String())
	}
}

func TestIncompletePlaylistPreservesAndReusesTheCompleteSavedList(t *testing.T) {
	server := incompleteQQPlaylistServer(t)
	defer server.Close()

	application := newApp(t)
	slug := "qqmusic-123"
	complete := []playlistTrack{
		{Artist: "甲", Album: "完整专辑", Title: "第一首", Duration: "200"},
		{Artist: "乙", Album: "完整专辑", Title: "第二首", Duration: "180"},
	}
	if err := application.writeSavedPlaylist(slug, "完整歌单", complete); err != nil {
		t.Fatal(err)
	}
	path := application.savedPlaylistsDir() + string(os.PathSeparator) + slug + ".m3u"
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "qqmusic", "playlist_id": "123", "base_url": server.URL,
		"save": true, "subscribe": true, "enqueue": true,
	})
	jobID, _ := fetched["job_id"].(string)
	if fetched["truncated"] != true || fetched["track_count"] != float64(2) || fetched["remote_track_count"] != float64(1) || fetched["canonical_reused"] != true || jobID == "" {
		t.Fatal(fetched)
	}
	note, _ := fetched["note"].(string)
	if !contains(note, "已复用本地完整的 2 首名单") || !contains(note, "已创建歌单入库任务") {
		t.Fatal(fetched)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("incomplete fetch overwrote saved playlist:\n%s", after)
	}
	attached := getAuth(t, application, "/v1/jobs/"+jobID+"/playlist")
	if attached.Code != http.StatusOK || !contains(attached.Body.String(), `"track_count":2`) {
		t.Fatal(attached.Code, attached.Body.String())
	}
	subscriptions, err := application.loadSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptions) != 1 || subscriptions[0].Platform != "qqmusic" || subscriptions[0].RemoteID != "123" {
		t.Fatalf("incomplete fetch did not preserve monitoring from the canonical file: %+v", subscriptions)
	}
}

func TestIncompletePlaylistRequiresALargerCanonicalSnapshot(t *testing.T) {
	server := incompleteQQPlaylistServer(t)
	defer server.Close()

	application := newApp(t)
	slug := "qqmusic-123"
	if err := application.writeSavedPlaylist(slug, "不完整本地名单", []playlistTrack{
		{Artist: "甲", Album: "完整专辑", Title: "第一首", Duration: "200"},
	}); err != nil {
		t.Fatal(err)
	}
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "qqmusic", "playlist_id": "123", "base_url": server.URL,
		"save": true, "enqueue": true,
	})
	if fetched["truncated"] != true || fetched["canonical_reused"] != false || fetched["job_id"] != "" || fetched["track_count"] != float64(1) {
		t.Fatal(fetched)
	}
	if note, _ := fetched["note"].(string); !contains(note, "没有可复用的完整本地名单") {
		t.Fatal(fetched)
	}
}
func TestIncompleteSubscriptionRefreshQueuesFromTheCanonicalFile(t *testing.T) {
	server := incompleteQQPlaylistServer(t)
	defer server.Close()

	application := newApp(t)
	application.playlistBases = map[string]string{"qqmusic": server.URL}
	slug := "qqmusic-123"
	complete := []playlistTrack{
		{Artist: "甲", Album: "完整专辑", Title: "第一首", Duration: "200"},
		{Artist: "乙", Album: "完整专辑", Title: "第二首", Duration: "180"},
	}
	if err := application.writeSavedPlaylist(slug, "完整歌单", complete); err != nil {
		t.Fatal(err)
	}
	path := application.savedPlaylistsDir() + string(os.PathSeparator) + slug + ".m3u"
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lastChecked := "2026-01-01T00:00:00Z"
	if err := application.storeSubscriptions([]playlistSubscription{{
		PlaylistID: slug, Name: "完整歌单", IntervalHours: 6, Platform: "qqmusic", RemoteID: "123",
		Seen: []string{"existing-key"}, LastChecked: lastChecked,
	}}); err != nil {
		t.Fatal(err)
	}
	checked := post(t, application, "/v1/subscriptions/check", map[string]any{"playlist_id": slug})
	if checked["preserved"] != true || checked["truncated"] != true || checked["queued"] != float64(2) || checked["remote_track_count"] != float64(1) || checked["local_track_count"] != float64(2) {
		t.Fatal(checked)
	}
	message, _ := checked["message"].(string)
	if !contains(message, "已沿用本地完整名单（2 首）核对") {
		t.Fatal(checked)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("truncated refresh overwrote saved playlist:\n%s", after)
	}
	rows, err := application.loadSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].LastChecked == lastChecked || len(rows[0].Seen) < 2 {
		t.Fatalf("subscription state did not advance from the canonical file: %+v", rows)
	}
}

func incompleteQQPlaylistServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg" || r.URL.Query().Get("disstid") != "123" {
			http.NotFound(w, r)
			return
		}
		songList := `[{"name":"第一首","singer":[{"name":"甲"}],"albumname":"完整专辑","interval":200}]`
		if r.URL.Query().Get("song_begin") != "0" {
			songList = `[]`
		}
		_, _ = w.Write([]byte(`{"code":0,"cdlist":[{"disstid":123,"dissname":"完整歌单","songnum":2,"songlist":` + songList + `}]}`))
	}))
}
