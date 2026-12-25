package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

func TestTranslateTextsWithAIDeduplicatesBatchAndRetriesTransient(t *testing.T) {
	var calls atomic.Int32
	a := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"transient unavailable"}}`))
			return
		}
		userContent := userPromptFromAIRequest(r)
		// 重复的 "Hello world" 在批内去重后只应发送一次，总共 2 条待译文本。
		if strings.Count(userContent, "Hello world") != 1 {
			t.Errorf("expected in-batch deduplication for repeated line, got prompt:\n%s", userContent)
		}
		writeAIResponsesOutput(w, "1| 你好世界\n2| 再见朋友")
	}))

	aiTranslateCache.Lock()
	aiTranslateCache.entries = map[string]aiTranslateCacheEntry{}
	aiTranslateCache.Unlock()

	got, err := a.translateTextsWithAI(context.Background(), []string{
		"Hello world",
		"Goodbye friend",
		"Hello world",
		"",
		"Hello world",
	}, "zh-CN", "test-song", "")
	if err != nil {
		t.Fatalf("translateTextsWithAI failed: %v", err)
	}
	want := []string{"你好世界", "再见朋友", "你好世界", "", "你好世界"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("index %d: got %q, want %q", i, got[i], want[i])
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 1 retry after transient 503 (total 2 calls), got %d", calls.Load())
	}
}

func TestTranslateLyricsSkipsAttributionAndPreservesBilingualCheck(t *testing.T) {
	raw := "[00:01.00]Hello world\n[00:05.00]Goodbye friend\n[00:06.00]" + lrc.LyricsAttributionText
	if lyricsAlreadyBilingual(raw) {
		t.Fatal("lyrics with only attribution line must not be classified as already bilingual")
	}

	var sawAttribution atomic.Bool
	a := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(userPromptFromAIRequest(r), "Presented by") {
			sawAttribution.Store(true)
		}
		writeAIResponsesOutput(w, "1| 你好世界\n2| 再见朋友")
	}))

	aiTranslateCache.Lock()
	aiTranslateCache.entries = map[string]aiTranslateCacheEntry{}
	aiTranslateCache.Unlock()

	translated := a.translateLyricsForScrape(context.Background(), raw, "Artist", "Album", "Song")
	if sawAttribution.Load() {
		t.Fatal("attribution line must never be sent to AI translation")
	}
	if !strings.Contains(translated, "你好世界") || !strings.Contains(translated, "再见朋友") {
		t.Fatalf("expected translated lines, got:\n%s", translated)
	}
}

func TestFetchLRCLIBCleanLyricsFallsBackToPlainLyrics(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"trackName":"Rare Song","artistName":"Indie Artist","albumName":"Other Album","plainLyrics":"Other plain line"},
			{"trackName":"Rare Song","artistName":"Indie Artist","albumName":"Target Album","plainLyrics":"Target plain line"}
		]`))
	}))
	defer server.Close()

	a := newApp(t)
	a.lyricsFallbackBase = server.URL
	a.lyricsHTTPClient = server.Client()

	got, err := a.fetchLRCLIBCleanLyrics(context.Background(), "Indie Artist", "Target Album", "Rare Song")
	if err != nil {
		t.Fatalf("fetchLRCLIBCleanLyrics error: %v", err)
	}
	if got != "Target plain line" {
		t.Fatalf("got %q, want %q", got, "Target plain line")
	}
}

func TestDuplicateRankTreatsDSFWithoutDotAsDSD(t *testing.T) {
	dsf := duplicateFile{
		Format: "dsf", Codec: "dsf", SampleRate: 2822400, Channels: 2, BitsPerSample: 1, Valid: true,
	}
	hires := duplicateFile{
		Format: "flac", Codec: "flac", SampleRate: 192000, Channels: 2, BitsPerSample: 24, Lossless: true, Valid: true,
	}
	if compareRank(duplicateRank(dsf), duplicateRank(hires)) <= 0 {
		t.Fatalf("expected dsf (%v) to outrank 24/192 flac (%v)", duplicateRank(dsf), duplicateRank(hires))
	}
}

func TestTrackTitleAndPlaylistTitleStripTrackPrefixesSafely(t *testing.T) {
	cases := []struct {
		tail string
		want string
	}{
		{"01. 晴天.flac", "晴天"},
		{"1-01. 晴天.flac", "晴天"},
		{"02-03 - 晴天.flac", "晴天"},
		{"晴天.flac", "晴天"},
	}
	for _, tc := range cases {
		if got := trackTitle(tc.tail); got != tc.want {
			t.Errorf("trackTitle(%q) = %q, want %q", tc.tail, got, tc.want)
		}
	}

	titleCases := []struct {
		in   string
		want string
	}{
		{"01. 晴天", "晴天"},
		{"1-02 - 晴天", "晴天"},
		{"03、晴天", "晴天"},
		{"7 Years", "7 Years"},
		{"1989", "1989"},
		{"24K Magic", "24K Magic"},
	}
	for _, tc := range titleCases {
		if got := stripLeadingTrackNumberFromTitle(tc.in); got != tc.want {
			t.Errorf("stripLeadingTrackNumberFromTitle(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
