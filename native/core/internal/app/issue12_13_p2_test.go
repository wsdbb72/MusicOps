package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestSaveLibraryOnlyLibraryDirStillChecksWorkDirOverlap(t *testing.T) {
	application := newApp(t)
	library := filepath.Join(t.TempDir(), "library")
	work := filepath.Join(t.TempDir(), "work")
	if rec := postCode(t, application, "/v1/settings/library", map[string]any{"library_dir": library, "work_dir": work}); rec.Code != http.StatusOK {
		t.Fatalf("initial save failed: %d %s", rec.Code, rec.Body.String())
	}
	// 只提交 library_dir 且落在已保存的 work_dir 内部，必须被重叠校验拦下。
	rec := postCode(t, application, "/v1/settings/library", map[string]any{"library_dir": filepath.Join(work, "music")})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for overlapping library_dir, got %d %s", rec.Code, rec.Body.String())
	}
	if application.workDir() != work || application.libraryDir() != library {
		t.Fatalf("unexpected settings after rejected save: lib=%q work=%q", application.libraryDir(), application.workDir())
	}
}

func TestGuardsFailClosedWhenDocumentCorrupted(t *testing.T) {
	application := newApp(t)
	if _, err := application.engine.CompareAndSwap(nil, []dataengine.Mutation{{
		Key:   guardsKey,
		Value: []byte("{corrupt-json"),
	}}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(application.libraryDir(), "Artist", "Album")
	updates := map[string][]string{"TITLE": {"New"}, "ARTIST": {"New"}}
	remaining, locked := application.applyFieldLocks(dir, updates)
	if len(remaining) != 0 || len(locked) != 2 {
		t.Fatalf("expected fail-closed lock on corrupt guards, remaining=%v locked=%v", remaining, locked)
	}
	if !application.albumSuppressed(dir) {
		t.Fatal("expected albumSuppressed=true when guards cannot be read")
	}
}

func TestLocalWorkflowIdentityFromPathInRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "MyMusicRoot")

	// 标准两层结构中含 " - " 的专辑名不得被误拆。
	p1 := filepath.Join(root, "周杰伦", "十一月的萧邦 - 珍藏版", "01 夜曲.flac")
	artist, album, title, ok := localWorkflowIdentityFromPathInRoot(root, p1)
	if !ok || artist != "周杰伦" || album != "十一月的萧邦 - 珍藏版" || title != "夜曲" {
		t.Fatalf("nested hyphen album misparsed: (%q, %q, %q, %v)", artist, album, title, ok)
	}

	// 单层目录不含 " - " 时不得把库根当艺人。
	p2 := filepath.Join(root, "AlbumOnly", "01 Song.flac")
	if artist, album, title, ok := localWorkflowIdentityFromPathInRoot(root, p2); ok {
		t.Fatalf("expected false when library root would be used as artist, got (%q, %q, %q)", artist, album, title)
	}

	// 直接散落在库根下的文件也不得把库根当艺人。
	p3 := filepath.Join(root, "01 Loose.flac")
	if artist, album, title, ok := localWorkflowIdentityFromPathInRoot(root, p3); ok {
		t.Fatalf("expected false for loose file in library root, got (%q, %q, %q)", artist, album, title)
	}
}

func TestCheckpointCorruptJSONSelfHeals(t *testing.T) {
	application := newApp(t)
	if _, err := application.engine.CompareAndSwap(nil, []dataengine.Mutation{{
		Key:   libraryAutomationCheckpointKey,
		Value: []byte("{broken"),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := application.recordLibraryAutomationFinished(nil); err != nil {
		t.Fatalf("expected corrupt checkpoint to self-heal, got err=%v", err)
	}
	cp, err := application.loadLibraryAutomationCheckpoint()
	if err != nil || cp.LastStatus != "success" {
		t.Fatalf("unexpected healed checkpoint: %+v err=%v", cp, err)
	}
}

func TestAutomationSnapshotClonesErrorsAndReleaseAttempt(t *testing.T) {
	state := &libraryAutomationState{}
	now := time.Now()
	if !state.claimAttempt("catalog|/a.flac", now) {
		t.Fatal("first claim should succeed")
	}
	if state.claimAttempt("catalog|/a.flac", now.Add(time.Minute)) {
		t.Fatal("second claim within 24h should be blocked")
	}
	state.releaseAttempt("catalog|/a.flac")
	if !state.claimAttempt("catalog|/a.flac", now.Add(time.Minute)) {
		t.Fatal("claim after release should succeed")
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			state.addError(fmt.Errorf("err-%d", i))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			_, rep := state.snapshot()
			_, _ = json.Marshal(rep)
		}
	}()
	wg.Wait()
}

func TestAutomationTrackIdentityRespectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, _, err := automationTrackIdentity(ctx, "", filepath.Join(t.TempDir(), "x.mp3")); err == nil {
		t.Fatal("expected error for canceled context")
	}
}

func TestEncodeParseM3URoundTripWithoutArtistWithHyphenTitle(t *testing.T) {
	in := []playlistTrack{
		{Artist: "", Title: "Part 1 - Overture", Album: "Symphony", Duration: "240"},
		{Artist: "A - B", Title: "Normal Title", Album: "Album", Duration: "180"},
		{Artist: "Artist", Title: "Simple", Album: "Album", Duration: "120"},
	}
	encoded := encodeM3U("RoundTrip", in)
	out, name, err := parseM3U(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if name != "RoundTrip" || len(out) != len(in) {
		t.Fatalf("name=%q len=%d", name, len(out))
	}
	for i := range in {
		if out[i].Artist != in[i].Artist || out[i].Title != in[i].Title || out[i].Album != in[i].Album {
			t.Fatalf("track %d mismatch: got %+v want %+v", i, out[i], in[i])
		}
	}
}

func TestPlaylistPresenceAndMetadataCachesSkipCanceledAndIsolateModes(t *testing.T) {
	pCache := newPlaylistPresenceCache()
	calls := 0
	// 取消时的结果不得写入共享缓存。
	got := pCache.verify("req-1", func() (playlistPresenceResult, bool) {
		calls++
		return playlistPresenceResult{unchanged: false}, false
	})
	if got {
		t.Fatal("expected false on canceled compute")
	}
	got = pCache.verify("req-1", func() (playlistPresenceResult, bool) {
		calls++
		return playlistPresenceResult{unchanged: true}, true
	})
	if !got || calls != 2 {
		t.Fatalf("expected second call to recompute and return true, got=%v calls=%d", got, calls)
	}

	mCache := newPlaylistMetadataCache()
	key := [2]string{"artist", "album"}
	// 取消时的 Unknown 不得污染缓存。
	st := mCache.albumStateFor(false, key, func() (playlistAlbumState, bool) {
		return playlistAlbumUnknown, false
	})
	if st != playlistAlbumUnknown {
		t.Fatalf("got %v", st)
	}
	// 快照模式写入 Unknown，校验模式不得复用快照模式的结论。
	stSnap := mCache.albumStateFor(true, key, func() (playlistAlbumState, bool) {
		return playlistAlbumUnknown, true
	})
	stVerify := mCache.albumStateFor(false, key, func() (playlistAlbumState, bool) {
		return playlistAlbumComplete, true
	})
	if stSnap != playlistAlbumUnknown || stVerify != playlistAlbumComplete {
		t.Fatalf("mode isolation failed: snap=%v verify=%v", stSnap, stVerify)
	}
}

func TestPlaylistAuditCachePerJobPackedRoundTrip(t *testing.T) {
	application := newApp(t)
	root := application.libraryDir()
	states := []playlistAuditRowState{
		{Present: true, AlbumPresent: true},
		{Present: false, AlbumPresent: true, AlbumIncomplete: true, AlbumCompletionNeeded: true},
		{Present: true, AlbumPresent: true, AlbumCompletionUnknown: true},
	}
	entry := playlistAuditCacheEntry{
		PlaylistDigest:   "digest-1",
		LibrarySignature: "sig-1",
		States:           states,
		Summary:          playlistAuditSummary{Total: 3, Present: 2, Missing: 1},
		CheckedNS:        application.now().UnixNano(),
	}
	if err := application.savePlaylistAuditCacheEntry(root, "job-packed", entry); err != nil {
		t.Fatal(err)
	}
	loaded, ok := application.loadPlaylistAuditCacheEntry(root, "job-packed")
	if !ok || len(loaded.States) != len(states) {
		t.Fatalf("load failed: ok=%v len=%d", ok, len(loaded.States))
	}
	for i := range states {
		if loaded.States[i] != states[i] {
			t.Fatalf("state %d mismatch: got %+v want %+v", i, loaded.States[i], states[i])
		}
	}
}

func TestYouTubePlaylistPaginationFollowsPageToken(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/youtube/v3/playlistItems", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("pageToken") {
		case "":
			_, _ = io.WriteString(w, `{"nextPageToken":"tok-2","pageInfo":{"totalResults":2},"items":[{"snippet":{"title":"Song 1","videoOwnerChannelTitle":"Artist 1"}}]}`)
		case "tok-2":
			_, _ = io.WriteString(w, `{"pageInfo":{"totalResults":2},"items":[{"snippet":{"title":"Song 2","videoOwnerChannelTitle":"Artist 2"}}]}`)
		default:
			http.Error(w, "bad token", http.StatusBadRequest)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	application := newApp(t)
	spec := remotePlatforms["youtube"]
	remote, err := application.fetchPaged(context.Background(), spec, "youtube", server.URL, "PLtest123456", "", "Bearer tok")
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.Tracks) != 2 || remote.Truncated {
		t.Fatalf("expected 2 non-truncated tracks, got len=%d truncated=%v", len(remote.Tracks), remote.Truncated)
	}
}

func TestMissingNeteaseTrackIDsSkipsOnlyPresentIDs(t *testing.T) {
	ids := []int{10, 20, 30, 40}
	// 空 tracks 时返回全部 ids。
	if got := missingNeteaseTrackIDs(ids, nil, nil); len(got) != 4 {
		t.Fatalf("empty tracks should return all ids, got %v", got)
	}
	// 第 2 条（id=20）在 rawTracks 里无名被跳过，只解析出 10 和 30，仍应补拉 40 而不重复拉 30。
	raw := []any{
		map[string]any{"id": float64(10), "name": "A"},
		map[string]any{"id": float64(20), "name": ""},
		map[string]any{"id": float64(30), "name": "C"},
	}
	parsed := []playlistTrack{{NeteaseSongID: 10, Title: "A"}, {NeteaseSongID: 30, Title: "C"}}
	got := missingNeteaseTrackIDs(ids, raw, parsed)
	if len(got) != 1 || got[0] != 40 {
		t.Fatalf("expected missing=[40], got %v", got)
	}
}

func TestUpsertStoredSubscriptionCreatesAndUpdates(t *testing.T) {
	application := newApp(t)
	sub := playlistSubscription{
		PlaylistID:    "mb-artist-123",
		Name:          "歌手：测试",
		Platform:      "musicbrainz",
		RemoteID:      "123",
		IntervalHours: 24,
	}
	if err := application.upsertStoredSubscription(sub); err != nil {
		t.Fatalf("create failed: %v", err)
	}
	sub.IntervalHours = 12
	if err := application.upsertStoredSubscription(sub); err != nil {
		t.Fatalf("update failed: %v", err)
	}
	rows, err := application.loadSubscriptions()
	if err != nil || len(rows) != 1 || rows[0].IntervalHours != 12 {
		t.Fatalf("unexpected subscriptions: %+v err=%v", rows, err)
	}
}

func TestRecoverRestoredMergeRecordsUsesOriginalLibraryDir(t *testing.T) {
	application := newApp(t)
	oldLib := filepath.Join(t.TempDir(), "old-library")
	newLib := filepath.Join(t.TempDir(), "new-library")
	if err := os.MkdirAll(filepath.Join(oldLib, "Artist", "Album"), 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := postCode(t, application, "/v1/settings/library", map[string]any{"library_dir": newLib}); rec.Code != http.StatusOK {
		t.Fatalf("switch library failed: %d %s", rec.Code, rec.Body.String())
	}
	// 验证即使当前库根已切换到 newLib，move.LibraryDir 指向 oldLib 也不会被误判为“不在音乐库内”。
	restoredPath := filepath.Join(oldLib, "Artist", "Album", "01 Song.flac")
	writeToneWAV(t, restoredPath, 440)
	_, errs := application.recoverRestoredMergeRecords([]mergeMove{{
		RequestID:  "req-old-root",
		RootID:     "root-old",
		Track:      1,
		Format:     "wav",
		Origin:     "test",
		SourceName: "test",
		LibraryDir: oldLib,
		From:       restoredPath,
	}})
	for _, msg := range errs {
		if msg == "req-old-root：恢复文件不在音乐库内" {
			t.Fatalf("should accept original LibraryDir root, got %v", errs)
		}
	}
}
