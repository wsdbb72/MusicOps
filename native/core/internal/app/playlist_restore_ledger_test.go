package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func placementTestTrack(title string) playlistTrack {
	return playlistTrack{Artist: "Artist", Album: "Album", Title: title, Duration: "180"}
}

func placementTestPlaylist(t *testing.T, application *App, id, name string, titles ...string) {
	t.Helper()
	rows := make([]playlistTrack, 0, len(titles))
	for _, title := range titles {
		rows = append(rows, placementTestTrack(title))
	}
	if err := application.writeSavedPlaylist(id, name, rows); err != nil {
		t.Fatal(err)
	}
}

func placementTestTitles(t *testing.T, application *App, id string) []string {
	t.Helper()
	rows, _, err := application.readSavedPlaylist(id)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Title)
	}
	return out
}

func seedPendingPlacement(t *testing.T, application *App, playlistID string, track playlistTrack, position int, jobIDs, requestIDs []string) {
	t.Helper()
	entry := playlistPlacement{
		PlaylistID: playlistID, PlaylistName: "Mix", Track: track, Position: position,
		JobIDs: jobIDs, RequestIDs: requestIDs,
	}
	if err := application.upsertPlaylistPlacement(entry); err != nil {
		t.Fatal(err)
	}
}

func TestPlaylistPlacementLedgerSurvivesRestartAndRestoresPosition(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	first, err := Open(stateDir, backupDir, "test-password-16b")
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = first.Close()
		}
	}()
	placementTestPlaylist(t, first, "mix", "Mix", "A", "C", "D")
	incoming := first.workPath("incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		t.Fatal(err)
	}
	allRows := []playlistTrack{
		placementTestTrack("A"), placementTestTrack("B"), placementTestTrack("C"), placementTestTrack("D"),
	}
	if err := os.WriteFile(filepath.Join(incoming, playlistFileName("pl-mix-abc123")), encodeM3U("Mix", allRows), 0o600); err != nil {
		t.Fatal(err)
	}
	first.recordPlaylistPlacementForManifest("pl-mix-abc123", allRows, 1, placementTestTrack("B"), "trk-mix-1")
	first.bindPlaylistPlacementRequest(
		workflow.Job{ID: "trk-mix-1", RootID: "trk-mix-1", BatchID: "pl-mix-abc123"},
		SearchPlan{RootJobID: "trk-mix-1"}, placementTestTrack("B"), "req-mix-1")
	pending, err := first.loadPlaylistPlacements()
	if err != nil || len(pending) != 1 || pending[0].PlaylistID != "mix" || pending[0].Position != 1 || pending[0].Track.Title != "B" {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	if !playlistPlacementHas(pending[0].RequestIDs, "req-mix-1") {
		t.Fatalf("request binding missing: %+v", pending[0])
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true

	// 关闭并重新打开同一个 App 目录，账本必须从磁盘重新加载。
	second, err := Open(stateDir, backupDir, "test-password-16b")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	reloaded, err := second.loadPlaylistPlacements()
	if err != nil || len(reloaded) != 1 || reloaded[0].Position != 1 {
		t.Fatalf("reloaded=%+v err=%v", reloaded, err)
	}
	second.applyPlaylistPlacementsForPublish(context.Background(), publishPayload{
		RootID: "trk-mix-1", Receipts: []publishReceipt{{RequestID: "req-mix-1"}},
	})
	got := placementTestTitles(t, second, "mix")
	if strings.Join(got, ",") != "A,B,C,D" {
		t.Fatalf("order after restore = %v", got)
	}
	if remaining, err := second.loadPlaylistPlacements(); err != nil || len(remaining) != 0 {
		t.Fatalf("ledger not cleared after apply: %+v err=%v", remaining, err)
	}
}

func TestPlaylistPlacementInsertsAtFrontMiddleAndEnd(t *testing.T) {
	cases := []struct {
		name     string
		position int
		want     string
	}{
		{"front", 0, "B,A,C,D"},
		{"middle", 1, "A,B,C,D"},
		{"end", 3, "A,C,D,B"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			application := newApp(t)
			placementTestPlaylist(t, application, "mix", "Mix", "A", "C", "D")
			seedPendingPlacement(t, application, "mix", placementTestTrack("B"), tc.position, []string{"trk-pos"}, []string{"req-pos"})
			application.applyPlaylistPlacementsForPublish(context.Background(), publishPayload{
				RootID: "trk-pos", Receipts: []publishReceipt{{RequestID: "req-pos"}},
			})
			if got := strings.Join(placementTestTitles(t, application, "mix"), ","); got != tc.want {
				t.Fatalf("order = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestPlaylistPlacementDoubleCallbackIsIdempotent(t *testing.T) {
	application := newApp(t)
	placementTestPlaylist(t, application, "mix", "Mix", "A", "C")
	seedPendingPlacement(t, application, "mix", placementTestTrack("B"), 1, []string{"trk-double"}, []string{"req-double"})
	payload := publishPayload{RootID: "trk-double", Receipts: []publishReceipt{{RequestID: "req-double"}}}
	application.applyPlaylistPlacementsForPublish(context.Background(), payload)
	if got := strings.Join(placementTestTitles(t, application, "mix"), ","); got != "A,B,C" {
		t.Fatalf("first apply order = %s", got)
	}
	path, err := application.findSavedPlaylistFile("mix")
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟中断后账本仍在：再次回调时曲目已恰好在目标位置，必须 no-op 且不重复。
	seedPendingPlacement(t, application, "mix", placementTestTrack("B"), 1, []string{"trk-double"}, []string{"req-double"})
	application.applyPlaylistPlacementsForPublish(context.Background(), payload)
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("second callback rewrote playlist:\nbefore=%s\nafter=%s", before, after)
	}
	if got := placementTestTitles(t, application, "mix"); len(got) != 3 {
		t.Fatalf("duplicate track inserted: %v", got)
	}
	if remaining, err := application.loadPlaylistPlacements(); err != nil || len(remaining) != 0 {
		t.Fatalf("ledger not cleared: %+v err=%v", remaining, err)
	}
}

func TestPlaylistPlacementReconcilesExistingTrackAtDifferentPosition(t *testing.T) {
	application := newApp(t)
	placementTestPlaylist(t, application, "mix", "Mix", "A", "C", "B")
	seedPendingPlacement(t, application, "mix", placementTestTrack("B"), 1, []string{"trk-move"}, []string{"req-move"})
	application.applyPlaylistPlacementsForPublish(context.Background(), publishPayload{
		RootID: "trk-move", Receipts: []publishReceipt{{RequestID: "req-move"}},
	})
	got := placementTestTitles(t, application, "mix")
	if strings.Join(got, ",") != "A,B,C" {
		t.Fatalf("order after reconcile = %v", got)
	}
}

func TestPlaylistPlacementLedgerLoadReconcilesDuplicateEntries(t *testing.T) {
	application := newApp(t)
	placementTestPlaylist(t, application, "mix", "Mix", "A", "C")
	track := placementTestTrack("B")
	duplicates := []playlistPlacement{
		{PlaylistID: "mix", PlaylistName: "Mix", Track: track, Position: 1, JobIDs: []string{"trk-old"}, RequestIDs: []string{"req-1"}, CreatedNS: 10},
		{PlaylistID: "mix", PlaylistName: "Mix", Track: track, Position: 2, JobIDs: []string{"trk-new"}, RequestIDs: []string{"req-2"}, CreatedNS: 20},
	}
	data, err := json.Marshal(duplicates)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(application.playlistPlacementLedgerPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := application.loadPlaylistPlacements()
	if err != nil || len(loaded) != 1 {
		t.Fatalf("loaded=%+v err=%v", loaded, err)
	}
	if loaded[0].Position != 1 || !playlistPlacementHas(loaded[0].JobIDs, "trk-old") || !playlistPlacementHas(loaded[0].JobIDs, "trk-new") ||
		!playlistPlacementHas(loaded[0].RequestIDs, "req-1") || !playlistPlacementHas(loaded[0].RequestIDs, "req-2") {
		t.Fatalf("duplicates not reconciled: %+v", loaded[0])
	}
	application.applyPlaylistPlacementsForPublish(context.Background(), publishPayload{
		RootID: "trk-new", Receipts: []publishReceipt{{RequestID: "req-2"}},
	})
	if got := strings.Join(placementTestTitles(t, application, "mix"), ","); got != "A,B,C" {
		t.Fatalf("order after reconciled apply = %s", got)
	}
}

func TestPlaylistPlacementRetrySafeWhenDownloadFailsThenSucceeds(t *testing.T) {
	application := newApp(t)
	placementTestPlaylist(t, application, "mix", "Mix", "A", "C")
	// 下载尚未成功：账本只有任务绑定，没有回执绑定。
	seedPendingPlacement(t, application, "mix", placementTestTrack("B"), 1, []string{"trk-retry"}, nil)
	application.applyPlaylistPlacementsForPublish(context.Background(), publishPayload{
		RootID: "trk-retry", Receipts: []publishReceipt{{RequestID: "req-failed"}},
	})
	if got := strings.Join(placementTestTitles(t, application, "mix"), ","); got != "A,C" {
		t.Fatalf("failed publish changed playlist: %s", got)
	}
	if pending, err := application.loadPlaylistPlacements(); err != nil || len(pending) != 1 || pending[0].Position != 1 {
		t.Fatalf("ledger lost after failed attempt: %+v err=%v", pending, err)
	}
	// 后续下载成功并产生发布回执后，按原始位置回填。
	application.bindPlaylistPlacementRequest(
		workflow.Job{ID: "trk-retry", RootID: "trk-retry"}, SearchPlan{RootJobID: "trk-retry"},
		placementTestTrack("B"), "req-success")
	application.applyPlaylistPlacementsForPublish(context.Background(), publishPayload{
		RootID: "trk-retry", Receipts: []publishReceipt{{RequestID: "req-success"}},
	})
	if got := strings.Join(placementTestTitles(t, application, "mix"), ","); got != "A,B,C" {
		t.Fatalf("order after retry success = %s", got)
	}
	if remaining, err := application.loadPlaylistPlacements(); err != nil || len(remaining) != 0 {
		t.Fatalf("ledger not cleared after success: %+v err=%v", remaining, err)
	}
}

func TestPlaylistPlacementFollowupRetryKeepsOriginalPositionBinding(t *testing.T) {
	application := newApp(t)
	placementTestPlaylist(t, application, "mix", "Mix", "A", "C", "D")
	incoming := application.workPath("incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		t.Fatal(err)
	}
	allRows := []playlistTrack{
		placementTestTrack("A"), placementTestTrack("B"), placementTestTrack("C"), placementTestTrack("D"),
	}
	if err := os.WriteFile(filepath.Join(incoming, playlistFileName("pl-mix-abc123")), encodeM3U("Mix", allRows), 0o600); err != nil {
		t.Fatal(err)
	}
	application.recordPlaylistPlacementForManifest("pl-mix-abc123", allRows, 1, placementTestTrack("B"), "trk-first")
	// 第一轮没取到音频，下一轮用新的任务根重试；位置绑定必须保持原值。
	retryJob := workflow.Job{ID: "trk-second-child", RootID: "trk-second", BatchID: "pl-mix-abc123"}
	retryPlan := SearchPlan{RootJobID: "trk-second", PlaylistTrack: "B", ExpectedArtist: "Artist", ExpectedTitle: "Album"}
	application.ensurePlaylistPlacementForTrack(retryJob, retryPlan, placementTestTrack("B"))
	pending, err := application.loadPlaylistPlacements()
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	if pending[0].Position != 1 || !playlistPlacementHas(pending[0].JobIDs, "trk-first") || !playlistPlacementHas(pending[0].JobIDs, "trk-second") {
		t.Fatalf("position binding changed on retry: %+v", pending[0])
	}
	application.bindPlaylistPlacementRequest(retryJob, retryPlan, placementTestTrack("B"), "req-second")
	application.applyPlaylistPlacementsForPublish(context.Background(), publishPayload{
		RootID: "trk-second", Receipts: []publishReceipt{{RequestID: "req-second"}},
	})
	if got := strings.Join(placementTestTitles(t, application, "mix"), ","); got != "A,B,C,D" {
		t.Fatalf("order after retry = %s", got)
	}
}

func TestPlaylistPlacementResolvesSubscriptionPlaylistAndRepairsDroppedRow(t *testing.T) {
	application := newApp(t)
	placementTestPlaylist(t, application, "netease-590536461", "Mix", "A", "B", "C")
	job := workflow.Job{ID: "sub-netease-590536461-abc123def456", RootID: "sub-netease-590536461-abc123def456", BatchID: "sub-netease-590536461-abc123def456"}
	plan := SearchPlan{RootJobID: job.RootID, PlaylistTrack: "B", ExpectedArtist: "Artist", ExpectedTitle: "Album"}
	application.ensurePlaylistPlacementForTrack(job, plan, placementTestTrack("B"))
	pending, err := application.loadPlaylistPlacements()
	if err != nil || len(pending) != 1 || pending[0].PlaylistID != "netease-590536461" || pending[0].Position != 1 {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	// 远端截断刷新把尚未入库的行从本地 M3U 中丢掉，入库完成后必须按账本插回中间位置。
	placementTestPlaylist(t, application, "netease-590536461", "Mix", "A", "C")
	application.bindPlaylistPlacementRequest(job, plan, placementTestTrack("B"), "req-sub")
	application.applyPlaylistPlacementsForPublish(context.Background(), publishPayload{
		RootID: job.RootID, Receipts: []publishReceipt{{RequestID: "req-sub"}},
	})
	if got := strings.Join(placementTestTitles(t, application, "netease-590536461"), ","); got != "A,B,C" {
		t.Fatalf("order after subscription repair = %s", got)
	}
}

func playlistPlacementHas(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestShouldSkipMusicServerPlaylistSync(t *testing.T) {
	cases := []struct {
		label         string
		playlistID    string
		playlistJobID string
		name          string
		wantSkip      bool
	}{
		{
			label:         "apple music charts job",
			playlistJobID: "sub-applemusic-charts-81c3c454f053-r-edbf4fedf7e1",
			name:          "Born Sinner (Deluxe Version)",
			wantSkip:      true,
		},
		{
			label:      "apple music charts subscription id",
			playlistID: "applemusic-charts-us-weekly",
			name:       "Apple Music US Top Albums",
			wantSkip:   true,
		},
		{
			label:      "apple-music chart top 50 slug",
			playlistID: "apple-music-top-50-applemus-bb726f5b",
			name:       "Apple Music 美区 排行榜 Top 50 [applemus-bb726f5b]",
			wantSkip:   true,
		},
		{
			label:      "netease hot missing fill name",
			playlistID: "netease-3778678-missing",
			name:       "网易云热歌榜缺失补单 2027-01-02 [netease-3778678]",
			wantSkip:   true,
		},
		{
			label:      "date prefixed netease batch",
			playlistID: "2027-01-02-8-netease-3778678",
			name:       "2027-01-02-8-netease-3778678",
			wantSkip:   true,
		},
		{
			label:      "date prefixed apple batch",
			playlistID: "2027-01-02-apple-top-50",
			name:       "Top 50",
			wantSkip:   true,
		},
		{
			label:         "tg-pl internal batch",
			playlistJobID: "tg-pl-20270102-abc123",
			name:          "Disc 1",
			wantSkip:      true,
		},
		{
			label:         "fix batch",
			playlistJobID: "fix-wrong-version-01",
			name:          "Juliet",
			wantSkip:      true,
		},
		{
			label:         "track request job",
			playlistJobID: "trjob-0123456789abcdef",
			name:          "Single Track",
			wantSkip:      true,
		},
		{
			label:         "track request batch",
			playlistJobID: "trbatch-0123456789abcdef",
			name:          "Track Batch",
			wantSkip:      true,
		},
		{
			label:         "real user netease playlist",
			playlistID:    "netease-590536461",
			playlistJobID: "sub-netease-590536461-abcdef012345",
			name:          "我的网易云歌单",
			wantSkip:      false,
		},
		{
			label:         "real user applemusic playlist",
			playlistID:    "applemusic-pl-u-6mo41d3s8x7",
			playlistJobID: "sub-applemusic-pl-u-6mo41d3s8x7-abcdef012345",
			name:          "Apple Favorites",
			wantSkip:      false,
		},
		{
			label:      "real user qq playlist",
			playlistID: "qq-123456789",
			name:       "QQ 收藏",
			wantSkip:   false,
		},
		{
			label:      "real user spotify playlist",
			playlistID: "spotify-37i9dqzf1dxcbwigoybm5m",
			name:       "Today's Top Hits",
			wantSkip:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			if got := shouldSkipMusicServerPlaylistSync(tc.playlistID, tc.playlistJobID, tc.name); got != tc.wantSkip {
				t.Fatalf("shouldSkipMusicServerPlaylistSync(%q, %q, %q) = %v, want %v", tc.playlistID, tc.playlistJobID, tc.name, got, tc.wantSkip)
			}
		})
	}
}

func TestSyncPlaylistToMusicServersSkipsInternalBatchesAndSyncsUserPlaylists(t *testing.T) {
	if os.Getenv("MUSICOPS_VAULT_KEY_FILE") == "" {
		t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	}
	application := newApp(t)
	var navCalls, navCreated, plexCalls, plexCreated atomic.Int32

	navServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		navCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/getPlaylists":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","playlists":{"playlist":[]}}}`))
		case "/rest/search3":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"s1","title":"Song A","artist":"Artist A","album":"Album A"}]}}}`))
		case "/rest/createPlaylist":
			navCreated.Add(1)
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","playlist":{"id":"pl1","name":"ok"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer navServer.Close()

	plexServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plexCalls.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/identity":
			_, _ = w.Write([]byte(`<MediaContainer machineIdentifier="machine-1"/>`))
		case r.Method == http.MethodGet && r.URL.Path == "/library/search":
			_, _ = w.Write([]byte(`<MediaContainer size="1"><Track ratingKey="101" title="Song A" grandparentTitle="Artist A" parentTitle="Album A"/></MediaContainer>`))
		case r.Method == http.MethodGet && r.URL.Path == "/playlists":
			_, _ = w.Write([]byte(`<MediaContainer size="0" machineIdentifier="machine-1"></MediaContainer>`))
		case r.Method == http.MethodPost && r.URL.Path == "/playlists":
			plexCreated.Add(1)
			_, _ = w.Write([]byte(`<MediaContainer size="1"><Playlist ratingKey="p1" title="ok"/></MediaContainer>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer plexServer.Close()

	_, navHost, err := cleanURL(navServer.URL, false)
	if err != nil {
		t.Fatal(err)
	}
	_, plexHost, err := cleanURL(plexServer.URL, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.vault.Set(vaultUserRef("navidrome", navHost), "nav-secret", navHost); err != nil {
		t.Fatal(err)
	}
	if _, err := application.vault.Set(vaultUserRef("plex", plexHost), "plex-token", plexHost); err != nil {
		t.Fatal(err)
	}
	if _, err := application.saveServerSettings(serverSettings{
		Navidrome: navidromeSettings{Enabled: true, URL: navServer.URL, Username: "admin"},
		Plex:      plexSettings{Enabled: true, URL: plexServer.URL},
	}); err != nil {
		t.Fatal(err)
	}

	rows := []playlistTrack{{Artist: "Artist A", Album: "Album A", Title: "Song A", Duration: "180"}}
	skippedCases := []struct {
		playlistID    string
		playlistJobID string
		name          string
	}{
		{"", "sub-applemusic-charts-81c3c454f053-r-edbf4fedf7e1", "Born Sinner (Deluxe Version)"},
		{"apple-music-top-50-applemus-bb726f5b", "", "Apple Music 美区 排行榜 Top 50 [applemus-bb726f5b]"},
		{"netease-3778678-missing", "", "网易云热歌榜缺失补单 2027-01-02 [netease-3778678]"},
		{"", "tg-pl-20270102-1", "Disc 1"},
		{"2027-01-02-8-netease-3778678", "", "2027-01-02-8-netease-3778678"},
	}
	for _, tc := range skippedCases {
		application.syncPlaylistToMusicServers(context.Background(), tc.playlistID, tc.playlistJobID, tc.name, rows)
	}
	if navCalls.Load() != 0 || plexCalls.Load() != 0 {
		t.Fatalf("internal batches must not trigger music server sync, got nav=%d plex=%d", navCalls.Load(), plexCalls.Load())
	}

	userCases := []struct {
		playlistID    string
		playlistJobID string
		name          string
	}{
		{"netease-590536461", "", "我的网易云歌单"},
		{"applemusic-pl-u-6mo41d3s8x7", "", "Apple Favorites"},
	}
	for _, tc := range userCases {
		navBefore, plexBefore := navCreated.Load(), plexCreated.Load()
		application.syncPlaylistToMusicServers(context.Background(), tc.playlistID, tc.playlistJobID, tc.name, rows)
		if navCreated.Load() != navBefore+1 || plexCreated.Load() != plexBefore+1 {
			t.Fatalf("real user playlist %q did not create playlist on Navidrome/Plex (navCreated=%d->%d plexCreated=%d->%d)",
				tc.playlistID, navBefore, navCreated.Load(), plexBefore, plexCreated.Load())
		}
	}
}
