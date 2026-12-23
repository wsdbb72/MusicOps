package app

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

func TestReviewFix_ScrapeBatchPreservesTagAndSidecarIndependently(t *testing.T) {
	// 1) 已有可用内嵌 LYRICS、无 sidecar：overwrite=false 批量刮削不得覆盖标签，
	// 且缺失的 sidecar 应使用现有标签歌词补齐。
	application := newApp(t)
	fake := newFakeMusicBrainz(t, catalogCompletionSearch, scrapeDetailJSON, http.StatusOK)
	lyricsServer, _ := lrcAPIFake(t, "[00:02.00] catalog lyrics", nil, "", "")
	saveLyricsService(t, application, lyricsServer.URL, "", "")
	apiPath, full := writeScrapeFLAC(t, application, "tag-only.flac", 240.25, flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", TrackNumber: 1,
		Lyrics: "[00:01.00] user embedded lyric",
	})
	code, decoded := scrapePost(t, application, map[string]any{
		"paths": []string{apiPath}, "catalog_base_url": fake.server.URL,
		"with_artwork": true, "overwrite": false,
	})
	if code != http.StatusOK {
		t.Fatal(code, decoded)
	}
	tags := readTags(t, full)
	if got := firstTagValue(tags.Raw, "LYRICS"); got != "[00:01.00] user embedded lyric" {
		t.Fatalf("usable embedded lyrics were overwritten: %q", got)
	}
	sidecar, err := os.ReadFile(lyricsSidecarPath(full))
	if err != nil {
		t.Fatalf("missing sidecar was not backfilled: %v", err)
	}
	if !strings.Contains(string(sidecar), "user embedded lyric") || strings.Contains(string(sidecar), "catalog lyrics") {
		t.Fatalf("backfilled sidecar should reuse existing tag lyrics, got %q", sidecar)
	}

	// 2) 无可用内嵌歌词、已有用户 sidecar：overwrite=false 不得覆盖 .lrc，标签应补齐。
	application2 := newApp(t)
	fake2 := newFakeMusicBrainz(t, catalogCompletionSearch, scrapeDetailJSON, http.StatusOK)
	lyricsServer2, _ := lrcAPIFake(t, "[00:02.00] catalog lyrics", nil, "", "")
	saveLyricsService(t, application2, lyricsServer2.URL, "", "")
	apiPath2, full2 := writeScrapeFLAC(t, application2, "sidecar-only.flac", 240.25, flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", TrackNumber: 1,
	})
	userSidecar := []byte("[00:01.00] user sidecar lyric\n")
	if err := os.WriteFile(lyricsSidecarPath(full2), userSidecar, 0o600); err != nil {
		t.Fatal(err)
	}
	code, decoded = scrapePost(t, application2, map[string]any{
		"paths": []string{apiPath2}, "catalog_base_url": fake2.server.URL,
		"with_artwork": true, "overwrite": false,
	})
	if code != http.StatusOK {
		t.Fatal(code, decoded)
	}
	gotSidecar, err := os.ReadFile(lyricsSidecarPath(full2))
	if err != nil || !bytes.Equal(gotSidecar, userSidecar) {
		t.Fatalf("user sidecar was overwritten: %q err=%v", gotSidecar, err)
	}
	tags2 := readTags(t, full2)
	if got := firstTagValue(tags2.Raw, "LYRICS"); got != "[00:02.00] catalog lyrics\n[00:03.00]- Presented by : MusicOps -" {
		t.Fatalf("missing embedded lyrics tag was not filled: %q", got)
	}
}

func TestReviewFix_LyricsUsabilityChecksAllSpellingsAndMultiValues(t *testing.T) {
	dir := t.TempDir()
	audio := filepath.Join(dir, "song.flac")
	if err := os.WriteFile(audio, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 标准可用 + legacy 占位：仍应视为已有可用歌词。
	if err := os.WriteFile(lyricsSidecarPath(audio), []byte("[00:01] clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(audio+".lrc", []byte("****"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !lyricsSidecarUsable(audio) {
		t.Fatal("masked legacy sibling hid usable standard sidecar")
	}
	// 标准占位 + legacy 可用：仍应视为已有可用歌词。
	if err := os.WriteFile(lyricsSidecarPath(audio), []byte("****"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(audio+".lrc", []byte("[00:01] legacy clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !lyricsSidecarUsable(audio) {
		t.Fatal("placeholder standard sidecar hid usable legacy sidecar")
	}
	// 全部不可用：才允许修复。
	if err := os.WriteFile(audio+".lrc", []byte("****"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lyricsSidecarUsable(audio) {
		t.Fatal("all-placeholder sidecars must be repair candidates")
	}
	// 零字节文件也算存在，需走覆盖修复而不是 NoOverwrite。
	if err := os.Remove(lyricsSidecarPath(audio)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(audio + ".lrc"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lyricsSidecarPath(audio), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !lyricsSidecarExists(audio) {
		t.Fatal("zero-byte sidecar must count as existing for repair overwrite mode")
	}
	// 多值 LYRICS：第一个占位、第二个可用应视为可用。
	values := []string{"[00:01] ****", "[00:02] clean words"}
	if !embeddedLyricsUsable(values) {
		t.Fatal("multi-value embedded lyrics with a usable later value was treated as missing")
	}
	if got := firstUsableLyrics(values); got != "[00:02] clean words" {
		t.Fatalf("firstUsableLyrics = %q", got)
	}
}

func TestReviewFix_AutomationEmbeddedModeKeepsSidecarForNonFLACAndHardlink(t *testing.T) {
	// 非 FLAC：embedded 模式无法内嵌，不能把唯一可用的同名 jpg 删掉。
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	cover := jpegBody()
	server, _ := lrcAPIFake(t, "[00:01.00] auto lyrics", cover, "", "")
	saveLyricsServiceMode(t, application, server.URL, "embedded")
	dir := filepath.Join(library, "Artist", "Album")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mp3 := filepath.Join(dir, "01 Song.mp3")
	if err := os.WriteFile(mp3, []byte("ID3 mp3 data"), 0o600); err != nil {
		t.Fatal(err)
	}
	mp3Cover := strings.TrimSuffix(mp3, filepath.Ext(mp3)) + ".jpg"
	if err := os.WriteFile(mp3Cover, cover, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := application.writeAutomationArtworkMode(context.Background(), mp3, false); err != nil {
		t.Fatal(err)
	}
	if !validCoverSidecar(mp3Cover) {
		t.Fatal("embedded mode removed the only usable jpg for a non-FLAC file")
	}

	// 硬链接 FLAC：无法原地内嵌时必须保留 sidecar。
	application2 := newApp(t)
	server2, _ := lrcAPIFake(t, "", cover, "", "")
	saveLyricsServiceMode(t, application2, server2.URL, "embedded")
	_, full := writeScrapeFLAC(t, application2, "hardlink-cover.flac", 2, flactags.Tags{
		Title: "Song", Artists: []string{"Artist"}, AlbumArtist: "Artist", Album: "Album",
		TrackNumber: 1, Date: "2026", Genre: "Pop",
	})
	flacCover := strings.TrimSuffix(full, filepath.Ext(full)) + ".jpg"
	if err := os.WriteFile(flacCover, cover, 0o600); err != nil {
		t.Fatal(err)
	}
	alias := full + ".alias"
	if err := os.Link(full, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := application2.writeAutomationArtworkMode(context.Background(), full, false); err != nil {
		t.Fatal(err)
	}
	if !validCoverSidecar(flacCover) {
		t.Fatal("hardlinked FLAC without embedded cover lost its sidecar jpg")
	}
	info, err1 := os.Stat(full)
	aliasInfo, err2 := os.Stat(alias)
	if err1 != nil || err2 != nil || !os.SameFile(info, aliasInfo) {
		t.Fatal("hard link was split")
	}
}

func TestReviewFix_CompleteMetadataLyricsLockBlocksTagAndSidecar(t *testing.T) {
	application := newApp(t)
	fake := newFakeCompletionCatalog(t, catalogCompletionDetail, "")
	apiPath, full := writeTaggedFLAC(t, application, "locked-lyrics.flac", flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", AlbumArtist: "Some Artist",
		TrackNumber: 1, Date: "2019-01-02", Genre: "Ambient", Lyrics: "[00:01.00] user embedded",
	})
	lyricsServer, _ := lrcAPIFake(t, "[00:02.00] catalog lyrics", nil, "", "")
	saveLyricsService(t, application, lyricsServer.URL, "", "")
	dir := filepath.Dir(full)
	if _, err := application.updateGuards(func(doc *guardDocument) error {
		doc.Albums[guardKey(dir)] = albumGuard{Dir: dir, Fields: []string{"lyrics"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lyricsPath := lyricsSidecarPath(full)
	for _, overwrite := range []bool{false, true} {
		_ = os.Remove(lyricsPath)
		code, decoded := mediaPost(t, application, "/v1/library/metadata", map[string]any{
			"path": apiPath, "artist": "Some Artist", "album": "First Album", "title": "Opening",
			"catalog_base_url": fake.server.URL, "overwrite": overwrite,
		})
		if code != http.StatusOK {
			t.Fatalf("overwrite=%v code=%d body=%v", overwrite, code, decoded)
		}
		locked, _ := decoded["locked_fields"].([]any)
		if !containsString(locked, "lyrics") {
			t.Fatalf("overwrite=%v locked_fields missing lyrics: %v", overwrite, decoded["locked_fields"])
		}
		if _, err := os.Stat(lyricsPath); !os.IsNotExist(err) {
			t.Fatalf("overwrite=%v locked lyrics sidecar was written: err=%v", overwrite, err)
		}
		tags := readTags(t, full)
		if got := firstTagValue(tags.Raw, "LYRICS"); got != "[00:01.00] user embedded" {
			t.Fatalf("overwrite=%v locked lyrics tag changed: %q", overwrite, got)
		}
	}
}

func TestReviewFix_CompleteMetadataRepairsZeroByteSidecarAndBackfillsExistingLyrics(t *testing.T) {
	// 1) 0 字节 sidecar 应被修复，且保留可用标签歌词。
	application := newApp(t)
	fake := newFakeCompletionCatalog(t, catalogCompletionDetail, "")
	apiPath, full := writeTaggedFLAC(t, application, "zero-sidecar.flac", flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", AlbumArtist: "Some Artist",
		TrackNumber: 1, Date: "2019-01-02", Genre: "Ambient", Lyrics: "[00:01.00] embedded lyrics",
	})
	lyricsServer, _ := lrcAPIFake(t, "[00:02.00] catalog lyrics", nil, "", "")
	saveLyricsService(t, application, lyricsServer.URL, "", "")
	lyricsPath := lyricsSidecarPath(full)
	if err := os.WriteFile(lyricsPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, decoded := mediaPost(t, application, "/v1/library/metadata", map[string]any{
		"path": apiPath, "artist": "Some Artist", "album": "First Album", "title": "Opening",
		"catalog_base_url": fake.server.URL,
	})
	if code != http.StatusOK || decoded["lyrics_sidecar"] != true {
		t.Fatalf("code=%d decoded=%v", code, decoded)
	}
	got, err := os.ReadFile(lyricsPath)
	if err != nil || !strings.Contains(string(got), "embedded lyrics") {
		t.Fatalf("zero-byte sidecar not repaired from embedded tag: %q err=%v", got, err)
	}

	// 2) 歌词服务返回空但标签可用：仍应补齐缺失 sidecar。
	application2 := newApp(t)
	fake2 := newFakeCompletionCatalog(t, catalogCompletionDetail, "")
	apiPath2, full2 := writeTaggedFLAC(t, application2, "empty-fetch.flac", flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", AlbumArtist: "Some Artist",
		TrackNumber: 1, Date: "2019-01-02", Genre: "Ambient", Lyrics: "[00:01.00] embedded only",
	})
	lyricsServer2, _ := lrcAPIFake(t, "", nil, "", "")
	saveLyricsService(t, application2, lyricsServer2.URL, "", "")
	code, decoded = mediaPost(t, application2, "/v1/library/metadata", map[string]any{
		"path": apiPath2, "artist": "Some Artist", "album": "First Album", "title": "Opening",
		"catalog_base_url": fake2.server.URL,
	})
	if code != http.StatusOK || decoded["lyrics_sidecar"] != true {
		t.Fatalf("code=%d decoded=%v", code, decoded)
	}
	got2, err := os.ReadFile(lyricsSidecarPath(full2))
	if err != nil || !strings.Contains(string(got2), "embedded only") {
		t.Fatalf("sidecar was not backfilled from embedded lyrics: %q err=%v", got2, err)
	}
}

func TestReviewFix_AutomationDetectionMatchesWriter(t *testing.T) {
	application := newApp(t)
	_, full := writeScrapeFLAC(t, application, "clean-sidecar.flac", 2, flactags.Tags{
		Title: "Song", Artists: []string{"Artist"}, Album: "Album", TrackNumber: 1,
	})
	if err := writeLyricsSidecar(full, "[00:01.00] clean sidecar"); err != nil {
		t.Fatal(err)
	}
	// FLAC 只有干净 sidecar 而没有内嵌 LYRICS：writer 不会补内嵌标签，检测也不应反复标记缺失。
	tags := &flactags.Tags{HasFrontCover: true, Raw: map[string][]string{}}
	if maintenanceMissingArtwork(full, tags) {
		t.Fatal("clean sidecar without embedded tag was still flagged as needing artwork")
	}
	// 损坏同名 jpg + 有效目录封面：与 writer 的目录封面判定一致，不再永久回填。
	broken := []byte("broken cover")
	coverPath := strings.TrimSuffix(full, filepath.Ext(full)) + ".jpg"
	if err := os.WriteFile(coverPath, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(full), "Cover.jpg"), jpegBody(), 0o600); err != nil {
		t.Fatal(err)
	}
	if maintenanceMissingArtwork(full, tags) {
		t.Fatal("valid folder cover still left maintenance repeatedly flagging broken sidecar")
	}
}

func TestReviewFix_ResolveStreamFFmpegPrefersBundledTools(t *testing.T) {
	root := t.TempDir()
	tools := filepath.Join(root, "tools")
	services := filepath.Join(tools, "services")
	if err := os.MkdirAll(services, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "ffmpeg"
	if filepath.Separator == '\\' {
		name = "ffmpeg.exe"
	}
	bundled := filepath.Join(tools, name)
	if err := os.WriteFile(bundled, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUSICOPS_SERVICES_DIR", services)
	prev := streamAudioFFmpegLookPath
	streamAudioFFmpegLookPath = func(string) (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { streamAudioFFmpegLookPath = prev })
	got, err := resolveStreamFFmpegPath()
	if err != nil || got != bundled {
		t.Fatalf("resolveStreamFFmpegPath() = %q, %v; want %q", got, err, bundled)
	}
}
