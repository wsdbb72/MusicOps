package app

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func TestTranslateLyricsForScrapeAddsBilingualLines(t *testing.T) {
	numbered := regexp.MustCompile(`(?m)^(\d+)\| `)
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		prompt := userPromptFromAIRequest(r)
		matches := numbered.FindAllStringSubmatch(prompt, -1)
		lines := make([]string, 0, len(matches))
		for i := range matches {
			lines = append(lines, strings.TrimSpace(matches[i][1])+"| 中文译文"+matches[i][1])
		}
		writeAIResponsesOutput(w, strings.Join(lines, "\n"))
	}))
	original := "[ti:Song]\n[00:01.00]Hello world\n[00:05.50]Goodbye my friend"
	translated := application.translateLyricsForScrape(context.Background(), original, "Artist", "Album", "Song")
	if translated == original {
		t.Fatal("expected foreign lyrics to be translated")
	}
	for _, want := range []string{"[ti:Song]", "[00:01.00]Hello world", "\n中文译文1\n", "[00:05.50]Goodbye my friend", "\n中文译文2"} {
		if !strings.Contains(translated, want) {
			t.Fatalf("translated lyrics missing %q:\n%s", want, translated)
		}
	}
	if strings.Contains(translated, "[00:01.00]中文译文1") {
		t.Fatalf("translation should be an untimed continuation line:\n%s", translated)
	}
	again := application.translateLyricsForScrape(context.Background(), translated, "Artist", "Album", "Song")
	if again != translated {
		t.Fatalf("bilingual lyrics were translated twice:\n%s", again)
	}
	chinese := "[00:01.00]这是一首中文歌\n[00:05.00]不需要再翻译"
	if got := application.translateLyricsForScrape(context.Background(), chinese, "Artist", "Album", "Song"); got != chinese {
		t.Fatalf("Chinese lyrics changed: %q", got)
	}
	credits := "[00:00.00]作曲 : Someone\n[00:03.00]Hello world"
	creditResult := application.translateLyricsForScrape(context.Background(), credits, "Artist", "Album", "Song")
	if !strings.Contains(creditResult, "作曲 : Someone") {
		t.Fatalf("composer credit was translated: %q", creditResult)
	}
}

func TestTranslateLyricsForScrapeWithoutAILeavesOriginal(t *testing.T) {
	application := newApp(t)
	original := "[00:01.00]Hello world"
	if got := application.translateLyricsForScrape(context.Background(), original, "Artist", "Album", "Song"); got != original {
		t.Fatalf("unconfigured AI changed lyrics: %q", got)
	}
}

func TestTranslateMetadataText(t *testing.T) {
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		writeAIResponsesOutput(w, "这是一位歌手的简体中文简介。")
	}))
	got := application.translateMetadataText(context.Background(), "This artist is a famous singer from Japan.", "音乐艺人简介", "")
	if got != "这是一位歌手的简体中文简介。" {
		t.Fatalf("metadata translation=%q", got)
	}
	if zh := application.translateMetadataText(context.Background(), "这是一段已经是中文的真诚简介。", "", ""); zh != "" {
		t.Fatalf("Chinese metadata was translated again: %q", zh)
	}
}
