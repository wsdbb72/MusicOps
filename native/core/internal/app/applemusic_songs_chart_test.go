package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func chartTestUseSongsServer(t *testing.T, server *httptest.Server) {
	t.Helper()
	previousBase := appleMusicChartsBase
	previousLookup := appleMusicChartsLookupBase
	previousAlbums := appleMusicChartBaseURL
	appleMusicChartsBase = server.URL
	appleMusicChartsLookupBase = ""
	appleMusicChartBaseURL = server.URL
	t.Cleanup(func() {
		appleMusicChartsBase = previousBase
		appleMusicChartsLookupBase = previousLookup
		appleMusicChartBaseURL = previousAlbums
	})
}

func TestAppleMusicSongsChartKindDefaultsAndLimitClamp(t *testing.T) {
	if got, err := normalizeAppleMusicChartKind(""); err != nil || got != appleMusicChartKindAlbums {
		t.Fatalf("default kind=%q err=%v", got, err)
	}
	if got, err := normalizeAppleMusicChartKind(" Songs "); err != nil || got != appleMusicChartKindSongs {
		t.Fatalf("songs kind=%q err=%v", got, err)
	}
	if _, err := normalizeAppleMusicChartKind("playlists"); err == nil {
		t.Fatal("invalid chart kind must be rejected")
	}
	if got := appleMusicChartSubscriptionID("us", "daily"); got != "applemusic-charts-us-daily" {
		t.Fatalf("albums id=%q", got)
	}
	if got := appleMusicChartSubscriptionID("jp", "daily", "songs"); got != "applemusic-charts-jp-songs-daily" {
		t.Fatalf("songs id=%q", got)
	}
	if got := appleMusicChartLimit(appleMusicChartKindSongs, 0); got != 50 {
		t.Fatalf("songs default limit=%d", got)
	}
	if got := appleMusicChartLimit(appleMusicChartKindSongs, 5); got != 10 {
		t.Fatalf("songs min limit=%d", got)
	}
	if got := appleMusicChartLimit(appleMusicChartKindSongs, 500); got != 100 {
		t.Fatalf("songs max limit=%d", got)
	}
	if got := appleMusicChartLimit(appleMusicChartKindAlbums, 0); got != 100 {
		t.Fatalf("albums default limit=%d", got)
	}
	if got := appleMusicChartLimit(appleMusicChartKindAlbums, 500); got != 200 {
		t.Fatalf("albums max limit=%d", got)
	}
}

func TestAppleMusicSongsChartDedupesLookupAndQueuesWholeAlbums(t *testing.T) {
	var mu sync.Mutex
	var lookupIDs []string
	var lookupCountries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/us/music/most-played/50/songs.json":
			_, _ = io.WriteString(w, `{"feed":{"results":[
				{"id":"s1","name":"Song One","artistName":"Artist One","url":"https://music.apple.com/us/album/single-slug/111?i=1"},
				{"id":"s2","name":"Song Two","artistName":"Artist One","url":"https://music.apple.com/us/album/single-slug/111?i=2"},
				{"id":"s3","name":"Song Three","artistName":"Artist Two","url":"https://music.apple.com/us/album/other-slug/222?i=3"},
				{"id":"s4","name":"Unresolved Song","artistName":"Artist Three","url":"https://music.apple.com/us/album/missing-slug/444?i=4"},
				{"id":"s5","name":"No Album Link","artistName":"Artist Four","url":"https://music.apple.com/us/song/no-album/555"},
				{"id":"s6","name":"No Album Link","artistName":"Artist Four","url":"https://music.apple.com/us/song/no-album/556"}
			]}}`)
		case "/lookup":
			if r.URL.Query().Get("entity") != "album" {
				http.Error(w, "entity album required", http.StatusBadRequest)
				return
			}
			mu.Lock()
			lookupIDs = append(lookupIDs, r.URL.Query().Get("id"))
			lookupCountries = append(lookupCountries, r.URL.Query().Get("country"))
			mu.Unlock()
			_, _ = io.WriteString(w, `{"resultCount":2,"results":[
				{"wrapperType":"collection","collectionType":"album","collectionId":111,"collectionName":"Real Album One","artistName":"Artist One","collectionViewUrl":"https://music.apple.com/us/album/real-album-one/111"},
				{"wrapperType":"collection","collectionType":"album","collectionId":222,"collectionName":"Real Album Two","artistName":"Artist Two","collectionViewUrl":"https://music.apple.com/us/album/real-album-two/222"}
			]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	chartTestUseSongsServer(t, server)

	application := newApp(t)
	application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}
	if rec, _ := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "us", "period": "daily", "chart_kind": "playlists", "enabled": true,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid chart_kind status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec, saved := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "us", "period": "daily", "chart_kind": "songs", "limit": 50, "enabled": true,
	})
	if rec.Code != http.StatusOK || saved["ok"] != true || saved["playlist_id"] != "applemusic-charts-us-songs-daily" || saved["chart_kind"] != "songs" || saved["period"] != "daily" || saved["limit"] != float64(50) {
		t.Fatalf("save status=%d body=%s", rec.Code, rec.Body.String())
	}
	rows, err := application.loadSubscriptions()
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	row := rows[0]
	if row.ChartKind != appleMusicChartKindSongs || row.ChartLimit != 50 || row.IntervalHours != 24 || row.Name == "" {
		t.Fatalf("persisted row=%+v", row)
	}

	rec, first := chartTestRequest(t, application.runAppleMusicChartsSubscriptionNow, http.MethodPost, "/v1/subscriptions/applemusic-charts/run", map[string]any{
		"playlist_id": "applemusic-charts-us-songs-daily",
	})
	if rec.Code != http.StatusOK || first["ok"] != true || first["queued"] != float64(4) || first["album_count"] != float64(4) || first["song_count"] != float64(6) || first["present"] != float64(0) || first["downloaded"] != false || first["chart_kind"] != "songs" {
		t.Fatalf("first run status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	idsSnapshot := append([]string(nil), lookupIDs...)
	countriesSnapshot := append([]string(nil), lookupCountries...)
	mu.Unlock()
	if len(idsSnapshot) == 0 || len(idsSnapshot) != len(countriesSnapshot) {
		t.Fatalf("lookup calls ids=%v countries=%v", idsSnapshot, countriesSnapshot)
	}
	for _, ids := range idsSnapshot {
		if ids != "111,222,444" {
			t.Fatalf("lookup calls ids=%v", idsSnapshot)
		}
	}
	for _, country := range countriesSnapshot {
		if country != "us" {
			t.Fatalf("lookup calls countries=%v", countriesSnapshot)
		}
	}
	jobIDs, _ := first["job_ids"].([]any)
	if len(jobIDs) != 4 {
		t.Fatalf("job_ids=%+v", first["job_ids"])
	}
	titles := map[string]bool{}
	subjects := map[string]bool{}
	artists := map[string]string{}
	for _, raw := range jobIDs {
		jobID, _ := raw.(string)
		plan := subscriptionJobPlan(t, application, jobID)
		if plan.TrackOnly || plan.NeteaseTrackOnly || !plan.Identity.IdentityConfirmed || !plan.Identity.TracklistVerified {
			t.Fatalf("songs chart plan was not a confirmed whole album: %+v", plan)
		}
		if !strings.HasPrefix(plan.Identity.SubjectID, "applemusic:album:") {
			t.Fatalf("unexpected subject id: %q", plan.Identity.SubjectID)
		}
		titles[plan.ExpectedTitle] = true
		subjects[plan.Identity.SubjectID] = true
		artists[plan.ExpectedTitle] = plan.ExpectedArtist
	}
	for _, want := range []string{"Real Album One", "Real Album Two", "Unresolved Song", "No Album Link"} {
		if !titles[want] {
			t.Fatalf("missing queued album %q in jobs=%+v", want, titles)
		}
	}
	for _, want := range []string{"applemusic:album:111", "applemusic:album:222", "applemusic:album:444"} {
		if !subjects[want] {
			t.Fatalf("missing album identity %q in %+v", want, subjects)
		}
	}
	if artists["Real Album One"] != "Artist One" || artists["Real Album Two"] != "Artist Two" || artists["Unresolved Song"] != "Artist Three" {
		t.Fatalf("unexpected artists=%+v", artists)
	}
	rows, err = application.loadSubscriptions()
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows after run=%+v err=%v", rows, err)
	}
	if len(rows[0].Seen) != 4 || rows[0].LastChecked == "" || !strings.Contains(rows[0].LastResult, "共 6 首歌曲、4 张所属专辑") {
		t.Fatalf("row after first run=%+v", rows[0])
	}
	next, err := time.Parse(time.RFC3339, rows[0].NextCheck)
	if err != nil || !next.After(time.Now().Add(23*time.Hour)) || next.After(time.Now().Add(25*time.Hour)) {
		t.Fatalf("daily next_check=%q err=%v", rows[0].NextCheck, err)
	}

	rec, second := chartTestRequest(t, application.runAppleMusicChartsSubscriptionNow, http.MethodPost, "/v1/subscriptions/applemusic-charts/run", map[string]any{
		"storefront": "us", "period": "daily", "chart_kind": "songs",
	})
	if rec.Code != http.StatusOK || second["ok"] != true || second["queued"] != float64(0) || second["album_count"] != float64(4) {
		t.Fatalf("second run status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ids, _ := second["job_ids"].([]any); len(ids) != 0 {
		t.Fatalf("second run created duplicate jobs: %+v", ids)
	}
}

func TestAppleMusicSongsChartLookupBatchesFiftyAlbums(t *testing.T) {
	var mu sync.Mutex
	var batches []int
	songs := make([]map[string]any, 0, 51)
	for i := 1; i <= 51; i++ {
		id := 1000 + i
		songs = append(songs, map[string]any{
			"id":         "song-" + strconv.Itoa(id),
			"name":       "Song " + strconv.Itoa(id),
			"artistName": "Artist",
			"url":        "https://music.apple.com/us/album/slug/" + strconv.Itoa(id) + "?i=" + strconv.Itoa(id+10000),
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/us/music/most-played/100/songs.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"feed": map[string]any{"results": songs}})
		case "/lookup":
			ids := strings.Split(r.URL.Query().Get("id"), ",")
			mu.Lock()
			batches = append(batches, len(ids))
			mu.Unlock()
			results := make([]map[string]any, 0, len(ids))
			for _, raw := range ids {
				id, convErr := strconv.Atoi(raw)
				if convErr != nil {
					http.Error(w, "bad id", http.StatusBadRequest)
					return
				}
				results = append(results, map[string]any{
					"wrapperType": "collection", "collectionType": "album",
					"collectionId": id, "collectionName": "Album " + raw, "artistName": "Artist",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"resultCount": len(results), "results": results})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	chartTestUseSongsServer(t, server)

	albums, err := fetchAppleMusicTopSongAlbums(context.Background(), "us", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(albums) != 51 || albums[0].ID != "1001" || albums[0].Name != "Album 1001" || albums[50].ID != "1051" || albums[50].Name != "Album 1051" {
		t.Fatalf("albums len=%d first=%+v last=%+v", len(albums), albums[0], albums[len(albums)-1])
	}
	mu.Lock()
	gotBatches := append([]int(nil), batches...)
	mu.Unlock()
	if len(gotBatches) != 2 || gotBatches[0] != 50 || gotBatches[1] != 1 {
		t.Fatalf("lookup batches=%v", gotBatches)
	}
}

func TestAppleMusicSongsChartUSAndJPSubscriptionsPersistAndSkipPresent(t *testing.T) {
	var mu sync.Mutex
	songsCalls := map[string]int{}
	lookupCountries := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/us/music/most-played/50/songs.json":
			mu.Lock()
			songsCalls["us"]++
			mu.Unlock()
			_, _ = io.WriteString(w, `{"feed":{"results":[
				{"id":"1","name":"Present Song","artistName":"Present Artist","url":"https://music.apple.com/us/album/present-slug/201?i=1"},
				{"id":"2","name":"Fresh Song","artistName":"Fresh Artist","url":"https://music.apple.com/us/album/fresh-slug/202?i=2"}
			]}}`)
		case "/api/v2/jp/music/most-played/50/songs.json":
			mu.Lock()
			songsCalls["jp"]++
			mu.Unlock()
			_, _ = io.WriteString(w, `{"feed":{"results":[
				{"id":"3","name":"JP Song","artistName":"JP Artist","url":"https://music.apple.com/jp/album/jp-slug/301?i=3"}
			]}}`)
		case "/lookup":
			mu.Lock()
			lookupCountries = append(lookupCountries, r.URL.Query().Get("country"))
			mu.Unlock()
			results := []map[string]any{}
			for _, raw := range strings.Split(r.URL.Query().Get("id"), ",") {
				switch raw {
				case "201":
					results = append(results, map[string]any{"collectionId": 201, "collectionName": "Present Album", "artistName": "Present Artist"})
				case "202":
					results = append(results, map[string]any{"collectionId": 202, "collectionName": "Fresh Album", "artistName": "Fresh Artist"})
				case "301":
					results = append(results, map[string]any{"collectionId": 301, "collectionName": "JP Real Album", "artistName": "JP Artist"})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"resultCount": len(results), "results": results})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	chartTestUseSongsServer(t, server)

	application := newApp(t)
	application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}
	library := t.TempDir()
	indexPlaylistTestFile(t, application, library,
		"Present Artist/Present Album/01 Track.flac", "Present Artist", "Present Album", "Track")
	application.invalidatePlaylistLibraryCache()
	if !application.playlistLibrary().hasAlbum("Present Artist", "Present Album") {
		t.Fatal("test library index did not report the present album")
	}

	for _, storefront := range []string{"us", "jp"} {
		rec, saved := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
			"storefront": storefront, "period": "daily", "chart_kind": "songs", "enabled": true,
		})
		if rec.Code != http.StatusOK || saved["ok"] != true || saved["limit"] != float64(50) {
			t.Fatalf("save %s status=%d body=%s", storefront, rec.Code, rec.Body.String())
		}
	}
	rows, err := application.loadSubscriptions()
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	byID := map[string]playlistSubscription{}
	for _, row := range rows {
		byID[row.PlaylistID] = row
		if row.ChartKind != appleMusicChartKindSongs || row.ChartLimit != 50 || row.IntervalHours != 24 || row.Storefront == "" {
			t.Fatalf("row=%+v", row)
		}
		past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		if _, err := application.updateSubscription(row.PlaylistID, func(r *playlistSubscription) { r.NextCheck = past }); err != nil {
			t.Fatal(err)
		}
	}
	usRow, ok := byID["applemusic-charts-us-songs-daily"]
	if !ok || usRow.Storefront != "us" || usRow.Platform != appleMusicChartsPlatform {
		t.Fatalf("us row=%+v", usRow)
	}
	jpRow, ok := byID["applemusic-charts-jp-songs-daily"]
	if !ok || jpRow.Storefront != "jp" || jpRow.Platform != appleMusicChartsPlatform {
		t.Fatalf("jp row=%+v", jpRow)
	}

	application.runDueSubscriptions()
	mu.Lock()
	usFetch, jpFetch := songsCalls["us"], songsCalls["jp"]
	countries := append([]string(nil), lookupCountries...)
	mu.Unlock()
	if usFetch != 1 || jpFetch != 1 {
		t.Fatalf("scheduled fetch calls us=%d jp=%d", usFetch, jpFetch)
	}
	sort.Strings(countries)
	uniqueCountries := countries[:0]
	for _, country := range countries {
		if len(uniqueCountries) == 0 || uniqueCountries[len(uniqueCountries)-1] != country {
			uniqueCountries = append(uniqueCountries, country)
		}
	}
	if strings.Join(uniqueCountries, ",") != "jp,us" {
		t.Fatalf("lookup countries=%v", countries)
	}
	rows, err = application.loadSubscriptions()
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows after due=%+v err=%v", rows, err)
	}
	for _, row := range rows {
		next, err := time.Parse(time.RFC3339, row.NextCheck)
		if err != nil || !next.After(time.Now().Add(23*time.Hour)) {
			t.Fatalf("%s daily next_check=%q err=%v", row.PlaylistID, row.NextCheck, err)
		}
		switch row.PlaylistID {
		case "applemusic-charts-us-songs-daily":
			if strings.Join(row.Seen, ",") != "202" || !strings.Contains(row.LastResult, "共 2 首歌曲、2 张所属专辑") || !strings.Contains(row.LastResult, "已排队 1 张，已入库 1 张") {
				t.Fatalf("us row after run=%+v", row)
			}
		case "applemusic-charts-jp-songs-daily":
			if strings.Join(row.Seen, ",") != "301" || !strings.Contains(row.LastResult, "已排队 1 张") {
				t.Fatalf("jp row after run=%+v", row)
			}
		}
	}

	application.runDueSubscriptions()
	mu.Lock()
	usAgain, jpAgain := songsCalls["us"], songsCalls["jp"]
	mu.Unlock()
	if usAgain != 1 || jpAgain != 1 {
		t.Fatalf("not-yet-due subscriptions fetched again: us=%d jp=%d", usAgain, jpAgain)
	}
}

func TestNeteaseHotSongsAlbumCompletionQueuesWholeAlbumsOnRefresh(t *testing.T) {
	var mu sync.Mutex
	tracks := []map[string]any{
		{"id": 1, "name": "热歌一", "ar": []map[string]any{{"name": "歌手甲"}}, "al": map[string]any{"id": 11, "name": "热门专辑"}, "dt": 200000},
		{"id": 2, "name": "热歌二", "ar": []map[string]any{{"name": "歌手甲"}}, "al": map[string]any{"id": 11, "name": "热门专辑"}, "dt": 210000},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/playlist/detail" || r.URL.Query().Get("id") != "3778678" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		current := append([]map[string]any(nil), tracks...)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "playlist": map[string]any{
			"id": 3778678, "name": "网易云热歌榜", "trackCount": len(current), "tracks": current,
		}})
	}))
	defer server.Close()

	application := newApp(t)
	application.playlistBases = map[string]string{"netease": server.URL}
	application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}
	playlistID := "netease-3778678"
	rec, fetched := chartTestRequest(t, application.fetchPlaylist, http.MethodPost, "/v1/playlists/fetch", map[string]any{
		"platform": "netease", "playlist_id": "3778678", "save": true, "subscribe": true, "enqueue": false,
	})
	if rec.Code != http.StatusOK || fetched["ok"] != true || fetched["playlist_id"] != playlistID || fetched["track_count"] != float64(2) {
		t.Fatalf("fetch playlist status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec, saved := chartTestRequest(t, application.saveSubscription, http.MethodPost, "/v1/subscriptions", map[string]any{
		"playlist_id": playlistID, "interval_hours": 24, "include_existing": true, "album_completion": true,
	})
	if rec.Code != http.StatusOK || saved["ok"] != true {
		t.Fatalf("save subscription status=%d body=%s", rec.Code, rec.Body.String())
	}
	rows, err := application.loadSubscriptions()
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if !rows[0].AlbumCompletion || rows[0].IntervalHours != 24 || !rows[0].IncludeExisting || rows[0].Platform != "netease" || rows[0].RemoteID != "3778678" {
		t.Fatalf("persisted subscription=%+v", rows[0])
	}

	first, err := application.runSubscriptionCheck(playlistID, false)
	if err != nil {
		t.Fatal(err)
	}
	if first["queued"] != 2 || first["new_tracks"] != 2 {
		t.Fatalf("first check result=%+v", first)
	}
	jobIDs, _ := first["job_ids"].([]string)
	if len(jobIDs) != 1 {
		t.Fatalf("first job_ids=%+v", first["job_ids"])
	}
	firstJobID := jobIDs[0]
	plan := subscriptionJobPlan(t, application, firstJobID)
	if plan.TrackOnly || plan.NeteaseTrackOnly || plan.NeteaseAlbumID != 11 {
		t.Fatalf("first album completion plan was reduced to single track: %+v", plan)
	}

	// 下一周期：远端新增一首来自新专辑的热门歌曲，仅新歌按所属整专入队，已见曲目不重复排队。
	mu.Lock()
	tracks = append(tracks, map[string]any{
		"id": 3, "name": "新热歌", "ar": []map[string]any{{"name": "歌手乙"}},
		"al": map[string]any{"id": 22, "name": "新热专辑"}, "dt": 230000,
	})
	mu.Unlock()
	if _, err := application.updateSubscription(playlistID, func(row *playlistSubscription) {
		row.NextCheck = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	}); err != nil {
		t.Fatal(err)
	}
	application.runDueSubscriptions()
	rows, err = application.loadSubscriptions()
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows after refresh=%+v err=%v", rows, err)
	}
	row := rows[0]
	if strings.Join(row.Seen, ",") == "" || !strings.Contains(row.LastResult, "新增且未入库 1 首") {
		t.Fatalf("row after scheduled refresh=%+v", row)
	}
	next, err := time.Parse(time.RFC3339, row.NextCheck)
	if err != nil || !next.After(time.Now().Add(23*time.Hour)) {
		t.Fatalf("next_check after refresh=%q err=%v", row.NextCheck, err)
	}
	// 第二周期通过后台到点调度生成的订阅任务应来自新专辑 22，且保持整专模式。
	var scheduledID string
	page, err := application.flows.List(nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range page.Jobs {
		if strings.HasPrefix(job.ID, "sub-"+playlistID+"-") && job.ID != firstJobID {
			scheduledID = job.ID
			break
		}
	}
	if scheduledID == "" {
		t.Fatalf("no scheduled album completion job created: jobs=%+v", page.Jobs)
	}
	plan = subscriptionJobPlan(t, application, scheduledID)
	if plan.TrackOnly || plan.NeteaseTrackOnly || plan.NeteaseAlbumID != 22 {
		t.Fatalf("scheduled refresh plan was reduced to single track: %+v", plan)
	}
}
