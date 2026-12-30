package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/wikipedia"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

// 1. P0-1 冷启动：pre-migration 备份复用 + 坏旧库失败冷却，避免重复全量 Checkpoint 拷贝。
func TestColdStartBackupReuseAndLiveMigrationCooldown(t *testing.T) {
	root := t.TempDir()
	profile := filepath.Join(root, "profile")
	if err := os.MkdirAll(filepath.Join(profile, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(profile, "state", "musicops.sqlite")
	if err := os.WriteFile(legacy, []byte("corrupt-legacy-sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(profile, "state", "native")
	backupDir := filepath.Join(root, "backups")

	first, err := Open(stateDir, backupDir, "test-password-16b")
	if err != nil {
		t.Fatalf("first Open failed: %v", err)
	}
	rec1 := getAuth(t, first, "/v1/migration")
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), `"failed":true`) {
		t.Fatalf("first /v1/migration = %d %s", rec1.Code, rec1.Body.String())
	}
	backups1, err := os.ReadDir(backupDir)
	if err != nil || len(backups1) != 1 || !strings.HasPrefix(backups1[0].Name(), "pre-migration-") {
		t.Fatalf("expected 1 pre-migration backup, got %v err=%v", backups1, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	// 立即重启（同损坏旧库）：应命中失败冷却，不新增 pre-migration-* 备份，同时仍暴露失败状态。
	var stagesMu sync.Mutex
	var stages []string
	second, err := OpenWithLogger(stateDir, backupDir, "test-password-16b", func(stage, detail string) {
		stagesMu.Lock()
		stages = append(stages, stage+":"+detail)
		stagesMu.Unlock()
	})
	if err != nil {
		t.Fatalf("second Open failed: %v", err)
	}
	defer second.Close()
	rec2 := getAuth(t, second, "/v1/migration")
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"failed":true`) {
		t.Fatalf("second /v1/migration = %d %s", rec2.Code, rec2.Body.String())
	}
	backups2, err := os.ReadDir(backupDir)
	if err != nil || len(backups2) != 1 {
		t.Fatalf("cooldown restart must not duplicate pre-migration backup, got %d", len(backups2))
	}
	stagesMu.Lock()
	joined := strings.Join(stages, "\n")
	stagesMu.Unlock()
	if !strings.Contains(joined, "skipping live migration during failure cooldown") {
		t.Fatalf("expected cooldown stage log, got:\n%s", joined)
	}

	// 直接调用 backupBeforeLiveMigration 也应复用 24h 内的已有 pre-migration-* 备份。
	if err := second.backupBeforeLiveMigration(); err != nil {
		t.Fatalf("backupBeforeLiveMigration reuse: %v", err)
	}
	backups3, err := os.ReadDir(backupDir)
	if err != nil || len(backups3) != 1 {
		t.Fatalf("backupBeforeLiveMigration should reuse recent backup, got %d", len(backups3))
	}
}

// 2. P0-2 大歌手订阅首次截断持久化基线 + 打破 30 分钟死循环 + 不污染保存歌单。
func TestArtistSubscriptionTruncatedFirstFetchPersistsBaselineAndBreaksLoop(t *testing.T) {
	var failPage2 atomic.Bool
	failPage2.Store(true)
	var includeNewSong atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/artist/songs" || r.URL.Query().Get("id") != "6452" {
			http.NotFound(w, r)
			return
		}
		offset := r.URL.Query().Get("offset")
		w.Header().Set("Content-Type", "application/json")
		if offset == "0" || offset == "" {
			songs := []map[string]any{}
			if includeNewSong.Load() {
				songs = append(songs, map[string]any{
					"id": 999, "name": "Brand New Single",
					"ar": []map[string]any{{"id": 6452, "name": "Big Artist"}},
					"al": map[string]any{"id": 9990, "name": "New Album"}, "dt": 200000,
				})
			}
			songs = append(songs,
				map[string]any{
					"id": 101, "name": "Song 1",
					"ar": []map[string]any{{"id": 6452, "name": "Big Artist"}},
					"al": map[string]any{"id": 1001, "name": "Album 1"}, "dt": 180000,
				},
				map[string]any{
					"id": 102, "name": "Song 2",
					"ar": []map[string]any{{"id": 6452, "name": "Big Artist"}},
					"al": map[string]any{"id": 1002, "name": "Album 2"}, "dt": 190000,
				},
			)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200, "songs": songs, "more": true, "total": 200,
			})
			return
		}
		if failPage2.Load() {
			http.Error(w, "upstream timeout", http.StatusGatewayTimeout)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200, "songs": []map[string]any{}, "more": false, "total": 3,
		})
	}))
	defer server.Close()

	application := newApp(t)
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	application.setNow(func() time.Time { return now })
	application.neteaseBases = map[string]string{"api": server.URL}

	if err := application.storeSubscriptions([]playlistSubscription{{
		PlaylistID:    "netease-artist-6452",
		ArtistID:      "6452",
		Name:          "Big Artist",
		Platform:      "netease",
		RemoteID:      "6452",
		IntervalHours: 12,
	}}); err != nil {
		t.Fatal(err)
	}

	// 首次拉取在第二页失败触发 Truncated：应持久化已抓到的 2 首基线并按 12h 排期，而不是 30m 死循环。
	first, err := application.runSubscriptionCheck("netease-artist-6452", true)
	if err != nil {
		t.Fatalf("first artist check: %v", err)
	}
	if first["truncated"] != true || first["local_track_count"] != 2 || first["queued"] != 0 {
		t.Fatalf("first result = %+v", first)
	}
	rows, err := application.loadSubscriptions()
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	wantNext := now.Add(12 * time.Hour).UTC().Format(time.RFC3339)
	if rows[0].NextCheck != wantNext || len(rows[0].Seen) != 2 {
		t.Fatalf("expected 12h NextCheck=%s and 2 seen tracks, got %+v", wantNext, rows[0])
	}
	// 歌手基线存放在独立缓存目录，不能污染用户 savedPlaylistsDir。
	if _, _, err := application.readSavedPlaylist("netease-artist-6452"); err == nil {
		t.Fatal("artist baseline must not pollute savedPlaylistsDir")
	}
	cached, _, err := application.readArtistSubscriptionTracks("netease-artist-6452")
	if err != nil || len(cached) != 2 {
		t.Fatalf("artist cache tracks=%d err=%v", len(cached), err)
	}

	// 后续检查即使仍截断，也能与基线合并并识别顶部新单曲入队。
	includeNewSong.Store(true)
	second, err := application.runSubscriptionCheck("netease-artist-6452", true)
	if err != nil {
		t.Fatalf("second artist check: %v", err)
	}
	if second["queued"] != 1 || second["preserved"] != true || second["local_track_count"] != 3 {
		t.Fatalf("second result = %+v", second)
	}
}

// 3. P1-5 / P2-3 订阅指数退避与停机取消保护。
func TestSubscriptionFailureBackoffAndCancelDoesNotCorruptState(t *testing.T) {
	if subscriptionFailureBackoff(1) != 30*time.Minute ||
		subscriptionFailureBackoff(2) != 2*time.Hour ||
		subscriptionFailureBackoff(3) != 6*time.Hour ||
		subscriptionFailureBackoff(4) != 24*time.Hour ||
		subscriptionFailureBackoff(10) != 24*time.Hour {
		t.Fatalf("unexpected backoff progression")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer server.Close()

	application := newApp(t)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	application.setNow(func() time.Time { return now })
	application.neteaseBases = map[string]string{"api": server.URL}
	if err := application.storeSubscriptions([]playlistSubscription{{
		PlaylistID:    "netease-artist-777",
		ArtistID:      "777",
		Name:          "Fail Artist",
		Platform:      "netease",
		RemoteID:      "777",
		IntervalHours: 6,
		LastResult:    "初始正常状态",
		NextCheck:     now.UTC().Format(time.RFC3339),
	}}); err != nil {
		t.Fatal(err)
	}

	// 第一次失败：退避 30m；第二次失败：退避 2h。
	if _, err := application.runSubscriptionCheck("netease-artist-777", false); err == nil {
		t.Fatal("expected error on 502")
	}
	rows, _ := application.loadSubscriptions()
	if rows[0].ConsecutiveFailures != 1 || rows[0].NextCheck != now.Add(30*time.Minute).UTC().Format(time.RFC3339) {
		t.Fatalf("first failure backoff = %+v", rows[0])
	}
	if _, err := application.runSubscriptionCheck("netease-artist-777", false); err == nil {
		t.Fatal("expected second error on 502")
	}
	rows, _ = application.loadSubscriptions()
	if rows[0].ConsecutiveFailures != 2 || rows[0].NextCheck != now.Add(2*time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("second failure backoff = %+v", rows[0])
	}

	// 模拟停机取消：lifecycleContext 已取消时不得覆盖订阅状态。
	beforeCancel := rows[0]
	application.cancelLifecycle()
	if _, err := application.runSubscriptionCheck("netease-artist-777", false); err == nil {
		t.Fatal("expected canceled error")
	}
	rowsAfter, _ := application.loadSubscriptions()
	if rowsAfter[0].ConsecutiveFailures != beforeCancel.ConsecutiveFailures || rowsAfter[0].LastResult != beforeCancel.LastResult {
		t.Fatalf("shutdown cancel overwrote subscription state: before=%+v after=%+v", beforeCancel, rowsAfter[0])
	}
}

// 4. P0-2 (Msg2) .m4a / .ogg 升级识别真实编解码器，放行 AAC/Vorbis/Opus 且拒绝误删 ALAC/FLAC。
func TestRemoveSupersededLibrarySourceM4AAndOGGCodecs(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})

	folder := filepath.Join(library, "Artist", "Album")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	newFLAC := filepath.Join(folder, "01 Song.flac")
	if err := os.WriteFile(newFLAC, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		fileName   string
		bytes      []byte
		knownCodec string
		wantRemove bool
	}{
		{name: "m4a with known aac codec", fileName: "01 Song.m4a", bytes: []byte("dummy"), knownCodec: "aac", wantRemove: true},
		{name: "ogg with known vorbis codec", fileName: "02 Song.ogg", bytes: []byte("dummy"), knownCodec: "vorbis", wantRemove: true},
		{name: "m4a sniffed mp4a container", fileName: "03 Song.m4a", bytes: []byte("\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00mp4a"), knownCodec: "", wantRemove: true},
		{name: "m4a lossless alac known codec rejected", fileName: "04 Song.m4a", bytes: []byte("dummy"), knownCodec: "alac", wantRemove: false},
		{name: "m4a sniffed alac atom rejected", fileName: "05 Song.m4a", bytes: []byte("\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00alac"), knownCodec: "", wantRemove: false},
		{name: "ogg sniffed opus allowed", fileName: "06 Song.ogg", bytes: []byte("OggS\x00\x02OpusHead"), knownCodec: "", wantRemove: true},
		{name: "ogg sniffed flac rejected", fileName: "07 Song.ogg", bytes: []byte("OggS\x00\x02\x7fFLAC"), knownCodec: "", wantRemove: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldPath := filepath.Join(folder, tc.fileName)
			if err := os.WriteFile(oldPath, tc.bytes, 0o600); err != nil {
				t.Fatal(err)
			}
			err := application.removeSupersededLibrarySourceWithCodec(context.Background(), oldPath, newFLAC, tc.knownCodec)
			if tc.wantRemove {
				if err != nil {
					t.Fatalf("expected removal to succeed, got %v", err)
				}
				if _, statErr := os.Stat(oldPath); !os.IsNotExist(statErr) {
					t.Fatalf("lossy file %s was not removed", oldPath)
				}
			} else {
				if err == nil {
					t.Fatalf("expected lossless source %s to be rejected", oldPath)
				}
				if _, statErr := os.Stat(oldPath); statErr != nil {
					t.Fatalf("lossless file %s was wrongly deleted: %v", oldPath, statErr)
				}
				_ = os.Remove(oldPath)
			}
		})
	}
}

// 5. P0-3 (Msg2) scrapePlaylistIncoming 保留 AI 双语译文与纯音乐固定两行侧车歌词。
func TestScrapePlaylistIncomingPreservesBilingualAndInstrumentalLyrics(t *testing.T) {
	numbered := regexp.MustCompile(`(?m)^(\d+)\| `)
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prompt := userPromptFromAIRequest(r)
		matches := numbered.FindAllStringSubmatch(prompt, -1)
		lines := make([]string, 0, len(matches))
		for i := range matches {
			lines = append(lines, strings.TrimSpace(matches[i][1])+"| 中文译文第"+matches[i][1]+"行")
		}
		writeAIResponsesOutput(w, strings.Join(lines, "\n"))
	}))

	incoming := filepath.Join(application.Dir, "incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		t.Fatal(err)
	}

	// 场景 A：带 [offset:+500] 的外语定时歌词 -> 翻译后侧车保留折叠时间戳 + 无时间戳中文译文 + 署名。
	bilingualSrc, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{Raw: map[string][]string{
		"TITLE":  {"01.Hello World"},
		"ARTIST": {"Foreign Artist"},
		"ALBUM":  {"Test Album"},
		"LYRICS": {"[offset:+500]\n[00:01.00]Hello world\n[00:05.00]Goodbye friend"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(incoming, "bilingual.flac"), bilingualSrc, 0o600); err != nil {
		t.Fatal(err)
	}
	_, title, scrape, err := application.scrapePlaylistIncoming(context.Background(), incoming, "bilingual.flac", "Foreign Artist", "Foreign Artist", "Test Album", "Hello World", 1)
	if err != nil {
		t.Fatalf("scrape bilingual: %v", err)
	}
	if title != "Hello World" {
		t.Fatalf("stripped title = %q, want Hello World", title)
	}
	if !scrape.Lyrics || !scrape.TimedLyrics {
		t.Fatalf("expected timed lyrics flags, got %+v", scrape)
	}
	if strings.Contains(scrape.lyrics, "[offset:") {
		t.Fatalf("offset tag not folded in sidecar lyrics:\n%s", scrape.lyrics)
	}
	for _, want := range []string{"[00:01.50]Hello world\n中文译文第1行", "[00:05.50]Goodbye friend\n中文译文第2行", lrc.LyricsAttributionText} {
		if !strings.Contains(scrape.lyrics, want) {
			t.Fatalf("bilingual sidecar missing %q:\n%s", want, scrape.lyrics)
		}
	}

	// 场景 B：纯音乐曲目 -> 侧车歌词非空且严格为两行规范。
	instSrc, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{Raw: map[string][]string{
		"TITLE":  {"02-Night Theme (Instrumental)"},
		"ARTIST": {"Composer"},
		"ALBUM":  {"OST"},
		"LYRICS": {"[00:01.00]错配的人声歌词"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(incoming, "inst.flac"), instSrc, 0o600); err != nil {
		t.Fatal(err)
	}
	_, instTitle, instScrape, err := application.scrapePlaylistIncoming(context.Background(), incoming, "inst.flac", "Composer", "Composer", "OST", "Night Theme (Instrumental)", 2)
	if err != nil {
		t.Fatalf("scrape instrumental: %v", err)
	}
	if instTitle != "Night Theme (Instrumental)" {
		t.Fatalf("instTitle = %q", instTitle)
	}
	if !instScrape.Lyrics || instScrape.lyrics != lrc.InstrumentalLyricsText {
		t.Fatalf("instrumental sidecar lyrics = %q, want %q", instScrape.lyrics, lrc.InstrumentalLyricsText)
	}
}

// 6. P1-6 & P2-1 批量刮削与单曲刮削强制纯音乐固定两行，且批量刮削 Overwrite=false 不覆盖已有内嵌封面。
func TestScrapeBatchAndSingleInstrumentalAndCoverPreservation(t *testing.T) {
	const instDetail = `{"id": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "title": "First Album", "date": "2019-01-02",
  "artist-credit": [{"name": "Some Artist", "artist": {"id": "33333333-4444-5555-6666-777777777777", "name": "Some Artist"}}],
  "media": [{"position": 1, "tracks": [
    {"position": 1, "title": "Opening (Instrumental)", "length": 240250,
     "recording": {"id": "22222222-3333-4444-5555-666666666666", "title": "Opening (Instrumental)", "length": 240250}}
  ]}]}`

	application := newApp(t)
	catalog := newFakeMusicBrainz(t, catalogCompletionSearch, instDetail, http.StatusOK)

	// 批量刮削：原文件带错配人声歌词 + 错配 .lrc + 已有内嵌封面，Overwrite=false。
	existingCover := jpegBody()
	// 构造另一张不同的合法 JPEG 封面作为上游返回封面，用于验证 Overwrite=false 不覆写。
	remoteCover := append(append([]byte(nil), existingCover[:len(existingCover)-2]...), 0x00, 0xFF, 0xD9)

	path, full := writeScrapeFLAC(t, application, "opening-inst.flac", 240.25, flactags.Tags{
		Title: "Opening (Instrumental)", Artists: []string{"Some Artist"}, Album: "First Album", TrackNumber: 1,
		Raw: map[string][]string{"LYRICS": {"[00:01.00]错配的人声歌词"}},
	})
	rawBytes, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	withCover, err := flactags.EmbedFrontCover(rawBytes, existingCover)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, withCover, 0o600); err != nil {
		t.Fatal(err)
	}
	lrcPath := lyricsSidecarPath(full)
	if err := os.WriteFile(lrcPath, []byte("[00:01.00]错配侧车人声歌词\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	service, _ := lrcAPIFake(t, "[00:01.00]上游错配歌词", remoteCover, "Authorization", "")
	saveLyricsService(t, application, service.URL, "Authorization", "")

	code, decoded := scrapePost(t, application, map[string]any{
		"paths": []string{path}, "catalog_base_url": catalog.server.URL, "overwrite": false, "with_artwork": true,
	})
	if code != http.StatusOK || decoded["written"] != float64(1) {
		t.Fatalf("batch scrape failed: code=%d body=%+v", code, decoded)
	}
	tags := readTags(t, full)
	if got := firstTagValue(tags.Raw, "LYRICS"); got != lrc.InstrumentalLyricsText {
		t.Fatalf("batch embedded LYRICS = %q, want %q", got, lrc.InstrumentalLyricsText)
	}
	sidecarBytes, err := os.ReadFile(lrcPath)
	if err != nil || strings.TrimRight(string(sidecarBytes), "\n") != lrc.InstrumentalLyricsText {
		t.Fatalf("batch sidecar = %q err=%v", string(sidecarBytes), err)
	}
	afterRaw, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(flactags.FrontCover(afterRaw), existingCover) {
		t.Fatal("batch scrape with overwrite=false overwrote existing embedded front cover")
	}

	// 单曲刮削（completeMetadata）：纯音乐带错配歌词且 overwrite=false 同样强制规范为两行。
	singlePath, singleFull := writeScrapeFLAC(t, application, "single-inst.flac", 240.25, flactags.Tags{
		Title: "Opening (Instrumental)", Artists: []string{"Some Artist"}, Album: "First Album", TrackNumber: 1,
		Raw: map[string][]string{"LYRICS": {"[00:01.00]错配单曲歌词"}},
	})
	singleLRC := lyricsSidecarPath(singleFull)
	if err := os.WriteFile(singleLRC, []byte("[00:01.00]错配单曲侧车\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, resp := mediaPost(t, application, "/v1/library/metadata", map[string]any{
		"path": singlePath, "catalog_base_url": catalog.server.URL, "overwrite": false,
	})
	if code != http.StatusOK || resp["written"] != true {
		t.Fatalf("single scrape failed: code=%d body=%+v", code, resp)
	}
	singleTags := readTags(t, singleFull)
	if got := firstTagValue(singleTags.Raw, "LYRICS"); got != lrc.InstrumentalLyricsText {
		t.Fatalf("single embedded LYRICS = %q, want %q", got, lrc.InstrumentalLyricsText)
	}
	singleSidecar, err := os.ReadFile(singleLRC)
	if err != nil || strings.TrimRight(string(singleSidecar), "\n") != lrc.InstrumentalLyricsText {
		t.Fatalf("single sidecar = %q err=%v", string(singleSidecar), err)
	}
}

// 7. P1-7 简介正文或 AI 译文已自带署名，拼接来源说明后再署名绝不产生双署名。
func TestScrapeDescriptionsNoDoubleAttribution(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/w/api.php"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"query": map[string]any{"search": []map[string]any{{"title": "Signed Album"}}},
			})
		case r.URL.Path == "/zh/api/rest_v1/page/summary/Signed Album":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title":   "Signed Album",
				"lang":    "zh",
				"extract": "这是一张自带历史署名的专辑简介。\n- Presented by : MusicOps",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	application := newApp(t)
	application.mediaSourcesOverride = &mediaSources{
		wikipedia: wikipedia.New(mediaTestOptions(upstream.URL, t)),
	}
	out := application.scrapeDescriptionTags(context.Background(), "艺人", "Signed Album", nil)
	desc := strings.Join(out["DESCRIPTION"], "\n")
	if count := strings.Count(desc, lrc.TextAttributionText); count != 1 {
		t.Fatalf("expected exactly 1 attribution in description, got %d:\n%s", count, desc)
	}
	if !strings.HasSuffix(desc, "\n"+lrc.TextAttributionText) {
		t.Fatalf("description does not end with attribution:\n%s", desc)
	}
}

// 8. P1-1 (Msg2) Apple Music 排行榜入队生成已确认整专计划，不把专辑名塞入 PlaylistTrack。
func TestAppleMusicChartQueueCreatesConfirmedWholeAlbumPlan(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"feed":{"results":[{"id":"175000001","name":"Whole Chart Album","artistName":"Chart Artist"}]}}`)
	}))
	defer server.Close()
	chartTestUseServer(t, server)

	application := newApp(t)
	rec, _ := chartTestRequest(t, application.saveAppleMusicChartsSubscription, http.MethodPost, "/v1/subscriptions/applemusic-charts", map[string]any{
		"storefront": "us", "period": "weekly", "enabled": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save chart sub: %d %s", rec.Code, rec.Body.String())
	}
	rec, run := chartTestRequest(t, application.runAppleMusicChartsSubscriptionNow, http.MethodPost, "/v1/subscriptions/applemusic-charts/run", map[string]any{
		"storefront": "us", "period": "weekly",
	})
	if rec.Code != http.StatusOK || run["queued"] != float64(1) {
		t.Fatalf("run chart sub: %d %+v", rec.Code, run)
	}
	jobIDs, _ := run["job_ids"].([]any)
	plan := subscriptionJobPlan(t, application, jobIDs[0].(string))
	if plan.PlaylistTrack != "" || plan.TrackOnly || plan.NeteaseTrackOnly {
		t.Fatalf("chart album plan wrongly treated as single track: %+v", plan)
	}
	if !plan.Identity.IdentityConfirmed || !plan.Identity.TracklistVerified || plan.Identity.SubjectID != "applemusic:album:175000001" {
		t.Fatalf("chart album plan missing confirmed album identity: %+v", plan.Identity)
	}
	if plan.ExpectedArtist != "Chart Artist" || plan.ExpectedTitle != "Whole Chart Album" {
		t.Fatalf("unexpected expected artist/title: %+v", plan)
	}
}

// 9. P1-3 (Msg2) AI 歌词翻译：429 止损 + 拒绝半译回写 + 罗马音不误判双语 + 高缺失率拆批重试。
func TestAITranslateLyricsStopLossBilingualGuardAndSplitRetry(t *testing.T) {
	// 罗马音 / 半译不应被 lyricsAlreadyBilingual 误判为已双语。
	romaji := "[00:01.00]こんにちは世界\nkonnichiwa sekai\n[00:05.00]さようなら\nsayounara"
	if lyricsAlreadyBilingual(romaji) {
		t.Fatal("Japanese + untimed romaji must not be classified as already bilingual")
	}
	halfTranslated := "[00:01.00]First line here\n第一行中文译文\n[00:05.00]Second line here\n[00:09.00]Third line here\n[00:13.00]Fourth line here"
	if lyricsAlreadyBilingual(halfTranslated) {
		t.Fatal("1/4 translated timed lyrics must not be classified as already bilingual")
	}

	// 2+ 分片中第 2 片遇 429：立即止损不请求第 3 片，且返回原文（绝不回写半译结果）。
	var calls atomic.Int32
	numbered := regexp.MustCompile(`(?m)^(\d+)\| `)
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			prompt := userPromptFromAIRequest(r)
			matches := numbered.FindAllStringSubmatch(prompt, -1)
			out := make([]string, 0, len(matches))
			for _, m := range matches {
				out = append(out, m[1]+"| 译文"+m[1])
			}
			writeAIResponsesOutput(w, strings.Join(out, "\n"))
			return
		}
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	var longLyrics strings.Builder
	for i := 1; i <= 80; i++ {
		fmt.Fprintf(&longLyrics, "[%02d:%02d.00]Unique English lyric line number %d\n", i/60, i%60, i)
	}
	orig := strings.TrimSpace(longLyrics.String())
	got := application.translateLyricsForScrape(context.Background(), orig, "Artist", "Album", "Long Song")
	if got != orig {
		t.Fatalf("partial chunk failure must return original lyrics unchanged, got different output")
	}
	if calls.Load() != 2 {
		t.Fatalf("expected stop-loss after chunk 2 429 (2 calls total), got %d calls", calls.Load())
	}

	// flushGroup 高缺失率（>30%）按半拆批重试，而非扇出 10 次单行请求。
	var mu sync.Mutex
	var batchCalls, singleCalls int
	splitApp := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prompt := userPromptFromAIRequest(r)
		matches := numbered.FindAllStringSubmatch(prompt, -1)
		mu.Lock()
		if len(matches) > 0 {
			batchCalls++
			callNo := batchCalls
			mu.Unlock()
			if callNo == 1 {
				// 首次 12 行只返回 2 行（缺失率 83% > 30%），应触发二分拆批（5+5）。
				writeAIResponsesOutput(w, "1| 译文一\n2| 译文二")
				return
			}
			out := make([]string, 0, len(matches))
			for _, m := range matches {
				out = append(out, m[1]+"| 拆批译文"+m[1])
			}
			writeAIResponsesOutput(w, strings.Join(out, "\n"))
			return
		}
		singleCalls++
		mu.Unlock()
		writeAIResponsesOutput(w, "单行译文")
	}))
	texts := make([]string, 12)
	for i := range texts {
		texts[i] = fmt.Sprintf("split-retry-unique-item-%d", i+1)
	}
	translated, err := splitApp.translateTextsWithAI(context.Background(), texts, "zh-CN", "", "")
	if err != nil || len(translated) != 12 {
		t.Fatalf("split retry failed: len=%d err=%v", len(translated), err)
	}
	mu.Lock()
	defer mu.Unlock()
	if batchCalls != 3 || singleCalls != 0 {
		t.Fatalf("expected 3 batch calls (12 -> 5 + 5) and 0 single fan-out calls, got batch=%d single=%d", batchCalls, singleCalls)
	}
}

// 10. P2-8 歌名去曲序前缀支持无空格格式且不误伤小数/纯数字/连字符歌名。
func TestStripLeadingTrackNumberCompactAndNumericSafety(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"01.晴天", "晴天"},
		{"01-晴天", "晴天"},
		{"1-02-晴天", "晴天"},
		{"1-02.晴天", "晴天"},
		{"1.晴天", "晴天"},
		{"01. 晴天", "晴天"},
		{"03、晴天", "晴天"},
		{"01. 1999", "1999"},
		{"1.5", "1.5"},
		{"2.0", "2.0"},
		{"3.14159", "3.14159"},
		{"24 - 7", "24 - 7"},
		{"2024 - 2025", "2024 - 2025"},
		{"100 - 1", "100 - 1"},
		{"7-11", "7-11"},
		{"24-7", "24-7"},
		{"7-Eleven", "7-Eleven"},
		{"7 Years", "7 Years"},
		{"1989", "1989"},
	}
	for _, tc := range cases {
		if got := stripLeadingTrackNumberFromTitle(tc.in); got != tc.want {
			t.Errorf("stripLeadingTrackNumberFromTitle(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// 11. P2-9 启动对账点查与订阅可复用索引缓存实时维护。
func TestReconcilePublishedRootsAndSubscriptionReusableIndexCache(t *testing.T) {
	application := newApp(t)
	now := time.Now().Add(20 * time.Minute).UTC()
	oldNS := time.Now().UnixNano()

	// 构造一个处于 publishing 且已超 10 分钟的根任务，并写入已验证曲库索引记录使 audiorelease.Albums 包含它，
	// 验证点查对账可正常收口。
	libDir := application.libraryDir()
	trackPath := filepath.Join(libDir, "Artist", "Published Album", "01 Track.flac")
	if err := os.MkdirAll(filepath.Dir(trackPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trackPath, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	pubRoot := "reconcile-pub-1"
	startSearchJob(t, application, pubRoot)
	// 触发一次缺回执的发布使其以 VERIFY_FAILED 失败（任务进入终态），随后再把已核验文件登记入曲库，
	// 验证 reconcilePublishedRoots 的点查路径可把 stale VERIFY_FAILED 收口为 completed。
	badPayload, _ := json.Marshal(publishPayload{RootID: pubRoot, RequestID: "missing-req-1", SHA256: "deadbeef", Format: "flac"})
	if _, err := application.flows.RecordRelease(workflow.RecordReleaseInput{
		RequestID: "rel-" + pubRoot,
		JobID:     pubRoot,
		NowNS:     oldNS,
		Payload:   badPayload,
		Evidence: workflow.EvidenceInput{
			ID: "rel-" + pubRoot, Kind: "catalog", Source: "local-library",
			SubjectID: pubRoot, TracklistVerified: true, Payload: []byte(`{"ok":true}`),
		},
	}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, application, pubRoot, "failed")
	if _, err := audiorelease.IndexExisting(application.engine, audiorelease.Existing{
		RequestID: "req-" + pubRoot, RootID: pubRoot, Track: 1,
		Path: trackPath, Library: libDir, Format: "flac", SourceName: "test", MetadataOnly: true,
	}); err != nil {
		t.Fatal(err)
	}
	application.reconcilePublishedRoots(nil, time.Now().Add(20*time.Minute), nil)
	gotPub, err := application.flows.Job(pubRoot)
	if err != nil || gotPub == nil || gotPub.Stage != "completed" {
		t.Fatalf("expected stale VERIFY_FAILED root to reconcile to completed, got %+v err=%v", gotPub, err)
	}

	// 验证订阅可复用索引缓存会通过 observeNativeChanges 实时感知新建 -r- 任务。
	cache1 := &subscriptionReusableCache{}
	if err := application.loadSubscriptionReusableIndex(cache1); err != nil {
		t.Fatal(err)
	}
	base := "sub-demo-abcdef123456"
	repID := base + "-r-112233445566"
	if _, err := application.flows.Start("start-"+repID, workflow.Start{
		JobID: repID, BatchID: repID, Scene: "playlist", Stage: "identifying",
		Label: "Replacement", Priority: 10, SourceTrackIDs: []string{"t1"},
		MatchedCount: 1, Payload: []byte(`{}`), NowNS: now.UnixNano(),
	}); err != nil {
		t.Fatal(err)
	}
	cache2 := &subscriptionReusableCache{}
	if err := application.loadSubscriptionReusableIndex(cache2); err != nil {
		t.Fatal(err)
	}
	if cache2.byBase[base] != repID {
		t.Fatalf("cached reusable index did not observe new -r- job: %+v", cache2.byBase)
	}
}

// 12. P2-1 (Msg2) saveLibraryLyrics 放行纯音乐两行并保留双语无时间戳译文行。
func TestSaveLibraryLyricsAcceptsInstrumentalAndPreservesBilingual(t *testing.T) {
	application := newApp(t)
	incoming := filepath.Join(application.Dir, "incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(incoming, "manual-lyric.flac")
	if err := os.WriteFile(full, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	rel := "incoming/manual-lyric.flac"

	// 纯音乐两行（无时间轴）应被放行并落盘。
	code, decoded := mediaPost(t, application, "/v1/library/lyrics", map[string]any{
		"path": rel, "text": lrc.InstrumentalLyricsText, "sidecar": true, "embed": true,
	})
	if code != http.StatusOK || decoded["ok"] != true || decoded["sidecar_written"] != true || decoded["embedded"] != true {
		t.Fatalf("instrumental save failed: code=%d body=%+v", code, decoded)
	}
	sidecar, err := os.ReadFile(lrc.SidecarPath(full))
	if err != nil || strings.TrimSpace(string(sidecar)) != lrc.InstrumentalLyricsText {
		t.Fatalf("instrumental sidecar = %q err=%v", string(sidecar), err)
	}

	// 双语定时歌词含 [offset:+500] 与无时间戳中文译文行：应折叠 offset 且完整保留中文译文。
	bilingual := "[ti:Song]\n[offset:+500]\n[00:01.00] Hello\n你好\n[00:02.50] World\n世界\n"
	code, decoded = mediaPost(t, application, "/v1/library/lyrics", map[string]any{
		"path": rel, "text": bilingual, "sidecar": true, "embed": true,
	})
	if code != http.StatusOK || decoded["ok"] != true {
		t.Fatalf("bilingual save failed: code=%d body=%+v", code, decoded)
	}
	sidecar, err = os.ReadFile(lrc.SidecarPath(full))
	if err != nil {
		t.Fatal(err)
	}
	text := string(sidecar)
	if strings.Contains(text, "[offset:") {
		t.Fatalf("offset tag survived save: %q", text)
	}
	for _, want := range []string{"[00:01.50] Hello\n你好", "[00:03.00] World\n世界", lrc.LyricsAttributionText} {
		if !strings.Contains(text, want) {
			t.Fatalf("saved bilingual sidecar missing %q:\n%s", want, text)
		}
	}

	// 普通无时间轴纯文本仍拒绝（保持 INVALID_LRC 校验）。
	code, decoded = mediaPost(t, application, "/v1/library/lyrics", map[string]any{
		"path": rel, "text": "just plain text\nno timestamps\n", "sidecar": true,
	})
	if code != http.StatusBadRequest || decoded["code"] != "INVALID_LRC" {
		t.Fatalf("plain non-instrumental text should fail INVALID_LRC, got %d %+v", code, decoded)
	}
}

// 13. P0-4 (Msg2) completePublish 先触发 notifyServers 再执行歌单落盘/同步。
func TestCompletePublishNotifiesServersBeforePlaylistSync(t *testing.T) {
	var order []string
	var mu sync.Mutex
	record := func(event string) {
		mu.Lock()
		order = append(order, event)
		mu.Unlock()
	}

	nav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/startScan":
			record("notify_scan")
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{"status": "ok"}})
		case "/rest/getPlaylists":
			record("playlist_sync")
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{
				"status": "ok", "playlists": map[string]any{"playlist": []map[string]any{}},
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": map[string]any{"status": "ok"}})
		}
	}))
	defer nav.Close()

	application := newApp(t)
	if os.Getenv("MUSICOPS_VAULT_KEY_FILE") == "" {
		t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	}
	post(t, application, "/v1/settings/servers/navidrome", map[string]any{
		"enabled": true, "url": nav.URL, "username": "alice", "password": "secret-password",
	})
	slug := "order-test-pl"
	track := playlistTrack{Artist: "Artist", Album: "Album", Title: "Title", Duration: "180"}
	if err := application.writeSavedPlaylist(slug, "Order Test", []playlistTrack{
		{Artist: "Artist", Album: "Album", Title: "Other", Duration: "180"},
	}); err != nil {
		t.Fatal(err)
	}

	// 启动真实的 controlled-audio publish 路径，使 completePublish 完整执行：
	// 验证 notifyServers (/rest/startScan) 一定先于歌单同步 (/rest/getPlaylists) 发出。
	startSearchJob(t, application, "pub-order")
	const reqID = "req-pub-order-1"
	seedPendingPlacement(t, application, slug, track, 0, []string{"pub-order"}, []string{reqID})
	audioSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(pcmWAV(24))
	}))
	defer audioSrv.Close()
	posted := postCode(t, application, "/v1/audio/publish", map[string]any{
		"job_id": "pub-order", "request_id": reqID, "source_url": audioSrv.URL,
		"artist": "Artist", "album": "Album", "title": "Title", "track": 1,
	})
	if posted.Code != http.StatusOK {
		t.Fatalf("publish post = %d %s", posted.Code, posted.Body.String())
	}
	waitJob(t, application, "pub-order", "completed")

	mu.Lock()
	gotOrder := append([]string(nil), order...)
	mu.Unlock()
	scanIdx, syncIdx := -1, -1
	for i, ev := range gotOrder {
		if ev == "notify_scan" && scanIdx < 0 {
			scanIdx = i
		}
		if ev == "playlist_sync" && syncIdx < 0 {
			syncIdx = i
		}
	}
	if scanIdx < 0 || syncIdx < 0 {
		t.Fatalf("expected both notify_scan and playlist_sync calls, got %v", gotOrder)
	}
	if scanIdx > syncIdx {
		t.Fatalf("notify_scan must occur before playlist_sync, got %v", gotOrder)
	}
}

var _ = errors.Is
