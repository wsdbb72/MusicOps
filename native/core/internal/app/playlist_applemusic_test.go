package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func appleMusicSerializedPage(id, name string, items string) string {
	return `<!doctype html><html><body><script type="application/json" id="serialized-server-data">[{"id":"` + id + `","type":"playlist","name":"` + name + `","sections":[{"id":"sec-1","type":"section","title":"Tracks","items":[` + items + `]}],"relatedPlaylists":[{"id":"pl.other","type":"playlist","name":"推荐歌单","items":[{"id":"r1","type":"song","title":"推荐曲目","artistName":"推荐艺人","duration":90000}]}]}]</script></body></html>`
}

func appleMusicOneTrackItem(id, title, artist, album string, durationMS int) string {
	return `{"id":"` + id + `","type":"song","title":"` + title + `","artistName":"` + artist + `","tertiaryLinks":[{"title":"` + album + `"}],"duration":` + strconv.Itoa(durationMS) + `}`
}

func TestAppleMusicWebFetchWithoutCredentialUsesPublicPage(t *testing.T) {
	var officialCalls atomic.Int32
	var webCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/catalog/") {
			officialCalls.Add(1)
			http.Error(w, "official API should not be called without credentials", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/us/playlist/pl.u-web1" {
			http.NotFound(w, r)
			return
		}
		webCalls.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("public Apple Music page leaked credentials: auth=%q cookie=%q", r.Header.Get("Authorization"), r.Header.Get("Cookie"))
		}
		if !strings.Contains(r.Header.Get("Accept"), "text/html") {
			t.Errorf("Accept = %q, want text/html", r.Header.Get("Accept"))
		}
		if !strings.Contains(r.Header.Get("User-Agent"), "Mozilla/5.0") {
			t.Errorf("User-Agent = %q, want browser user agent", r.Header.Get("User-Agent"))
		}
		items := strings.Join([]string{
			`{"id":"t1","type":"song","title":"第一首","artistName":"甲","tertiaryLinks":[{"title":"甲专"}],"duration":208000}`,
			`{"id":"t2","type":"song","title":"第二首","subtitleLinks":[{"title":"乙"}],"tertiaryLinks":[{"title":"乙专"}],"duration":185000}`,
			`{"id":"t1","type":"song","title":"重复 ID","artistName":"甲","duration":208000}`,
			`{"id":"t2-dup","type":"song","title":"第二首","subtitleLinks":[{"title":"乙"}],"duration":185000}`,
		}, ",")
		_, _ = io.WriteString(w, appleMusicSerializedPage("pl.u-web1", "公开歌单", items))
	}))
	defer server.Close()
	application := newApp(t)
	remote, err := application.fetchRemotePlaylistWithStorefront(context.Background(), "applemusic", "pl.u-web1", "us", server.URL, false)
	if err != nil {
		t.Fatalf("fetch public Apple Music page: %v", err)
	}
	if officialCalls.Load() != 0 || webCalls.Load() != 1 {
		t.Fatalf("official=%d web=%d, want official=0 web=1", officialCalls.Load(), webCalls.Load())
	}
	if remote.Platform != "applemusic" || remote.ID != "pl.u-web1" || remote.Name != "公开歌单" || remote.Storefront != "us" {
		t.Fatalf("remote metadata = %+v", remote)
	}
	if len(remote.Tracks) != 2 {
		t.Fatalf("tracks = %+v, want 2 deduplicated tracks", remote.Tracks)
	}
	if remote.Tracks[0].Title != "第一首" || remote.Tracks[0].Artist != "甲" || remote.Tracks[0].Album != "甲专" || remote.Tracks[0].Duration != "208" {
		t.Fatalf("first track = %+v", remote.Tracks[0])
	}
	if remote.Tracks[1].Title != "第二首" || remote.Tracks[1].Artist != "乙" || remote.Tracks[1].Album != "乙专" || remote.Tracks[1].Duration != "185" {
		t.Fatalf("second track = %+v", remote.Tracks[1])
	}
	for _, track := range remote.Tracks {
		if track.Title == "推荐曲目" || track.Title == "推荐歌单" {
			t.Fatalf("related playlist leaked into tracks: %+v", remote.Tracks)
		}
	}
}

func TestAppleMusicWebFollowsSameHostRedirectWithoutSlug(t *testing.T) {
	var paths []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/jp/playlist/pl.u-301":
			http.Redirect(w, r, "/jp/playlist/with-slug/pl.u-301", http.StatusMovedPermanently)
		case "/jp/playlist/with-slug/pl.u-301":
			_, _ = io.WriteString(w, appleMusicSerializedPage("pl.u-301", "重定向歌单", appleMusicOneTrackItem("t1", "曲目", "艺人", "专辑", 120000)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	application := newApp(t)
	remote, err := application.fetchAppleMusicWeb(context.Background(), server.URL, "jp", "pl.u-301")
	if err != nil {
		t.Fatalf("same-host redirect failed: %v", err)
	}
	if remote.Name != "重定向歌单" || len(remote.Tracks) != 1 {
		t.Fatalf("remote = %+v", remote)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 || paths[0] != "/jp/playlist/pl.u-301" || paths[1] != "/jp/playlist/with-slug/pl.u-301" {
		t.Fatalf("redirect paths = %v", paths)
	}
}

func TestAppleMusicWebRejectsCrossDomainAndExcessiveRedirects(t *testing.T) {
	var otherCalls atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherCalls.Add(1)
		http.Error(w, "should not be reached", http.StatusOK)
	}))
	defer other.Close()
	cross := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}))
	defer cross.Close()
	application := newApp(t)
	if _, err := application.fetchAppleMusicWeb(context.Background(), cross.URL, "us", "pl.u-cross"); err == nil || !strings.Contains(err.Error(), "重定向") {
		t.Fatalf("cross-domain redirect error = %v", err)
	}
	if otherCalls.Load() != 0 {
		t.Fatalf("cross-domain redirect target was reached %d times", otherCalls.Load())
	}

	var loopCalls atomic.Int32
	loop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		loopCalls.Add(1)
		http.Redirect(w, r, r.URL.Path+"?step="+r.URL.Query().Get("step")+"x", http.StatusFound)
	}))
	defer loop.Close()
	if _, err := application.fetchAppleMusicWeb(context.Background(), loop.URL, "us", "pl.u-loop"); err == nil || !strings.Contains(err.Error(), "重定向次数") {
		t.Fatalf("redirect loop error = %v", err)
	}
	if loopCalls.Load() > 6 {
		t.Fatalf("redirect limit allowed %d requests, want at most 6", loopCalls.Load())
	}
}

func TestAppleMusicWebRedirectPolicyRejectsUnsafeTargets(t *testing.T) {
	initial, err := url.Parse("https://music.apple.com")
	if err != nil {
		t.Fatal(err)
	}
	check := appleMusicWebRedirectCheck(initial, false)
	via := []*http.Request{{}}
	reject := []string{
		"http://music.apple.com/us/playlist/pl.abc",
		"https://evil.example/us/playlist/pl.abc",
		"https://music.apple.com.evil.example/us/playlist/pl.abc",
		"https://127.0.0.1/us/playlist/pl.abc",
		"https://music.apple.com:444/us/playlist/pl.abc",
	}
	for _, raw := range reject {
		req, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := check(req, via); err == nil {
			t.Fatalf("redirect target %q was allowed in production mode", raw)
		}
	}
	allowed, err := http.NewRequest(http.MethodGet, "https://music.apple.com:443/us/playlist/pl.abc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := check(allowed, via); err != nil {
		t.Fatalf("trusted music.apple.com redirect rejected: %v", err)
	}
	testInitial, _ := url.Parse("http://127.0.0.1:12345")
	testCheck := appleMusicWebRedirectCheck(testInitial, true)
	testVia := []*http.Request{{}}
	for _, raw := range []string{"http://localhost:12345/us/playlist/pl.abc", "http://127.0.0.1:12346/us/playlist/pl.abc", "https://127.0.0.1:12345/us/playlist/pl.abc"} {
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		if err := testCheck(req, testVia); err == nil {
			t.Fatalf("test-mode redirect target %q was allowed", raw)
		}
	}
	tooMany := make([]*http.Request, 6)
	if err := check(allowed, tooMany); err == nil || !strings.Contains(err.Error(), "重定向次数") {
		t.Fatalf("six redirects were not rejected: %v", err)
	}
}

func TestAppleMusicWebJSONLDFallback(t *testing.T) {
	htmlBody := `<!doctype html><html><head>
<script type="application/json" id="serialized-server-data">[{"id":"pl.u-ld","type":"playlist","name":"无曲目壳"}]</script>
<script type="application/ld+json">{"@context":"https://schema.org","@type":"MusicPlaylist","name":"JSON-LD 歌单","track":[{"@type":"MusicRecording","name":"LD 曲目","byArtist":[{"@type":"MusicGroup","name":"甲"},{"@type":"MusicGroup","name":"乙"}],"inAlbum":{"@type":"MusicAlbum","name":"LD 专辑"},"duration":"PT3M28S"}]}</script>
</head></html>`
	remote, err := parseAppleMusicWebPage([]byte(htmlBody), "pl.u-ld", "tw")
	if err != nil {
		t.Fatal(err)
	}
	if remote.Name != "JSON-LD 歌单" || len(remote.Tracks) != 1 {
		t.Fatalf("remote = %+v", remote)
	}
	track := remote.Tracks[0]
	if track.Title != "LD 曲目" || track.Artist != "甲 / 乙" || track.Album != "LD 专辑" || track.Duration != "208" {
		t.Fatalf("LD track = %+v", track)
	}
}

func TestAppleMusicCredential401FallsBackToPublicPage(t *testing.T) {
	var officialCalls atomic.Int32
	var webCalls atomic.Int32
	var webAuth atomic.Value
	var officialAuth atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/catalog/jp/playlists/pl.pm-123":
			officialCalls.Add(1)
			officialAuth.Store(r.Header.Get("Authorization"))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/jp/playlist/pl.pm-123":
			webCalls.Add(1)
			webAuth.Store(r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, appleMusicSerializedPage("pl.pm-123", "回退歌单", appleMusicOneTrackItem("t1", "回退曲目", "甲", "专辑", 150000)))
		case "/v1/catalog/jp/playlists/pl.pm-fail":
			officialCalls.Add(1)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/jp/playlist/pl.pm-fail":
			webCalls.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	application := newApp(t)
	spec := remotePlatform{Name: "Apple Music", Host: "api.music.apple.com", Origin: server.URL, Path: appleMusicPlaylistPath("jp")}
	remote, err := application.fetchAppleMusicWithCredentials(context.Background(), spec, server.URL, "jp", "pl.pm-123", "", "jwt-token")
	if err != nil {
		t.Fatalf("401 fallback failed: %v", err)
	}
	if officialCalls.Load() != 1 || webCalls.Load() != 1 {
		t.Fatalf("official=%d web=%d, want 1/1", officialCalls.Load(), webCalls.Load())
	}
	if auth, _ := officialAuth.Load().(string); auth != "Bearer jwt-token" {
		t.Fatalf("official Authorization = %q, want Bearer jwt-token", auth)
	}
	if auth, _ := webAuth.Load().(string); auth != "" {
		t.Fatalf("public fallback carried Authorization: %q", auth)
	}
	if remote.Name != "回退歌单" || len(remote.Tracks) != 1 || remote.Storefront != "jp" {
		t.Fatalf("fallback remote = %+v", remote)
	}

	_, err = application.fetchAppleMusicWithCredentials(context.Background(), spec, server.URL, "jp", "pl.pm-fail", "", "jwt-token")
	if err == nil || !strings.Contains(err.Error(), "官方接口不可用") || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "公开页面回退也失败") {
		t.Fatalf("combined fallback failure error = %v", err)
	}
}

func TestAppleMusicStorefrontPersistedAndUsedOnSubscriptionRefresh(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		calls++
		current := calls
		mu.Unlock()
		if r.URL.Path != "/jp/playlist/pl.u-abc" {
			http.NotFound(w, r)
			return
		}
		if current == 1 {
			_, _ = io.WriteString(w, appleMusicSerializedPage("pl.u-abc", "日区歌单", appleMusicOneTrackItem("t1", "曲目一", "甲", "专辑", 120000)))
			return
		}
		items := strings.Join([]string{
			appleMusicOneTrackItem("t1", "曲目一", "甲", "专辑", 120000),
			appleMusicOneTrackItem("t2", "曲目二", "乙", "专辑", 130000),
		}, ",")
		_, _ = io.WriteString(w, appleMusicSerializedPage("pl.u-abc", "日区歌单", items))
	}))
	defer server.Close()
	application := newApp(t)
	application.playlistBases = map[string]string{"applemusic": server.URL}
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"platform":    "applemusic",
		"playlist_id": "https://music.apple.com/jp/playlist/slug/pl.u-abc?l=zh-Hans-CN",
		"base_url":    server.URL, "save": true, "subscribe": true,
	})
	if fetched["ok"] != true || fetched["track_count"] != float64(1) {
		t.Fatalf("fetch = %v", fetched)
	}
	subs, err := application.loadSubscriptions()
	if err != nil || len(subs) != 1 {
		t.Fatalf("subscriptions = %+v err=%v", subs, err)
	}
	row := subs[0]
	if row.Platform != "applemusic" || row.RemoteID != "pl.u-abc" || row.Storefront != "jp" {
		t.Fatalf("stored subscription lost storefront: %+v", row)
	}
	checked := post(t, application, "/v1/subscriptions/check", map[string]any{"playlist_id": row.PlaylistID})
	if checked["ok"] != true || checked["remote_track_count"] != float64(2) {
		t.Fatalf("subscription refresh = %v", checked)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) < 2 {
		t.Fatalf("expected initial fetch and refresh paths, got %v", paths)
	}
	for _, path := range paths {
		if path != "/jp/playlist/pl.u-abc" {
			t.Fatalf("storefront was lost during refresh, saw path %q in %v", path, paths)
		}
	}
}

func TestAppleMusicPlaylistLocatorSupportsStorefrontsIDsAndLocaleQuery(t *testing.T) {
	cases := []struct {
		raw        string
		id         string
		storefront string
	}{
		{"https://music.apple.com/us/playlist/pl.abc?l=zh-Hans-CN", "pl.abc", "us"},
		{"https://music.apple.com/cn/playlist/name/pl.u-123?l=en-US", "pl.u-123", "cn"},
		{"https://music.apple.com/jp/playlist/name/pl.pm-456", "pl.pm-456", "jp"},
		{"https://music.apple.com/hk/playlist/pl.u-hk1?l=zh-Hant-HK", "pl.u-hk1", "hk"},
		{"https://music.apple.com/tw/playlist/slug/pl.u-tw1", "pl.u-tw1", "tw"},
		{"https://music.apple.com/gb/playlist/slug/pl.pm-gb1?l=en-GB", "pl.pm-gb1", "gb"},
		{"https://music.apple.com/playlist/slug/pl.u-default", "pl.u-default", "cn"},
	}
	for _, tc := range cases {
		found, err := parsePlaylistLocator(tc.raw, "auto")
		if err != nil || len(found) != 1 {
			t.Fatalf("locate %s: found=%+v err=%v", tc.raw, found, err)
		}
		loc := found[0]
		if loc.Platform != "applemusic" || loc.PlaylistID != tc.id || loc.Storefront != tc.storefront {
			t.Fatalf("locate %s = %+v, want id=%s storefront=%s", tc.raw, loc, tc.id, tc.storefront)
		}
		if !remoteIDOK("applemusic", tc.id) {
			t.Fatalf("remoteIDOK rejected Apple Music id %q", tc.id)
		}
	}
	for _, id := range []string{"pl.abc", "pl.u-123", "pl.pm-456"} {
		if !remoteIDOK("applemusic", id) {
			t.Fatalf("remoteIDOK rejected %q", id)
		}
	}
}

func TestAppleMusicSubscriptionStorefrontPreservedOnSave(t *testing.T) {
	application := newApp(t)
	if err := application.writeSavedPlaylist("applemusic-pl.u-direct", "Direct", []playlistTrack{{Title: "曲", Artist: "甲"}}); err != nil {
		t.Fatal(err)
	}
	saved := post(t, application, "/v1/subscriptions", map[string]any{
		"playlist_id": "applemusic-pl.u-direct", "interval_hours": 6,
		"platform": "applemusic", "remote_id": "pl.u-direct", "storefront": "US",
	})
	if saved["ok"] != true {
		t.Fatalf("save subscription = %v", saved)
	}
	rows, err := application.loadSubscriptions()
	if err != nil || len(rows) != 1 || rows[0].Storefront != "us" {
		t.Fatalf("subscription storefront = %+v err=%v", rows, err)
	}
	updated := post(t, application, "/v1/subscriptions", map[string]any{
		"playlist_id": "applemusic-pl.u-direct", "interval_hours": 12,
	})
	if updated["ok"] != true {
		t.Fatalf("update subscription = %v", updated)
	}
	rows, err = application.loadSubscriptions()
	if err != nil || len(rows) != 1 || rows[0].Storefront != "us" || rows[0].IntervalHours != 12 {
		t.Fatalf("storefront not preserved on interval update: %+v err=%v", rows, err)
	}
}

func TestAppleMusicSerializedParserSupportsAttributesRelationships(t *testing.T) {
	raw := `[{"data":[{"id":"pl.u-nested","type":"playlist","attributes":{"name":"嵌套歌单"},"relationships":{"tracks":{"data":[{"id":"s1","type":"song","attributes":{"name":"嵌套曲目","artistName":"歌手","albumName":"专辑","durationInMillis":215000}},{"id":"s2","type":"song","attributes":{"name":"第二曲","artistName":"歌手二","albumName":"专辑二","durationInMillis":180000}}]}}}]}]`
	remote, err := parseAppleMusicWebPage([]byte(`<script type="application/json" id="serialized-server-data">`+raw+`</script>`), "pl.u-nested", "us")
	if err != nil {
		t.Fatal(err)
	}
	if remote.Name != "嵌套歌单" || len(remote.Tracks) != 2 {
		t.Fatalf("remote = %+v", remote)
	}
	if remote.Tracks[0].Title != "嵌套曲目" || remote.Tracks[0].Artist != "歌手" || remote.Tracks[0].Album != "专辑" || remote.Tracks[0].Duration != "215" {
		t.Fatalf("first nested track = %+v", remote.Tracks[0])
	}
}

func TestAppleMusicWebAllowsUpToFiveRedirects(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		step := r.URL.Query().Get("step")
		if step == "" {
			http.Redirect(w, r, r.URL.Path+"?step=1", http.StatusFound)
			return
		}
		next := 0
		for _, r := range step {
			next = next*10 + int(r-'0')
		}
		if next < 5 {
			http.Redirect(w, r, r.URL.Path+"?step="+strconv.Itoa(next+1), http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, appleMusicSerializedPage("pl.u-five", "五次跳转", appleMusicOneTrackItem("t1", "曲目", "甲", "专辑", 100000)))
	}))
	defer server.Close()
	application := newApp(t)
	remote, err := application.fetchAppleMusicWeb(context.Background(), server.URL, "us", "pl.u-five")
	if err != nil {
		t.Fatalf("five same-host redirects should be allowed: %v", err)
	}
	if remote.Name != "五次跳转" || len(remote.Tracks) != 1 || calls.Load() != 6 {
		t.Fatalf("remote=%+v calls=%d", remote, calls.Load())
	}
}
