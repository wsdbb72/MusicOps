package metadata

import "testing"

func TestParseLyricsLanguageTags(t *testing.T) {
	for _, tc := range []struct {
		name, raw, kind, language, text string
	}{
		{"first_recognized_language", "[lang:???]\n[La:ja-JP]\n[lang:en]\n[00:02.00]夜が明ける", LyricsKindSynced, "jpn", "夜が明ける"},
		{"plain_lyrics_language", "[LANG:fr-CA]\nLe ciel est clair", LyricsKindPlain, "fra", "Le ciel est clair"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseLyrics(tc.raw)
			if !ok || got.Kind != tc.kind || got.Source != LyricsSourceEmbedded || got.Language != tc.language || len(got.Lines) != 1 || got.Lines[0].Text != tc.text {
				t.Errorf("解析歌词得到 (%+v, %t)，期望形态 %q、来源 embedded、语言 %q 和一行 %q", got, ok, tc.kind, tc.language, tc.text)
			}
		})
	}
}
