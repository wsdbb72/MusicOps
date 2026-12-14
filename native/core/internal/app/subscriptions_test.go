package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSubscriptionGroupsAlbumsByStableAlbumIdentity(t *testing.T) {
	guns := playlistTrack{Artist: "Guns N' Roses", Title: "Don't Cry", Album: "Greatest Hits", NeteaseAlbumID: 100}
	gunsOther := playlistTrack{Artist: "Axel Rose", Title: "Paradise City", Album: "Greatest Hits", NeteaseAlbumID: 100}
	joan := playlistTrack{Artist: "Joan Jett", Title: "I Hate Myself", Album: "Greatest Hits", NeteaseAlbumID: 200}

	firstKey, firstLabel := subscriptionTrackGroup(guns)
	secondKey, _ := subscriptionTrackGroup(gunsOther)
	otherKey, otherLabel := subscriptionTrackGroup(joan)
	if firstKey != secondKey || firstKey == otherKey {
		t.Fatalf("album-id groups first=%q second=%q other=%q", firstKey, secondKey, otherKey)
	}
	if firstLabel != "Greatest Hits" || otherLabel != "Greatest Hits" {
		t.Fatalf("labels first=%q other=%q", firstLabel, otherLabel)
	}
}

func TestSubscriptionAlbumNameCollisionIncludesArtistWithoutAlbumID(t *testing.T) {
	guns := playlistTrack{Artist: "Guns N' Roses", Album: "Greatest Hits", Title: "Don't Cry"}
	joan := playlistTrack{Artist: "Joan Jett", Album: "Greatest Hits", Title: "I Hate Myself"}
	firstKey, firstLabel := subscriptionTrackGroup(guns)
	secondKey, secondLabel := subscriptionTrackGroup(joan)
	if firstKey == secondKey {
		t.Fatalf("different artists with the same album name shared a group: %q", firstKey)
	}
	if firstLabel != "Guns N' Roses — Greatest Hits" || secondLabel != "Joan Jett — Greatest Hits" {
		t.Fatalf("labels first=%q second=%q", firstLabel, secondLabel)
	}
}

func TestSubscriptionMissingAlbumIdentityDoesNotMixTracks(t *testing.T) {
	first := playlistTrack{Title: "One", Album: "Greatest Hits"}
	second := playlistTrack{Title: "Two", Album: "Greatest Hits"}
	firstKey, _ := subscriptionTrackGroup(first)
	secondKey, _ := subscriptionTrackGroup(second)
	if firstKey == secondKey {
		t.Fatalf("unknown artist and no album id shared a group: %q", firstKey)
	}
}

func TestSubscriptionRequiresTargetAlbumCompletionWhenTrackExistsElsewhere(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	indexPlaylistTestFile(t, application, library,
		"Compilation/Artist A - Song One.flac",
		"Artist A", "Compilation", "Song One")
	application.invalidatePlaylistLibraryCache()
	index := application.playlistLibrary()
	track := playlistTrack{Artist: "Artist A", Album: "Single Album", Title: "Song One", Duration: "200", NeteaseSongID: 12}
	if !index.hasPlaylistRow(track) {
		t.Fatal("test recording is not present in the compilation")
	}
	if !playlistTrackNeedsSubscription(index, track) {
		t.Fatal("a recording in another release hid the missing target album from the subscription")
	}
}

func TestSubscriptionAlbumCompletionExpandsSingleTrackPlan(t *testing.T) {
	application := newApp(t)
	jobID := "sub-netease-590536461-complete-album"
	tracks := []playlistTrack{{
		Artist: "Artist", Title: "Song", Album: "Album", Duration: "180",
		NeteaseSongID: 42, NeteaseAlbumID: 84,
	}}
	if err := application.queueSubscriptionAlbum(jobID, "netease-590536461", "Album", tracks, true); err != nil {
		t.Fatal(err)
	}
	job, err := application.flows.Job(jobID)
	if err != nil || job == nil || job.ActiveTaskID == "" {
		t.Fatal(job, err)
	}
	task, err := application.tasks.Get(job.ActiveTaskID)
	if err != nil || task == nil {
		t.Fatal(task, err)
	}
	raw, found, err := application.tasks.Data(task.ID, "arguments", 0)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	plan, err := decodePlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	if plan.NeteaseOnly || plan.NeteaseTrackOnly || plan.NeteaseAlbumID != 84 || plan.NeteaseSongID != 42 {
		t.Fatalf("album completion plan was reduced to one track: %+v", plan)
	}
}

func TestManualSubscriptionCheckBypassesAlbumRetryAndKeepsFullAlbumPlan(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	if response := post(t, application, "/v1/settings/library", map[string]any{"library_dir": library}); response["ok"] != true {
		t.Fatal(response)
	}
	indexPlaylistTestFile(t, application, library,
		"Compilation/Artist A - Song One.flac",
		"Artist A", "Compilation", "Song One")
	application.invalidatePlaylistLibraryCache()

	playlistID := "netease-590536461-manual"
	track := playlistTrack{
		Artist: "Artist A", Album: "Single Album", Title: "Song One", Duration: "200",
		NeteaseSongID: 12, NeteaseAlbumID: 34,
	}
	tracks := []playlistTrack{track}
	if err := application.writeSavedPlaylist(playlistID, "Album target", tracks); err != nil {
		t.Fatal(err)
	}
	key := trackKey(track)
	future := time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)
	lastChecked := time.Now().UTC().Format(time.RFC3339)
	if err := application.storeSubscriptions([]playlistSubscription{{
		PlaylistID: playlistID, Name: "Album target", IntervalHours: 24, IncludeExisting: true,
		Seen: []string{key}, RetryMissing: map[string]string{key: future},
		AlbumRetry: map[string]string{key: future}, LastChecked: lastChecked,
	}}); err != nil {
		t.Fatal(err)
	}

	automatic, err := application.runSubscriptionCheck(playlistID, false)
	if err != nil || automatic["queued"] != 0 {
		t.Fatalf("automatic check ignored album retry: result=%+v err=%v", automatic, err)
	}
	manual, err := application.runSubscriptionCheck(playlistID, true)
	if err != nil || manual["queued"] != 1 {
		t.Fatalf("manual check did not bypass album retry: result=%+v err=%v", manual, err)
	}
	if manual["album_completion_tracks"] != 1 || manual["missing_tracks"] != 0 || manual["new_tracks"] != 0 {
		t.Fatalf("album completion was counted as a missing recording: %+v", manual)
	}
	ids := manual["job_ids"].([]string)
	job, err := application.flows.Job(ids[0])
	if err != nil || job == nil || job.ActiveTaskID == "" {
		t.Fatal(job, err)
	}
	task, err := application.tasks.Get(job.ActiveTaskID)
	if err != nil || task == nil {
		t.Fatal(task, err)
	}
	raw, found, err := application.tasks.Data(task.ID, "arguments", 0)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	plan, err := decodePlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	if plan.NeteaseOnly || plan.NeteaseTrackOnly || plan.NeteaseAlbumID != 34 || plan.NeteaseSongID != 12 {
		t.Fatalf("manual album completion was reduced to one track: %+v", plan)
	}

	// 同一专辑任务仍在途时再次手动检查，应复用在途任务，不再重复排队第二个专辑任务。
	second, err := application.runSubscriptionCheck(playlistID, true)
	if err != nil {
		t.Fatalf("second manual check failed: %v", err)
	}
	if second["queued"] != 0 {
		t.Fatalf("second manual check queued duplicate in-flight album job: %+v", second)
	}
}

func TestTruncatedSubscriptionRefreshMergesRemoteNewTracks(t *testing.T) {
	mode := "shorter"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg" || r.URL.Query().Get("disstid") != "456" {
			http.NotFound(w, r)
			return
		}
		var body string
		switch mode {
		case "shorter":
			// 远端声称 3 首但返回 2 首（截断），包含 1 首已有与 1 首新增，总数(2) < 本地(3)
			if r.URL.Query().Get("song_begin") == "0" {
				body = `{"code":0,"cdlist":[{"disstid":456,"dissname":"我的喜欢","songnum":3,"songlist":[{"name":"第一首","singer":[{"name":"甲"}],"albumname":"旧专","interval":200},{"name":"新加曲一","singer":[{"name":"丁"}],"albumname":"新专一","interval":210}]}]}`
			} else {
				body = `{"code":0,"cdlist":[{"disstid":456,"dissname":"我的喜欢","songnum":3,"songlist":[]}]}`
			}
		case "longer":
			// 本地已有 4 首，远端声称 6 首但返回 5 首（截断且 len(remote) >= len(local)），包含新增曲目
			if r.URL.Query().Get("song_begin") == "0" {
				body = `{"code":0,"cdlist":[{"disstid":456,"dissname":"我的喜欢","songnum":6,"songlist":[` +
					`{"name":"第一首","singer":[{"name":"甲"}],"albumname":"旧专","interval":200},` +
					`{"name":"第二首","singer":[{"name":"乙"}],"albumname":"旧专","interval":190},` +
					`{"name":"第三首","singer":[{"name":"丙"}],"albumname":"旧专","interval":180},` +
					`{"name":"新加曲一","singer":[{"name":"丁"}],"albumname":"新专一","interval":210},` +
					`{"name":"新加曲二","singer":[{"name":"戊"}],"albumname":"新专二","interval":220}` +
					`]}]}`
			} else {
				body = `{"code":0,"cdlist":[{"disstid":456,"dissname":"我的喜欢","songnum":6,"songlist":[]}]}`
			}
		}
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	application := newApp(t)
	application.playlistBases = map[string]string{"qqmusic": server.URL}
	slug := "qqmusic-456"
	local := []playlistTrack{
		{Artist: "甲", Album: "旧专", Title: "第一首", Duration: "200"},
		{Artist: "乙", Album: "旧专", Title: "第二首", Duration: "190"},
		{Artist: "丙", Album: "旧专", Title: "第三首", Duration: "180"},
	}
	if err := application.writeSavedPlaylist(slug, "我的喜欢", local); err != nil {
		t.Fatal(err)
	}
	seen := []string{trackKey(local[0]), trackKey(local[1]), trackKey(local[2])}
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	retry := map[string]string{seen[0]: future, seen[1]: future, seen[2]: future}
	if err := application.storeSubscriptions([]playlistSubscription{{
		PlaylistID: slug, Name: "我的喜欢", IntervalHours: 6, Platform: "qqmusic", RemoteID: "456",
		Seen: seen, RetryMissing: retry, LastChecked: "2026-01-01T00:00:00Z",
	}}); err != nil {
		t.Fatal(err)
	}

	first, err := application.runSubscriptionCheck(slug, false)
	if err != nil {
		t.Fatal(err)
	}
	if first["preserved"] != true || first["truncated"] != true || first["local_track_count"] != 4 || first["queued"] != 1 {
		t.Fatalf("unexpected first check result: %+v", first)
	}
	saved, _, err := application.readSavedPlaylist(slug)
	if err != nil || len(saved) != 4 {
		t.Fatalf("expected 4 merged tracks persisted, got len=%d err=%v", len(saved), err)
	}

	mode = "longer"
	second, err := application.runSubscriptionCheck(slug, false)
	if err != nil {
		t.Fatal(err)
	}
	if second["preserved"] != true || second["truncated"] != true || second["local_track_count"] != 5 || second["queued"] != 1 {
		t.Fatalf("unexpected second check result when remote is longer than local: %+v", second)
	}
	saved2, _, err := application.readSavedPlaylist(slug)
	if err != nil || len(saved2) != 5 {
		t.Fatalf("expected 5 merged tracks persisted, got len=%d err=%v", len(saved2), err)
	}
}
