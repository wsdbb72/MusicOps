package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestSubscriptionLargePlaylistQueuesEveryAlbumGroup(t *testing.T) {
	application := newApp(t)
	const albums = 150
	tracks := make([]playlistTrack, 0, albums*2)
	for album := 0; album < albums; album++ {
		for song := 0; song < 2; song++ {
			tracks = append(tracks, playlistTrack{
				Artist:   fmt.Sprintf("Artist %03d", album),
				Album:    fmt.Sprintf("Album %03d", album),
				Title:    fmt.Sprintf("Song %d", song),
				Duration: "180",
			})
		}
	}
	slug := "local-big-playlist"
	if err := application.writeSavedPlaylist(slug, "Big Playlist", tracks); err != nil {
		t.Fatal(err)
	}
	if err := application.storeSubscriptions([]playlistSubscription{{
		PlaylistID: slug, Name: "Big Playlist", IntervalHours: 24, IncludeExisting: true,
		LastChecked: "2026-01-01T00:00:00Z",
	}}); err != nil {
		t.Fatal(err)
	}
	result, err := application.runSubscriptionCheck(slug, false)
	if err != nil {
		t.Fatal(err)
	}
	if result["queued"] != albums*2 {
		t.Fatalf("queued=%v want=%d result=%+v", result["queued"], albums*2, result)
	}
	jobIDs, _ := result["job_ids"].([]string)
	if len(jobIDs) != albums {
		t.Fatalf("job_ids=%d want=%d", len(jobIDs), albums)
	}
	rows, err := application.loadSubscriptions()
	if err != nil || len(rows) != 1 || len(rows[0].Seen) != len(tracks) {
		t.Fatalf("subscription state did not record all tracks: rows=%+v err=%v", rows, err)
	}
}

func TestNeteaseArtistSubscriptionPaginatesAllSongs(t *testing.T) {
	const total = 250
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/artist/songs" || r.URL.Query().Get("id") != "6452" {
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 100 {
			limit = 100
		}
		end := offset + limit
		if end > total {
			end = total
		}
		songs := make([]map[string]any, 0, end-offset)
		for i := offset; i < end; i++ {
			songs = append(songs, map[string]any{
				"id": i + 1, "name": fmt.Sprintf("Song %d", i+1),
				"ar": []map[string]any{{"id": 6452, "name": "Artist"}},
				"al": map[string]any{"id": 1000 + i + 1, "name": "Album"}, "dt": 180000,
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200, "songs": songs, "more": end < total, "total": total,
		})
	}))
	defer server.Close()
	application := newApp(t)
	application.neteaseBases = map[string]string{"api": server.URL}
	remote, err := application.fetchNeteaseSubscriptionArtist(context.Background(), "6452")
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.Tracks) != total || remote.Truncated {
		t.Fatalf("tracks=%d truncated=%v", len(remote.Tracks), remote.Truncated)
	}
	if requests.Load() != 3 {
		t.Fatalf("requests=%d want=3", requests.Load())
	}
	if remote.Tracks[0].Title != "Song 1" || remote.Tracks[total-1].Title != fmt.Sprintf("Song %d", total) {
		t.Fatalf("first=%q last=%q", remote.Tracks[0].Title, remote.Tracks[total-1].Title)
	}
}

func TestPlaylistPaginationExceedsLegacyTwentyPageCap(t *testing.T) {
	const total = 25
	var requests atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg", func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		begin, _ := strconv.Atoi(r.URL.Query().Get("song_begin"))
		page := begin / 1000
		songs := []map[string]any{}
		if page < total {
			songs = append(songs, map[string]any{
				"name": fmt.Sprintf("Song %d", page+1), "singer": []map[string]any{{"name": "Artist"}},
				"albumname": "Album", "interval": 200,
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "cdlist": []any{map[string]any{
			"disstid": 123, "dissname": "Long", "songnum": total, "songlist": songs,
		}}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	application := newApp(t)
	remote, err := application.fetchPaged(context.Background(), remotePlatforms["qqmusic"], "qqmusic", server.URL, "123", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.Tracks) != total || remote.Truncated {
		t.Fatalf("tracks=%d truncated=%v", len(remote.Tracks), remote.Truncated)
	}
	if requests.Load() != total {
		t.Fatalf("requests=%d want=%d", requests.Load(), total)
	}
}

func TestKugouCollectionPaginatesBeyondTwentyPages(t *testing.T) {
	const total = 25
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/get_other_list_file", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		info := []map[string]any{}
		if page >= 1 && page <= total {
			info = append(info, map[string]any{"songname": fmt.Sprintf("Song %d", page), "singername": "Artist", "duration": 180})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 1, "data": map[string]any{
			"count": total, "name": "Long Kugou", "info": info,
		}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	application := newApp(t)
	tracks, name, truncated, err := application.kugouCollectionPages(context.Background(), server.URL, "collection_long")
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != total || truncated || name != "Long Kugou" {
		t.Fatalf("tracks=%d truncated=%v name=%q", len(tracks), truncated, name)
	}
}

func TestNonNeteaseMultiTrackSubscriptionAlbumHasConfirmedIdentity(t *testing.T) {
	application := newApp(t)
	jobID := "sub-qqmusic-777-album"
	tracks := []playlistTrack{
		{Artist: "Artist A", Title: "One", Album: "Album X", Duration: "200"},
		{Artist: "Artist A", Title: "Two", Album: "Album X", Duration: "210"},
	}
	if err := application.queueSubscriptionAlbum(jobID, "qqmusic-777", "Album X", tracks, false); err != nil {
		t.Fatal(err)
	}
	plan := subscriptionJobPlan(t, application, jobID)
	if !plan.Identity.IdentityConfirmed || !plan.Identity.TracklistVerified || plan.Identity.Source != "playlist" {
		t.Fatalf("identity not confirmed: %+v", plan.Identity)
	}
	if plan.ExpectedArtist != "Artist A" || plan.ExpectedTitle != "Album X" || plan.NeteaseTrackOnly {
		t.Fatalf("unexpected plan: %+v", plan)
	}
}

func TestNeteaseMultiTrackSubscriptionAlbumKeepsNeteaseIdentity(t *testing.T) {
	application := newApp(t)
	jobID := "sub-netease-888-album"
	tracks := []playlistTrack{
		{Artist: "Artist A", Title: "One", Album: "Album X", Duration: "200", NeteaseSongID: 11, NeteaseAlbumID: 84},
		{Artist: "Artist A", Title: "Two", Album: "Album X", Duration: "210", NeteaseSongID: 12, NeteaseAlbumID: 84},
	}
	if err := application.queueSubscriptionAlbum(jobID, "netease-888", "Album X", tracks, false); err != nil {
		t.Fatal(err)
	}
	plan := subscriptionJobPlan(t, application, jobID)
	if !plan.Identity.IdentityConfirmed || plan.Identity.Source != "netease" ||
		plan.Identity.SubjectID != "netease:album:84:2" || plan.NeteaseAlbumID != 84 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
}

func TestNonNeteaseSingleTrackSubscriptionIsTrackOnly(t *testing.T) {
	application := newApp(t)
	jobID := "sub-qqmusic-778-album"
	tracks := []playlistTrack{
		{Artist: "Artist A", Title: "Only One (Live)", Album: "Album Y", Duration: "201"},
	}
	if err := application.queueSubscriptionAlbum(jobID, "qqmusic-778", "Album Y", tracks, false); err != nil {
		t.Fatal(err)
	}
	plan := subscriptionJobPlan(t, application, jobID)
	if !plan.TrackOnly || plan.PlaylistTrack != "Only One (Live)" || plan.ExpectedDuration != 201 {
		t.Fatalf("single track plan missing track-only metadata: %+v", plan)
	}
	if plan.NeteaseTrackOnly {
		t.Fatal("non-Netease single track must not force NetEase-only fallback")
	}
}

func subscriptionJobPlan(t *testing.T, application *App, jobID string) SearchPlan {
	t.Helper()
	job, err := application.flows.Job(jobID)
	if err != nil || job == nil || job.ActiveTaskID == "" {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	raw, found, err := application.tasks.Data(job.ActiveTaskID, "arguments", 0)
	if err != nil || !found {
		t.Fatalf("arguments found=%v err=%v", found, err)
	}
	plan, err := decodePlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestNeteasePlaylistKeepsTrackIDOrderAndDuplicates(t *testing.T) {
	var detailCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/playlist/detail", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "playlist": map[string]any{
			"id": 555, "name": "顺序", "trackCount": 4,
			"tracks": []map[string]any{
				{"id": 1, "name": "One", "ar": []map[string]any{{"name": "甲"}}, "al": map[string]any{"id": 10, "name": "专"}, "dt": 1000},
			},
			"trackIds": []map[string]any{{"id": 3}, {"id": 1}, {"id": 3}, {"id": 2}},
		}})
	})
	mux.HandleFunc("/api/v3/song/detail", func(w http.ResponseWriter, r *http.Request) {
		detailCalls.Add(1)
		var query []struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal([]byte(r.URL.Query().Get("c")), &query); err != nil {
			http.Error(w, "bad c", http.StatusBadRequest)
			return
		}
		songs := make([]map[string]any, 0, len(query))
		for _, item := range query {
			title := map[int]string{2: "Two", 3: "Three"}[item.ID]
			if title == "" {
				continue
			}
			songs = append(songs, map[string]any{
				"id": item.ID, "name": title, "ar": []map[string]any{{"name": "甲"}},
				"al": map[string]any{"id": 10, "name": "专"}, "dt": 1000,
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": songs})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	application := newApp(t)
	remote, err := application.fetchRemotePlaylist(context.Background(), "netease", "555", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if remote.Truncated {
		t.Fatal("grey/missing songs marked playlist truncated")
	}
	if detailCalls.Load() != 1 {
		t.Fatalf("detailCalls=%d want=1", detailCalls.Load())
	}
	wantTitles := []string{"Three", "One", "Three", "Two"}
	wantIDs := []int64{3, 1, 3, 2}
	if len(remote.Tracks) != len(wantTitles) {
		t.Fatalf("tracks=%d want=%d: %+v", len(remote.Tracks), len(wantTitles), remote.Tracks)
	}
	for i := range wantTitles {
		if remote.Tracks[i].Title != wantTitles[i] || remote.Tracks[i].NeteaseSongID != wantIDs[i] {
			t.Fatalf("track[%d]=%q/%d want=%q/%d", i, remote.Tracks[i].Title, remote.Tracks[i].NeteaseSongID, wantTitles[i], wantIDs[i])
		}
	}
}

func TestNeteasePlaylistUnavailableSongDoesNotTruncate(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/playlist/detail", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "playlist": map[string]any{
			"id": 556, "name": "灰歌", "trackCount": 3,
			"tracks": []map[string]any{
				{"id": 1, "name": "One", "ar": []map[string]any{{"name": "甲"}}, "al": map[string]any{"name": "专"}, "dt": 1000},
			},
			"trackIds": []map[string]any{{"id": 1}, {"id": 2}, {"id": 3}},
		}})
	})
	mux.HandleFunc("/api/v3/song/detail", func(w http.ResponseWriter, r *http.Request) {
		// id 2 是灰歌，详情接口不返回；只返回 id 3。
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": []map[string]any{{
			"id": 3, "name": "Three", "ar": []map[string]any{{"name": "甲"}}, "al": map[string]any{"name": "专"}, "dt": 1000,
		}}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	application := newApp(t)
	remote, err := application.fetchRemotePlaylist(context.Background(), "netease", "556", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if remote.Truncated || len(remote.Tracks) != 2 {
		t.Fatalf("tracks=%+v truncated=%v", remote.Tracks, remote.Truncated)
	}
	if remote.Tracks[0].Title != "One" || remote.Tracks[1].Title != "Three" {
		t.Fatalf("tracks=%+v", remote.Tracks)
	}
}

func TestNeteasePlaylistAllowsEmptySnapshot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "playlist": map[string]any{
			"id": 557, "name": "空歌单", "trackCount": 0, "tracks": []any{}, "trackIds": []any{},
		}})
	}))
	defer server.Close()
	application := newApp(t)
	remote, err := application.fetchRemotePlaylist(context.Background(), "netease", "557", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.Tracks) != 0 || remote.Truncated || remote.Name != "空歌单" {
		t.Fatalf("remote=%+v", remote)
	}
}

func TestNeteasePlaylistResponseLimitIsEnforced(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", playlistResponseLimit+64)))
	}))
	defer server.Close()
	application := newApp(t)
	_, err := application.fetchRemotePlaylist(context.Background(), "netease", "558", server.URL)
	if err == nil || !strings.Contains(err.Error(), "8MB") {
		t.Fatalf("expected response limit error, got %v", err)
	}
}

func TestNeteaseSongDetailRetriesTransientFailure(t *testing.T) {
	var detailCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/playlist/detail", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "playlist": map[string]any{
			"id": 559, "name": "重试", "trackCount": 2,
			"trackIds": []map[string]any{{"id": 1}, {"id": 2}},
		}})
	})
	mux.HandleFunc("/api/v3/song/detail", func(w http.ResponseWriter, r *http.Request) {
		if detailCalls.Add(1) == 1 {
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": []map[string]any{
			{"id": 1, "name": "One", "ar": []map[string]any{{"name": "甲"}}, "al": map[string]any{"name": "专"}, "dt": 1000},
			{"id": 2, "name": "Two", "ar": []map[string]any{{"name": "甲"}}, "al": map[string]any{"name": "专"}, "dt": 1000},
		}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	application := newApp(t)
	remote, err := application.fetchRemotePlaylist(context.Background(), "netease", "559", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.Tracks) != 2 || remote.Truncated || detailCalls.Load() < 2 {
		t.Fatalf("tracks=%d truncated=%v calls=%d", len(remote.Tracks), remote.Truncated, detailCalls.Load())
	}
}

func TestNeteaseSongDetailFailureKeepsAlreadyFetchedPrefix(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/playlist/detail", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "playlist": map[string]any{
			"id": 560, "name": "部分", "trackCount": 2,
			"tracks": []map[string]any{
				{"id": 1, "name": "One", "ar": []map[string]any{{"name": "甲"}}, "al": map[string]any{"name": "专"}, "dt": 1000},
			},
			"trackIds": []map[string]any{{"id": 1}, {"id": 2}},
		}})
	})
	mux.HandleFunc("/api/v3/song/detail", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusInternalServerError)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	application := newApp(t)
	remote, err := application.fetchRemotePlaylist(context.Background(), "netease", "560", server.URL)
	if err != nil {
		t.Fatalf("partial failure dropped the whole playlist: %v", err)
	}
	if len(remote.Tracks) != 1 || remote.Tracks[0].Title != "One" || !remote.Truncated {
		t.Fatalf("remote=%+v", remote)
	}
}

func TestIncompletePlaylistFetchMergesRemoteNewTracks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg" || r.URL.Query().Get("disstid") != "123" {
			http.NotFound(w, r)
			return
		}
		songList := `[]`
		if r.URL.Query().Get("song_begin") == "0" {
			songList = `[{"name":"第一首","singer":[{"name":"甲"}],"albumname":"完整专辑","interval":200},` +
				`{"name":"新加曲","singer":[{"name":"丁"}],"albumname":"新专辑","interval":180}]`
		}
		_, _ = w.Write([]byte(`{"code":0,"cdlist":[{"disstid":123,"dissname":"完整歌单","songnum":4,"songlist":` + songList + `}]}`))
	}))
	defer server.Close()
	application := newApp(t)
	slug := "qqmusic-123"
	local := []playlistTrack{
		{Artist: "甲", Album: "完整专辑", Title: "第一首", Duration: "200"},
		{Artist: "乙", Album: "完整专辑", Title: "第二首", Duration: "180"},
		{Artist: "丙", Album: "完整专辑", Title: "第三首", Duration: "190"},
	}
	if err := application.writeSavedPlaylist(slug, "完整歌单", local); err != nil {
		t.Fatal(err)
	}
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "qqmusic", "playlist_id": "123", "base_url": server.URL, "save": true,
	})
	if fetched["truncated"] != true || fetched["canonical_reused"] != true ||
		fetched["track_count"] != float64(4) || fetched["remote_track_count"] != float64(2) {
		t.Fatal(fetched)
	}
	saved, _, err := application.readSavedPlaylist(slug)
	if err != nil || len(saved) != 4 {
		t.Fatalf("merged playlist not persisted: len=%d err=%v", len(saved), err)
	}
	found := false
	for _, track := range saved {
		if track.Title == "新加曲" {
			found = true
		}
	}
	if !found {
		t.Fatalf("remote new track lost: %+v", saved)
	}
}

func TestNeedsReviewPlaylistJobReusedForSameTargetAndAlbumIDDifferentiatesKey(t *testing.T) {
	application := newApp(t)
	application.mu.Lock()
	application.paused = true
	application.mu.Unlock()
	row := playlistTrack{Artist: "Artist", Album: "Album", Title: "Song", NeteaseSongID: 1, NeteaseAlbumID: 2}
	first, err := application.startPlaylistAlbumJob(context.Background(), nil, "pl-netease-review", []string{"dicmusic"}, 0, row, true, false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixNano()
	token := claimAndBeginWorkflowTask(t, application, first, "identify", now+100)
	if _, err := application.flows.Complete("review-"+first, token, workflow.Complete{
		Edge: workflow.EdgeTerminal, NextStage: "needs_review", ReviewKind: "metadata",
		TaskState: "blocked", ErrorClass: "IDENTITY_UNCONFIRMED", NowNS: now + 200,
	}); err != nil {
		t.Fatal(err)
	}
	reused, err := application.startPlaylistAlbumJob(context.Background(), nil, "pl-netease-review", []string{"dicmusic"}, 0, row, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if reused != first {
		t.Fatalf("needs_review job was replaced: first=%s reused=%s", first, reused)
	}
	job, err := application.flows.Job(first)
	if err != nil || job == nil || job.Stage != "needs_review" || job.CancelRequested {
		t.Fatalf("needs_review job was cancelled: job=%+v err=%v", job, err)
	}

	other := row
	other.NeteaseAlbumID = 3
	otherID, err := application.startPlaylistAlbumJob(context.Background(), nil, "pl-netease-review", []string{"dicmusic"}, 0, other, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if otherID == first {
		t.Fatal("same album name with different NeteaseAlbumID reused the wrong job")
	}

	plain := playlistTrack{Artist: "Plain Artist", Album: "Same Album", Title: "Track"}
	plainFirst, err := application.startPlaylistAlbumJob(context.Background(), nil, "pl-plain", []string{"dicmusic"}, 0, plain, true, false)
	if err != nil {
		t.Fatal(err)
	}
	plainReused, err := application.startPlaylistAlbumJob(context.Background(), nil, "pl-plain", []string{"dicmusic"}, 0, plain, true, false)
	if err != nil || plainReused != plainFirst {
		t.Fatalf("non-NetEase job key compatibility broke: first=%s reused=%s err=%v", plainFirst, plainReused, err)
	}
}

func TestPlaylistAlbumTagMatchesWholeAlbumWords(t *testing.T) {
	if playlistAlbumTagMatches("Hits", "Greatest Hits") {
		t.Fatal("partial word suffix wrongly matched Greatest Hits")
	}
	if playlistAlbumTagMatches("Hits", "Artist - Greatest Hits") {
		t.Fatal("partial suffix after artist separator wrongly matched")
	}
	if !playlistAlbumTagMatches("Greatest Hits", "greatest  hits!") {
		t.Fatal("normalized whole album name did not match")
	}
	if !playlistAlbumTagMatches("Album", "Artist - Album") {
		t.Fatal("artist-prefixed album with explicit separator did not match")
	}
}

func TestUpdateStoredSubscriptionPreservesConcurrentUserChanges(t *testing.T) {
	application := newApp(t)
	original := playlistSubscription{
		PlaylistID: "qqmusic-9", Name: "Old", IntervalHours: 24, Platform: "qqmusic", RemoteID: "9",
	}
	if err := application.storeSubscriptions([]playlistSubscription{original}); err != nil {
		t.Fatal(err)
	}
	if _, err := application.updateSubscription("qqmusic-9", func(row *playlistSubscription) {
		row.Paused = true
		row.Name = "Renamed"
		row.IntervalHours = 12
		row.LastResult = "已暂停"
	}); err != nil {
		t.Fatal(err)
	}
	checked := original
	checked.LastResult = "已排队：新增且未入库 1 首"
	checked.LastChecked = "2026-01-02T00:00:00Z"
	if err := application.updateStoredSubscription(checked); err != nil {
		t.Fatal(err)
	}
	rows, err := application.loadSubscriptions()
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	got := rows[0]
	if !got.Paused || got.Name != "Renamed" || got.IntervalHours != 12 || got.LastResult != checked.LastResult {
		t.Fatalf("concurrent user fields overwritten: %+v", got)
	}
}
