package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

var lyricsTestNumberedLine = regexp.MustCompile(`(?m)^(\d+)\| `)

func newAIWithCounter(t *testing.T) (*App, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		prompt := userPromptFromAIRequest(r)
		matches := lyricsTestNumberedLine.FindAllStringSubmatch(prompt, -1)
		if len(matches) > 0 {
			lines := make([]string, 0, len(matches))
			for i := range matches {
				lines = append(lines, matches[i][1]+"| AI译文"+matches[i][1])
			}
			writeAIResponsesOutput(w, strings.Join(lines, "\n"))
			return
		}
		writeAIResponsesOutput(w, "AI中文译文")
	}))
	return application, &calls
}

type fakeNeteaseLyrics struct {
	songs  []map[string]any
	lrc    string
	tlyric string
	hits   atomic.Int32
}

func (f *fakeNeteaseLyrics) server(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/search/get", "/api/search/get/web":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":   200,
				"result": map[string]any{"songs": f.songs},
			})
		case "/api/song/lyric":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":   200,
				"lrc":    map[string]string{"lyric": f.lrc},
				"tlyric": map[string]string{"lyric": f.tlyric},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func neteaseSongEntry(id int64, name, artist, album string, durationMS int) map[string]any {
	return map[string]any{
		"id":       id,
		"name":     name,
		"duration": durationMS,
		"artists":  []map[string]any{{"name": artist}},
		"album":    map[string]any{"name": album, "id": 1},
	}
}

func TestPreTranslatedLyricsNeteaseHitSkipsAI(t *testing.T) {
	application, aiCalls := newAIWithCounter(t)
	fake := &fakeNeteaseLyrics{
		songs:  []map[string]any{neteaseSongEntry(42, "Song", "Artist", "Album", 200000)},
		lrc:    "[00:01.10]Hello world\n[00:05.20]Goodbye my friend",
		tlyric: "[00:01.00]你好世界\n[00:05.00]再见朋友",
	}
	server := fake.server(t)
	application.neteaseBases = map[string]string{"api": server.URL}
	local := "[00:01.00]Hello world\n[00:05.00]Goodbye my friend"
	got := application.translateLyricsForScrapeWithDuration(context.Background(), local, "Artist", "Album", "Song", 200500)
	if aiCalls.Load() != 0 {
		t.Fatalf("verified NetEase tlyric must skip AI, got %d AI calls", aiCalls.Load())
	}
	for _, want := range []string{"[00:01.00]Hello world", "你好世界", "[00:05.00]Goodbye my friend", "再见朋友", lrc.LyricsAttributionText} {
		if !strings.Contains(got, want) {
			t.Fatalf("merged lyrics missing %q:\n%s", want, got)
		}
	}
	if got == local || !lyricsAlreadyBilingual(got) {
		t.Fatalf("merged result should be bilingual:\n%s", got)
	}
}

func TestPreTranslatedLyricsLrcApiHitSkipsAIAndNetease(t *testing.T) {
	application, aiCalls := newAIWithCounter(t)
	var lrcHits atomic.Int32
	lrcServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jsonapi" {
			http.NotFound(w, r)
			return
		}
		lrcHits.Add(1)
		if r.URL.Query().Get("title") != "Song" || r.URL.Query().Get("artist") != "Artist" {
			t.Errorf("unexpected LrcApi query: %s", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id":       1,
			"title":    "Song",
			"artist":   "Artist",
			"album":    "Album",
			"duration": 200,
			"lyrics":   "[00:01.00]Hello world\n你好世界\n[00:05.00]Goodbye my friend\n再见朋友",
		}})
	}))
	t.Cleanup(lrcServer.Close)
	saveLyricsService(t, application, lrcServer.URL, "", "")
	neteaseFake := &fakeNeteaseLyrics{
		songs:  []map[string]any{neteaseSongEntry(42, "Song", "Artist", "Album", 200000)},
		lrc:    "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
		tlyric: "[00:01.00]不应该走到网易云\n[00:05.00]不应该走到网易云",
	}
	neteaseServer := neteaseFake.server(t)
	application.neteaseBases = map[string]string{"api": neteaseServer.URL}

	local := "[00:01.00]Hello world\n[00:05.00]Goodbye my friend"
	got := application.translateLyricsForScrapeWithDuration(context.Background(), local, "Artist", "Album", "Song", 200000)
	if aiCalls.Load() != 0 {
		t.Fatalf("verified LrcApi bilingual lyrics must skip AI, got %d AI calls", aiCalls.Load())
	}
	if lrcHits.Load() == 0 || neteaseFake.hits.Load() != 0 {
		t.Fatalf("LrcApi hits=%d netease hits=%d", lrcHits.Load(), neteaseFake.hits.Load())
	}
	for _, want := range []string{"[00:01.00]Hello world", "你好世界", "[00:05.00]Goodbye my friend", "再见朋友", lrc.LyricsAttributionText} {
		if !strings.Contains(got, want) {
			t.Fatalf("merged lyrics missing %q:\n%s", want, got)
		}
	}
}

func TestPreTranslatedLyricsRejectsVersionMismatchAndFallsBackToAI(t *testing.T) {
	cases := []struct {
		name             string
		localTitle       string
		candidateName    string
		candidateAlbum   string
		candidateDurMS   int
		targetDurMS      int64
		remoteLrc        string
		tlyric           string
		expectSkipAI     bool
		unexpectedOutput string
	}{
		{
			name: "live_candidate_vs_studio", localTitle: "Song",
			candidateName: "Song (Live)", candidateAlbum: "Album", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "[00:01.00]现成中文一\n[00:05.00]现成中文二", unexpectedOutput: "现成中文",
		},
		{
			name: "studio_candidate_vs_live_request", localTitle: "Song (Live)",
			candidateName: "Song", candidateAlbum: "Album", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "[00:01.00]现成中文一\n[00:05.00]现成中文二", unexpectedOutput: "现成中文",
		},
		{
			name: "remix_candidate", localTitle: "Song",
			candidateName: "Song (Remix)", candidateAlbum: "Album", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "[00:01.00]现成中文一\n[00:05.00]现成中文二", unexpectedOutput: "现成中文",
		},
		{
			name: "album_declares_live_version", localTitle: "Song",
			candidateName: "Song", candidateAlbum: "Live at Budokan", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "[00:01.00]现成中文一\n[00:05.00]现成中文二", unexpectedOutput: "现成中文",
		},
		{
			name: "duration_mismatch", localTitle: "Song",
			candidateName: "Song", candidateAlbum: "Album", candidateDurMS: 260000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "[00:01.00]现成中文一\n[00:05.00]现成中文二", unexpectedOutput: "现成中文",
		},
		{
			name: "lyrics_text_similarity_mismatch", localTitle: "Song",
			candidateName: "Song", candidateAlbum: "Album", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Completely different words here\n[00:09.00]Another unrelated sentence",
			tlyric:    "[00:01.00]现成中文一\n[00:09.00]现成中文二", unexpectedOutput: "现成中文",
		},
		{
			name: "lyrics_timeline_mismatch", localTitle: "Song",
			candidateName: "Song", candidateAlbum: "Album", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:15.00]Hello world\n[00:25.00]Goodbye my friend",
			tlyric:    "[00:15.00]现成中文一\n[00:25.00]现成中文二", unexpectedOutput: "现成中文",
		},
		{
			name: "no_tlyric_falls_back", localTitle: "Song",
			candidateName: "Song", candidateAlbum: "Album", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "", unexpectedOutput: "现成中文",
		},
		{
			name: "non_chinese_tlyric_falls_back", localTitle: "Song",
			candidateName: "Song", candidateAlbum: "Album", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "[00:01.00]Hello again\n[00:05.00]Goodbye translated", unexpectedOutput: "现成中文",
		},
		{
			name: "tv_size_candidate", localTitle: "Song",
			candidateName: "Song (TV Size)", candidateAlbum: "Album", candidateDurMS: 90000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "[00:01.00]现成中文一\n[00:05.00]现成中文二", unexpectedOutput: "现成中文",
		},
		{
			name: "acoustic_candidate", localTitle: "Song",
			candidateName: "Song (Acoustic)", candidateAlbum: "Album", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "[00:01.00]现成中文一\n[00:05.00]现成中文二", unexpectedOutput: "现成中文",
		},
		{
			name: "instrumental_candidate", localTitle: "Song",
			candidateName: "Song (Instrumental)", candidateAlbum: "Album", candidateDurMS: 200000, targetDurMS: 200000,
			remoteLrc: "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			tlyric:    "[00:01.00]现成中文一\n[00:05.00]现成中文二", unexpectedOutput: "现成中文",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			application, aiCalls := newAIWithCounter(t)
			fake := &fakeNeteaseLyrics{
				songs:  []map[string]any{neteaseSongEntry(42, tc.candidateName, "Artist", tc.candidateAlbum, tc.candidateDurMS)},
				lrc:    tc.remoteLrc,
				tlyric: tc.tlyric,
			}
			server := fake.server(t)
			application.neteaseBases = map[string]string{"api": server.URL}
			local := "[00:01.00]Hello world\n[00:05.00]Goodbye my friend"
			got := application.translateLyricsForScrapeWithDuration(context.Background(), local, "Artist", "Album", tc.localTitle, tc.targetDurMS)
			if aiCalls.Load() == 0 {
				t.Fatalf("expected fallback to AI after version validation rejection")
			}
			if strings.Contains(got, tc.unexpectedOutput) {
				t.Fatalf("rejected candidate translation leaked into result:\n%s", got)
			}
			if !strings.Contains(got, "AI译文") {
				t.Fatalf("expected AI translation in result:\n%s", got)
			}
		})
	}
}

func TestPreTranslatedLyricsLrcApiMismatchFallsBackToAI(t *testing.T) {
	application, aiCalls := newAIWithCounter(t)
	lrcServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jsonapi" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"id": 1, "title": "Song (Live)", "artist": "Artist", "album": "Album", "duration": 200,
				"lyrics": "[00:01.00]Hello world\n现成中文一\n[00:05.00]Goodbye my friend\n现成中文二",
			},
			{
				"id": 2, "title": "Song", "artist": "Artist", "album": "Album", "duration": 200,
				"lyrics": "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
			},
		})
	}))
	t.Cleanup(lrcServer.Close)
	saveLyricsService(t, application, lrcServer.URL, "", "")
	fake := &fakeNeteaseLyrics{}
	server := fake.server(t)
	application.neteaseBases = map[string]string{"api": server.URL}

	local := "[00:01.00]Hello world\n[00:05.00]Goodbye my friend"
	got := application.translateLyricsForScrapeWithDuration(context.Background(), local, "Artist", "Album", "Song", 200000)
	if aiCalls.Load() == 0 {
		t.Fatal("expected fallback to AI when LrcApi candidates lack a valid translated version")
	}
	if strings.Contains(got, "现成中文") || !strings.Contains(got, "AI译文") {
		t.Fatalf("unexpected fallback result:\n%s", got)
	}
}

func TestInstrumentalLyricsRemainTwoLinesWithPreTranslationLookup(t *testing.T) {
	application, aiCalls := newAIWithCounter(t)
	fake := &fakeNeteaseLyrics{
		songs:  []map[string]any{neteaseSongEntry(42, "Song (Instrumental)", "Artist", "Album", 200000)},
		lrc:    "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
		tlyric: "[00:01.00]纯音乐标题也不能套用翻译\n[00:05.00]纯音乐标题也不能套用翻译",
	}
	server := fake.server(t)
	application.neteaseBases = map[string]string{"api": server.URL}
	got := application.translateLyricsForScrapeWithDuration(context.Background(), lrc.InstrumentalLyricsText, "Artist", "Album", "Song (Instrumental)", 200000)
	if got != lrc.InstrumentalLyricsText {
		t.Fatalf("instrumental lyrics changed: %q", got)
	}
	if aiCalls.Load() != 0 || fake.hits.Load() != 0 {
		t.Fatalf("instrumental lyrics must not query AI or NetEase: ai=%d netease=%d", aiCalls.Load(), fake.hits.Load())
	}
	if got != "纯音乐,敬请欣赏\n- Presented by : MusicOps -" {
		t.Fatalf("unexpected instrumental template: %q", got)
	}
}

func TestFetchArtworkWithDurationUsesVerifiedPretranslatedLyrics(t *testing.T) {
	application, aiCalls := newAIWithCounter(t)
	fake := &fakeNeteaseLyrics{
		songs:  []map[string]any{neteaseSongEntry(42, "Song", "Artist", "Album", 200000)},
		lrc:    "[00:01.00]Hello world\n[00:05.00]Goodbye my friend",
		tlyric: "[00:01.00]你好世界\n[00:05.00]再见朋友",
	}
	server := fake.server(t)
	application.neteaseBases = map[string]string{"api": server.URL}
	lyricsBase := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/lyrics" {
			_, _ = w.Write([]byte("[00:01.00]Hello world\n[00:05.00]Goodbye my friend"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(lyricsBase.Close)
	saveLyricsService(t, application, lyricsBase.URL, "", "")

	got, cover, err := application.fetchArtworkContextWithDuration(context.Background(), "", "", "Artist", "Album", "Song", 200000)
	if err != nil {
		t.Fatal(err)
	}
	if len(cover) != 0 {
		t.Fatalf("unexpected cover bytes: %d", len(cover))
	}
	if aiCalls.Load() != 0 {
		t.Fatalf("verified pretranslated lyrics should skip AI, got %d calls", aiCalls.Load())
	}
	for _, want := range []string{"[00:01.00]Hello world", "你好世界", "[00:05.00]Goodbye my friend", "再见朋友", lrc.LyricsAttributionText} {
		if !strings.Contains(got, want) {
			t.Fatalf("fetchArtwork lyrics missing %q:\n%s", want, got)
		}
	}
}
