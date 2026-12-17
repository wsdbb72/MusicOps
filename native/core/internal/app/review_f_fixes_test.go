package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func readRawSetting(t *testing.T, application *App, key []byte) ([]byte, bool) {
	t.Helper()
	var raw []byte
	var found bool
	if err := application.engine.View(func(view *dataengine.View) error {
		var err error
		raw, found, err = view.Get(key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return raw, found
}

// updateJSONSetting 在 key 缺失时回调返回 nil 不得创建空值文档，否则后续 JSON 解析失败。
func TestUpdateJSONSettingSkipsEmptyAbsentAndHandlesConcurrentDelete(t *testing.T) {
	application := newApp(t)
	emptyKey := []byte("app/settings/review-f/empty")
	if err := application.updateJSONSetting(emptyKey, func(found bool, raw []byte) ([]byte, error) {
		return nil, nil
	}); err != nil {
		t.Fatalf("updateJSONSetting absent nil: %v", err)
	}
	if _, found := readRawSetting(t, application, emptyKey); found {
		t.Fatal("absent callback wrote an empty key")
	}
	var decoded map[string]any
	if found, err := application.loadJSONSetting(emptyKey, &decoded); err != nil || found {
		t.Fatalf("empty absent key became unparsable document: found=%v err=%v", found, err)
	}

	// 扫描缓存尚未写入时调用失效逻辑不得写出空值文档。
	application.invalidateLibraryAutomationScanEntries("/tmp/review-f-missing.flac")
	if _, found := readRawSetting(t, application, libraryAutomationScanKey); found {
		t.Fatal("invalidateLibraryAutomationScanEntries created an empty scan cache document")
	}
	var scanDoc libraryAutomationScanDocument
	if found, err := application.loadJSONSetting(libraryAutomationScanKey, &scanDoc); err != nil || found {
		t.Fatalf("empty scan cache doc unreadable: found=%v err=%v", found, err)
	}

	// 首次读有文档、回调期间被并发删除（CAS 失败），重试读到缺失并返回 nil，
	// 最终不得留下空值 key，后续读取仍应正常返回未找到。
	raceKey := []byte("app/settings/review-f/race")
	seed := []byte(`{"value":1}`)
	if ok, err := application.engine.CompareAndSwap(
		nil,
		[]dataengine.Mutation{{Key: raceKey, Value: seed}},
	); err != nil || !ok {
		t.Fatalf("seed race key ok=%v err=%v", ok, err)
	}
	calls := 0
	err := application.updateJSONSetting(raceKey, func(found bool, raw []byte) ([]byte, error) {
		calls++
		if calls == 1 {
			if !found {
				return nil, errors.New("expected seeded key on first read")
			}
			ok, deleteErr := application.engine.CompareAndSwap(
				[]dataengine.Condition{{Key: raceKey, Value: raw}},
				[]dataengine.Mutation{{Key: raceKey, Delete: true}},
			)
			if deleteErr != nil {
				return nil, deleteErr
			}
			if !ok {
				return nil, errors.New("failed to simulate concurrent delete")
			}
			return raw, nil
		}
		if !found {
			return nil, nil
		}
		return nil, errors.New("unexpected present key after concurrent delete")
	})
	if err != nil {
		t.Fatalf("updateJSONSetting after concurrent delete: %v", err)
	}
	if calls != 2 {
		t.Fatalf("updateJSONSetting retry calls=%d, want 2", calls)
	}
	if _, found := readRawSetting(t, application, raceKey); found {
		t.Fatal("concurrently deleted key was recreated with empty value")
	}
	var raceDecoded map[string]any
	if found, err := application.loadJSONSetting(raceKey, &raceDecoded); err != nil || found {
		t.Fatalf("concurrently deleted key became unparsable: found=%v err=%v", found, err)
	}
}

// secretGen 达到上限淘汰时必须同步清理对应活跃凭据，保证失败回滚不会跳过删除。
func TestSecretGenerationEvictionCleansSecretAndRollbackWorks(t *testing.T) {
	application := newApp(t)
	cookieGen := application.remember("failure-job", "session=old")
	dicGen := application.rememberDownload("failure-job", "dicmusic", "dic-old")
	orpheusGen := application.rememberDownload("failure-job", "orpheus", "orpheus-old")

	for i := 0; i < maxSecretGenerations+64; i++ {
		jobID := "filler-" + strconv.Itoa(i)
		_ = application.remember(jobID, "session=filler")
		_ = application.rememberDownload(jobID, "dicmusic", "dic")
	}

	application.mu.Lock()
	genSize := len(application.secretGen)
	secretSize := len(application.secrets)
	for key, value := range application.secrets {
		if value != "" && application.secretGen[key] == 0 {
			application.mu.Unlock()
			t.Fatalf("active secret %q was left without a generation record", key)
		}
	}
	var activeKey string
	var activeGen uint64
	for key, value := range application.secrets {
		if value != "" && key != "failure-job" && !strings.Contains(key, "/") {
			activeKey, activeGen = key, application.secretGen[key]
			break
		}
	}
	application.mu.Unlock()
	if genSize > maxSecretGenerations {
		t.Fatalf("secretGen grew beyond cap: %d > %d", genSize, maxSecretGenerations)
	}
	if secretSize > maxSecretGenerations {
		t.Fatalf("active secrets grew beyond cap: %d > %d", secretSize, maxSecretGenerations)
	}
	if activeKey == "" || activeGen == 0 {
		t.Fatal("expected at least one surviving active filler secret")
	}

	// 最旧的失败任务已被淘汰时，其凭据也必须同步清掉，不能残留内存。
	if got := application.secret("failure-job"); got != "" {
		t.Fatalf("evicted failure cookie leaked in memory: %q", got)
	}
	if got := application.secret("failure-job/dicmusic"); got != "" {
		t.Fatalf("evicted failure dicmusic secret leaked in memory: %q", got)
	}
	if got := application.secret("failure-job/orpheus"); got != "" {
		t.Fatalf("evicted failure orpheus secret leaked in memory: %q", got)
	}
	application.forgetSearchVersions("failure-job", cookieGen, dicGen, orpheusGen)
	if got := application.secret("failure-job"); got != "" {
		t.Fatalf("failure rollback left cookie in memory: %q", got)
	}

	// 仍活跃的凭据版本号保持有效，forgetSearchVersions 回滚必须能删除它。
	application.forgetSearchVersions(activeKey, activeGen, 0, 0)
	if got := application.secret(activeKey); got != "" {
		t.Fatalf("rollback did not clear active secret %q: %q", activeKey, got)
	}

	liveGen := application.remember("live-failure-job", "session=live")
	if liveGen == 0 {
		t.Fatal("live generation was not assigned")
	}
	application.forgetSearchVersions("live-failure-job", liveGen, 0, 0)
	if got := application.secret("live-failure-job"); got != "" {
		t.Fatalf("live rollback left cookie in memory: %q", got)
	}
}

// 旧版大写保存歌单必须能在真实 API 链路（列表、附加、订阅、检查、远端刷新）中被读取。
func TestLegacyUppercaseSavedPlaylistReadableThroughAPIPaths(t *testing.T) {
	application := newApp(t)
	dir := application.savedPlaylistsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyID := "youtube-PLABCDEFGHIJ"
	normalizedID := "youtube-plabcdefghij"
	tracks := []playlistTrack{
		{Artist: "甲", Title: "第一首", Duration: "200"},
		{Artist: "乙", Title: "第二首", Duration: "190"},
	}
	legacyPath := filepath.Join(dir, legacyID+".m3u")
	if err := os.WriteFile(legacyPath, encodeM3U("旧版大写歌单", tracks), 0o644); err != nil {
		t.Fatal(err)
	}

	// 列表返回旧大写 id。
	listed := getJSON(t, application, "/v1/playlists")
	foundLegacy := false
	if items, ok := listed["playlists"].([]any); ok {
		for _, raw := range items {
			if item, ok := raw.(map[string]any); ok && item["id"] == legacyID {
				foundLegacy = true
			}
		}
	}
	if !foundLegacy {
		t.Fatalf("listPlaylists did not return legacy id %q: %v", legacyID, listed)
	}

	// attachSavedPlaylist 直接调用与 API 附加都复用回退读取。
	count, name, err := application.attachSavedPlaylist("job-legacy-attach", legacyID)
	if err != nil || count != 2 || name != "旧版大写歌单" {
		t.Fatalf("attachSavedPlaylist legacy id: count=%d name=%q err=%v", count, name, err)
	}
	if _, err := os.Stat(application.workPath("incoming", playlistFileName("job-legacy-attach"))); err != nil {
		t.Fatalf("attached legacy playlist not copied to job file: %v", err)
	}
	attachRec := postCode(t, application, "/v1/jobs/job-legacy-api/playlist", map[string]any{"playlist_id": legacyID})
	if attachRec.Code != http.StatusOK {
		t.Fatalf("saveJobPlaylist legacy id code=%d body=%s", attachRec.Code, attachRec.Body.String())
	}
	jobPlaylist := getJSON(t, application, "/v1/jobs/job-legacy-api/playlist")
	if playlist, ok := jobPlaylist["playlist"].(map[string]any); !ok || playlist["exists"] != true || playlist["track_count"] != float64(2) {
		t.Fatalf("job playlist view after legacy attach: %v", jobPlaylist)
	}
	if err := application.attachPlaylistForSearch("search-legacy-job", legacyID); err != nil {
		t.Fatalf("attachPlaylistForSearch legacy id: %v", err)
	}

	// 订阅 API 接受旧大写 id，读取旧文件并保存为规范化 ID。
	subscribed := post(t, application, "/v1/subscriptions", map[string]any{
		"playlist_id": legacyID, "interval_hours": 24,
	})
	if subscribed["ok"] != true {
		t.Fatalf("saveSubscription legacy id failed: %v", subscribed)
	}
	subRow, _ := subscribed["subscription"].(map[string]any)
	if subRow["playlist_id"] != normalizedID || subRow["name"] != "旧版大写歌单" {
		t.Fatalf("subscription row=%v, want normalized id %q", subRow, normalizedID)
	}
	checked := post(t, application, "/v1/subscriptions/check", map[string]any{"playlist_id": legacyID})
	if checked["ok"] != true || checked["local_track_count"] != float64(2) {
		t.Fatalf("checkSubscription legacy id failed: %v", checked)
	}

	// 远端刷新只返回截断名单时，fetch API 按规范化 slug 回退读取旧大写文件并复用本地完整名单。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/youtube/v3/playlistItems" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []any{map[string]any{"snippet": map[string]any{
				"title": "第一首", "videoOwnerChannelTitle": "甲",
			}}},
			"pageInfo": map[string]any{"totalResults": 3},
		})
	}))
	defer server.Close()
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "youtube", "playlist_id": "PLABCDEFGHIJ", "base_url": server.URL, "save": true,
	})
	if fetched["ok"] != true || fetched["canonical_reused"] != true || fetched["track_count"] != float64(2) {
		t.Fatalf("fetch fallback did not reuse legacy uppercase playlist: %v", fetched)
	}
}
