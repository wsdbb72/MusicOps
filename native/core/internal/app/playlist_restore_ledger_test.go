package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
