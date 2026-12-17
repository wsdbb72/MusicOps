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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

// seedCorruptAlbumSlot 写入一个无法解析的专辑槽，使 RemoveIndexed 返回错误。
func seedCorruptAlbumSlot(t *testing.T, application *App, path string) {
	t.Helper()
	key := []byte(fmt.Sprintf("library/album-audio/%s/%d",
		libraryRootID(filepath.Dir(path)), trackNumberFromName(filepath.Base(path))))
	ok, err := application.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: key, Absent: true}},
		[]dataengine.Mutation{{Key: key, Value: []byte("{corrupt")}},
	)
	if err != nil || !ok {
		t.Fatalf("seed corrupt album slot ok=%v err=%v", ok, err)
	}
}

// P1-4：旧索引清理失败时绝不能删除新 FLAC；旧文件仍在时返回错误让调用方安全回滚，
// 旧文件已不存在时只告警并返回成功（新文件是唯一副本）。
func TestRemoveSupersededLibrarySourcePreservesNewFLACOnIndexFailure(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	folder := filepath.Join(library, "Artist", "Album")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(folder, "01 Song.mp3")
	newPath := filepath.Join(folder, "01 Song.flac")
	if err := os.WriteFile(oldPath, []byte("ID3 lossy source"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	seedCorruptAlbumSlot(t, application, oldPath)

	// 旧文件仍在：索引清理失败应返回错误，且两份文件都保留，不会数据丢失。
	if err := application.removeSupersededLibrarySource(oldPath, newPath); err == nil {
		t.Fatal("index cleanup failure should return an error while old file still exists")
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("old lossy file was removed despite index failure: %v", err)
	}
	if info, err := os.Stat(newPath); err != nil || info.Size() == 0 {
		t.Fatalf("new FLAC was lost when index cleanup failed: %v", err)
	}

	// 旧文件已不存在：索引清理失败不得返回错误（否则调用方会回滚唯一的 FLAC）。
	if err := os.Remove(oldPath); err != nil {
		t.Fatal(err)
	}
	if err := application.removeSupersededLibrarySource(oldPath, newPath); err != nil {
		t.Fatalf("missing old file with index cleanup failure must succeed: %v", err)
	}
	if info, err := os.Stat(newPath); err != nil || info.Size() == 0 {
		t.Fatalf("new FLAC was lost after old file had already been removed: %v", err)
	}
}

// P1-4：PathFor 失败（placed==""）时仍按 release 记录清理已发布文件、歌词与记录，
// 避免留下孤儿文件。
func TestRollbackPublishedStreamReleaseCleansOrphanWhenPathMissing(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	staging := application.workPath("incoming")
	if err := os.MkdirAll(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	writeToneWAV(t, filepath.Join(staging, "song.wav"), 440)
	base := "netease-stream-orphan.flac"
	stagedName := "scraped-" + base
	// removePublishedStreamStaging 只清理符合流媒体命名规则的 staging 文件。
	for _, name := range []string{base, stagedName} {
		if err := os.WriteFile(filepath.Join(staging, name), []byte("staging"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := audiorelease.Release(context.Background(), application.engine, audiorelease.Request{
		RequestID: "stream-orphan", RootID: "stream-job-orphan", Track: 1, Artist: "Artist", Album: "Album", Title: "Song",
		SourceName: "song.wav", Incoming: staging, Library: library,
	})
	if err != nil || !result.Created {
		t.Fatalf("release failed: %+v err=%v", result, err)
	}
	placed, found, err := audiorelease.PathFor(application.engine, "stream-orphan")
	if err != nil || !found {
		t.Fatalf("path lookup failed: found=%v err=%v", found, err)
	}
	if err := writeLyricsSidecar(placed, "[00:01.00]lyrics"); err != nil {
		t.Fatal(err)
	}
	application.rollbackPublishedStreamRelease("stream-orphan", "stream-job-orphan", 1, result, "", true, staging, filepath.Join(staging, base), stagedName)
	if _, err := os.Stat(placed); !os.IsNotExist(err) {
		t.Fatalf("orphan published file was not removed: %v", err)
	}
	if _, err := os.Stat(lyricsSidecarPath(placed)); !os.IsNotExist(err) {
		t.Fatalf("orphan lyrics sidecar was not removed: %v", err)
	}
	if _, found, _ := audiorelease.PathFor(application.engine, "stream-orphan"); found {
		t.Fatal("orphan release record was not removed")
	}
	if entries, err := audiorelease.List(application.engine); err != nil || len(entries) != 0 {
		t.Fatalf("release records left behind: %+v err=%v", entries, err)
	}
	for _, name := range []string{base, stagedName} {
		if _, err := os.Stat(filepath.Join(staging, name)); !os.IsNotExist(err) {
			t.Fatalf("staging file %s was not cleaned: %v", name, err)
		}
	}
}

// P1-4：下载回滚在回执 Path 为空（PathFor 失败）时也清理发布记录与自建文件。
func TestRollbackPublishReceiptsCleansOrphanWhenPathMissing(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	incoming := t.TempDir()
	writeToneWAV(t, filepath.Join(incoming, "song.wav"), 440)
	result, err := audiorelease.Release(context.Background(), application.engine, audiorelease.Request{
		RequestID: "dl-orphan", RootID: "dl-job-orphan", Track: 1, Artist: "Artist", Album: "Album", Title: "Song",
		SourceName: "song.wav", Incoming: incoming, Library: library,
	})
	if err != nil || !result.Created {
		t.Fatalf("release failed: %+v err=%v", result, err)
	}
	placed, found, err := audiorelease.PathFor(application.engine, "dl-orphan")
	if err != nil || !found {
		t.Fatalf("path lookup failed: found=%v err=%v", found, err)
	}
	if err := writeLyricsSidecar(placed, "[00:01.00]lyrics"); err != nil {
		t.Fatal(err)
	}
	receipts := []publishReceipt{{TrackID: "1", RequestID: "dl-orphan", SHA256: result.SHA256}}
	owned := []rollbackOwnership{{createdAudio: true, wroteLyrics: true}}
	rollbackPublishReceipts(application.engine, "dl-job-orphan", receipts, owned)
	if _, err := os.Stat(placed); !os.IsNotExist(err) {
		t.Fatalf("orphan download file was not removed: %v", err)
	}
	if _, err := os.Stat(lyricsSidecarPath(placed)); !os.IsNotExist(err) {
		t.Fatalf("orphan download lyrics were not removed: %v", err)
	}
	if _, found, _ := audiorelease.PathFor(application.engine, "dl-orphan"); found {
		t.Fatal("orphan download release record was not removed")
	}
}

// P2-6：并发更新 AI 设置的不同字段都必须保留（不能整文档互相覆盖）。
func TestUpdateAISettingsConcurrentFieldsPreserved(t *testing.T) {
	application := newApp(t)
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, err := application.updateAISettings(func(settings *aiSettings) error {
			settings.Model = "concurrent-model"
			return nil
		})
		errs <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		_, err := application.updateAISettings(func(settings *aiSettings) error {
			settings.Temperature = 0.7
			return nil
		})
		errs <- err
	}()
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent AI settings update failed: %v", err)
		}
	}
	saved, err := application.loadAISettings()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Model != "concurrent-model" || saved.Temperature != 0.7 {
		t.Fatalf("concurrent AI settings lost an update: %+v", saved)
	}
}

// P2-6：并发更新不同站点的 Cookie 状态必须全部保留。
func TestUpdateCookieSettingsConcurrentSitesMerged(t *testing.T) {
	application := newApp(t)
	sites := []string{"site-a", "site-b", "site-c", "site-d"}
	start := make(chan struct{})
	errs := make(chan error, len(sites))
	var wg sync.WaitGroup
	for i, site := range sites {
		wg.Add(1)
		go func(index int, name string) {
			defer wg.Done()
			<-start
			_, err := application.updateCookieSiteState(name, cookieSiteState{Saved: true, Revision: index + 1, UpdatedNS: int64(index + 1)})
			errs <- err
		}(i, site)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent cookie update failed: %v", err)
		}
	}
	saved, err := application.loadCookieSettings()
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range sites {
		if _, ok := saved.Sites[site]; !ok {
			t.Fatalf("concurrent cookie site %q lost: %+v", site, saved.Sites)
		}
	}
}

// P2-6：扫描缓存并发保存时增量合并，不丢失其他协程写入的条目。
func TestSaveLibraryAutomationScanCacheConcurrentMergesEntries(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	keys := []string{"a.flac", "b.flac", "c.flac", "d.flac"}
	start := make(chan struct{})
	errs := make(chan error, len(keys))
	var wg sync.WaitGroup
	for _, key := range keys {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			<-start
			errs <- application.saveLibraryAutomationScanCache(libraryAutomationScanDocument{
				Version: libraryAutomationScanVersion, Root: root,
				Files: map[string]cachedLibraryScan{name: {Title: name}},
			})
		}(key)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent scan cache save failed: %v", err)
		}
	}
	loaded := application.loadLibraryAutomationScanCache(root)
	for _, key := range keys {
		if _, ok := loaded.Files[key]; !ok {
			t.Fatalf("concurrent scan cache entry %q lost: %+v", key, loaded.Files)
		}
	}
	// 增量保存只合并本轮条目，不得清除已有条目。
	if err := application.saveLibraryAutomationScanCache(libraryAutomationScanDocument{
		Version: libraryAutomationScanVersion, Root: root,
		Files: map[string]cachedLibraryScan{"e.flac": {Title: "e"}},
	}); err != nil {
		t.Fatal(err)
	}
	loaded = application.loadLibraryAutomationScanCache(root)
	for _, key := range append(keys, "e.flac") {
		if _, ok := loaded.Files[key]; !ok {
			t.Fatalf("incremental scan cache save lost %q: %+v", key, loaded.Files)
		}
	}
}

// P2-6：重复缓存并发保存时同样合并不丢条目。
func TestSaveLibraryDuplicateCacheConcurrentMergesEntries(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	keys := []string{"a.flac", "b.flac", "c.flac", "d.flac"}
	start := make(chan struct{})
	errs := make(chan error, len(keys))
	var wg sync.WaitGroup
	for _, key := range keys {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			<-start
			errs <- application.saveLibraryDuplicateCache(libraryAutomationScanDocument{
				Root:  root,
				Files: map[string]cachedLibraryScan{name: {Title: name}},
			})
		}(key)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent duplicate cache save failed: %v", err)
		}
	}
	loaded := application.loadLibraryDuplicateCache(root)
	for _, key := range keys {
		if _, ok := loaded.Files[key]; !ok {
			t.Fatalf("concurrent duplicate cache entry %q lost: %+v", key, loaded.Files)
		}
	}
}

// P2-10：多 chunk 歌词翻译共享 2×timeout 的总 deadline，时间到后停止后续 chunk。
func TestTranslateLyricsForScrapeHonorsOverallDeadline(t *testing.T) {
	var calls atomic.Int32
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// 必须读完请求体，net/http 才会在客户端取消时及时关闭 r.Context()，
		// 否则测试结束 httptest.Server.Close 会等待卡住的 handler。
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	settings, err := application.loadAISettings()
	if err != nil {
		t.Fatal(err)
	}
	post(t, application, "/v1/settings/ai", map[string]any{
		"enabled": true, "base_url": settings.BaseURL, "model": settings.Model,
		"timeout": 1, "max_output_tokens": settings.MaxOutputTokens, "temperature": settings.Temperature,
	})
	var lines []string
	for i := 0; i < 60; i++ {
		lines = append(lines, fmt.Sprintf("[00:%02d.00]Foreign line number %d", i%60, i))
	}
	started := time.Now()
	got := application.translateLyricsForScrape(context.Background(), strings.Join(lines, "\n"), "Artist", "Album", "Song")
	elapsed := time.Since(started)
	if elapsed > 3500*time.Millisecond {
		t.Fatalf("lyrics translation exceeded overall deadline: elapsed=%s calls=%d", elapsed, calls.Load())
	}
	if calls.Load() > 2 {
		t.Fatalf("lyrics translation kept calling after deadline: calls=%d", calls.Load())
	}
	if got != strings.Join(lines, "\n") {
		t.Fatalf("failed translation should leave original lyrics unchanged, got %d bytes", len(got))
	}
}

// P3-14：旧版大写订阅 ID（例如 youtube-PL...）规范化后可读旧文件、可写入并迁移订阅记录。
func TestLegacyUppercaseSubscriptionIDNormalizedAndRecoverable(t *testing.T) {
	application := newApp(t)
	tracks := []playlistTrack{
		{Artist: "甲", Album: "专", Title: "一", Duration: "200"},
		{Artist: "乙", Album: "专", Title: "二", Duration: "180"},
	}
	// 直接写入保存时应落到规范化小写文件。
	if err := application.writeSavedPlaylist("youtube-PLABC123", "旧歌单", tracks); err != nil {
		t.Fatalf("writeSavedPlaylist rejected legacy uppercase id: %v", err)
	}
	if _, err := os.Stat(filepath.Join(application.savedPlaylistsDir(), "youtube-plabc123.m3u")); err != nil {
		t.Fatalf("normalized playlist file missing: %v", err)
	}
	// 旧版已存在的大写文件仍可读取（兼容回退）。
	legacyPath := filepath.Join(application.savedPlaylistsDir(), "youtube-PLABCDEF.m3u")
	if err := os.WriteFile(legacyPath, encodeM3U("旧版本地", tracks), 0o644); err != nil {
		t.Fatal(err)
	}
	loadedTracks, name, err := application.readSavedPlaylist("youtube-PLABCDEF")
	if err != nil || name != "旧版本地" || len(loadedTracks) != 2 {
		t.Fatalf("legacy uppercase saved playlist not readable: name=%q tracks=%d err=%v", name, len(loadedTracks), err)
	}

	// 模拟旧订阅记录 + 远端刷新：runSubscriptionCheck 使用规范化 ID 保存歌单并迁移订阅记录。
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/playlist/detail", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "playlist": map[string]any{
			"id": 562, "name": "旧订阅", "trackCount": 2,
			"trackIds": []map[string]any{{"id": 1}, {"id": 2}},
		}})
	})
	mux.HandleFunc("/api/v3/song/detail", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": []map[string]any{
			{"id": 1, "name": "一", "ar": []map[string]any{{"name": "甲"}}, "al": map[string]any{"id": 10, "name": "专"}, "dt": 1000},
			{"id": 2, "name": "二", "ar": []map[string]any{{"name": "乙"}}, "al": map[string]any{"id": 10, "name": "专"}, "dt": 1000},
		}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	application.playlistBases = map[string]string{"netease": server.URL}
	rows := []playlistSubscription{{
		PlaylistID: "Netease-562", Name: "旧订阅", IntervalHours: 24, Platform: "netease", RemoteID: "562",
	}}
	encodedRows, _ := json.Marshal(rows)
	if err := os.WriteFile(application.subscriptionPath(), encodedRows, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := application.runSubscriptionCheck("Netease-562", true)
	if err != nil || result["ok"] != true {
		t.Fatalf("legacy subscription check failed: result=%v err=%v", result, err)
	}
	if _, err := os.Stat(filepath.Join(application.savedPlaylistsDir(), "netease-562.m3u")); err != nil {
		t.Fatalf("legacy subscription refresh did not save normalized playlist: %v", err)
	}
	raw, err := os.ReadFile(application.subscriptionPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Netease-562") || !strings.Contains(string(raw), `"netease-562"`) {
		t.Fatalf("subscription record was not migrated to normalized id: %s", raw)
	}
}
