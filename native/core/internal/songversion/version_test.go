package songversion

import (
	"reflect"
	"testing"
)

func TestTokensAvoidsSubstringFalsePositives(t *testing.T) {
	cases := map[string][]string{
		"Alive":                     nil,
		"Demons":                    nil,
		"Discover":                  nil,
		"Deliver":                   nil,
		"Song (Live)":               {"live"},
		"Song - TV Ver.-":           {"tv"},
		"Song (Remix Edit)":         {"edit", "remix"},
		"Alive (Live)":              {"live"},
		"DJ Got Us Fallin' In Love": nil,
		"Alive (DJ版)":               {"remix"},
	}
	for input, want := range cases {
		if got := Tokens(input); !reflect.DeepEqual(got, want) {
			t.Errorf("Tokens(%q) = %v, want %v", input, got, want)
		}
	}
}

func TestTokensRecognizesExtendedVocabulary(t *testing.T) {
	cases := map[string][]string{
		"Song (0.8x)":             {"speed:0.8x"},
		"Song (1.2x Sped Up)":     {"spedup", "speed:1.2x"},
		"Song (Acoustic Version)": {"acoustic"},
		"Song（伴奏）":                {"instrumental"},
		"Song（翻自 A）":              {"cover"},
		"Song（翻唱）":                {"cover"},
		"Song (Demo)":             {"demo"},
		"Song (TV Size)":          {"tv"},
		"Song (Anime Ver.)":       {"anime"},
		"Song (English Version)":  {"lang-en"},
		"Song (Piano Ver.)":       {"piano"},
		"Song (Radio Edit)":       {"edit", "radioedit"},
		"Song (Unplugged)":        {"acoustic"},
		"Song (Slowed + Reverb)":  {"reverb", "slowed"},
		"Song (Nightcore)":        {"nightcore"},
		"Song (Tribute)":          {"tribute"},
		"Song (Reverb)":           {"reverb"},
		"Song (Off Vocal)":        {"instrumental"},
		"Song（完整版）":               nil,
		"星光下的梦想(《喜羊羊与灰太狼》动画电影插曲)": nil,
	}
	for input, want := range cases {
		if got := Tokens(input); !reflect.DeepEqual(got, want) {
			t.Errorf("Tokens(%q) = %v, want %v", input, got, want)
		}
	}
}

func TestEqualIsStrictlyBidirectional(t *testing.T) {
	same := [][2]string{
		{"Song", "Song"},
		{"Song (Live)", "Song - Live"},
		{"Song (TV Ver.)", "Song (TV Size)"},
		{"触电 (完整版)", "觸電"},
	}
	for _, pair := range same {
		if !Equal(pair[0], pair[1]) {
			t.Errorf("Equal(%q, %q) = false, want true", pair[0], pair[1])
		}
	}
	diff := [][2]string{
		{"Song", "Song (Live)"},
		{"Song (Live)", "Song"},
		{"Song (Live)", "Song (Remix)"},
		{"Song (Live)", "Song (Acoustic)"},
		{"Song (TV Size)", "Song"},
		{"Song (0.8x)", "Song"},
		{"Song (Remix)", "Song (Remix Edit)"},
	}
	for _, pair := range diff {
		if !Conflict(pair[0], pair[1]) {
			t.Errorf("Conflict(%q, %q) = false, want true", pair[0], pair[1])
		}
	}
}

func TestAlbumConflictRejectsTranslatedAndCoverReleases(t *testing.T) {
	cases := []struct {
		expected string
		album    string
		conflict bool
	}{
		{"NIGHT DANCER", "NIGHT DANCER", false},
		{"NIGHT DANCER NIGHT DANCER", "NIGHT DANCER(粤语版)", true},
		{"NIGHT DANCER", "NIGHT DANCER (Cantonese Version)", true},
		{"Song (Live)", "Song (Live at Tokyo)", false},
		{"Song", "Song (Live at Tokyo)", true},
		{"Song", "Song (Remixes)", true},
		{"進撃の巨人 Original Soundtrack", "TVアニメ「進撃の巨人」オリジナルサウンドトラック", false},
		{"Song", "Song (English Version)", true},
	}
	for _, tc := range cases {
		if got := AlbumConflict(tc.expected, tc.album); got != tc.conflict {
			t.Errorf("AlbumConflict(%q, %q) = %v, want %v", tc.expected, tc.album, got, tc.conflict)
		}
	}
}

func TestLanguageTokensRecognizeShortQualifiers(t *testing.T) {
	cases := map[string]string{
		"歌曲（粤语）":             "lang-yue",
		"歌曲（国语）":             "lang-zh",
		"歌曲（普通话版）":           "lang-zh",
		"歌曲（日语）":             "lang-ja",
		"歌曲（韩语）":             "lang-ko",
		"歌曲（台语版）":            "lang-minnan",
		"歌曲（英文）":             "lang-en",
		"歌曲 Cantonese Cover": "lang-yue",
		"歌曲 (DJ版)":           "remix",
		"歌曲 (DJ Mix)":        "remix",
		"歌曲 (TVsize)":        "tv",
	}
	for input, want := range cases {
		tokens := Tokens(input)
		found := false
		for _, token := range tokens {
			if token == want {
				found = true
			}
		}
		if !found {
			t.Errorf("Tokens(%q) = %v, want token %q", input, tokens, want)
		}
	}
}

// A title that already contains a version word plus a parenthesized qualifier
// must not collapse to the same multiset as the bare version word.
func TestEqualPreservesRepeatedVersionQualifierCount(t *testing.T) {
	if !Conflict("Live Forever", "Live Forever (Live)") {
		t.Fatal("body word plus parenthesized live qualifier was treated as the same version")
	}
	if !Conflict("Remix", "Remix (Remix)") {
		t.Fatal("body word plus parenthesized remix qualifier was treated as the same version")
	}
	if Conflict("Live Forever", "Live Forever") {
		t.Fatal("identical titles conflicted")
	}
}

func TestTokensRecognizesChineseInstrumentalVariants(t *testing.T) {
	cases := []string{
		"某曲 (器乐)",
		"某曲 (器乐版)",
		"某曲 (器樂)",
		"某曲 (演奏版)",
		"某曲 (纯音乐版)",
		"某曲 (純音樂版)",
		"某曲 (乐器版)",
	}
	for _, input := range cases {
		got := Tokens(input)
		if !reflect.DeepEqual(got, []string{"instrumental"}) {
			t.Errorf("Tokens(%q) = %v, want [instrumental]", input, got)
		}
	}
}

func TestStripPromoAnnotationsBalancedNestedBracketsAndVersionProtection(t *testing.T) {
	strippedCases := map[string]string{
		"某曲 (《剧名 (第一季)》主题曲)":                 "某曲",
		"某曲（《剧名（上）》片尾曲）":                      "某曲",
		"某曲 【《电影 (2024)》宣传曲】":                 "某曲",
		"孤勇者 (《英雄联盟：双城之战》动画剧集中文主题曲)":          "孤勇者",
		"某曲 (《剧名 (第一季)》主题曲) (Live)":          "某曲 (Live)",
		"某曲 (TV动画《进击的巨人》片头曲)":                 "某曲",
	}
	for input, want := range strippedCases {
		if got := StripPromoAnnotations(input); got != want {
			t.Errorf("StripPromoAnnotations(%q) = %q, want %q", input, got, want)
		}
	}

	preservedCases := []string{
		"某曲 (电影《xxx》器乐主题曲)",
		"某曲 (《剧名 (第一季)》演奏版插曲)",
		"某曲 (电影《xxx》纯音乐版主题曲)",
		"Song (Movie OST Extended)",
		"Song (Movie OST Radio Edit)",
		"某曲 (电视剧《xxx》电台版主题曲)",
		"Song (Movie OST Edit)",
		"某曲 (游戏《xxx》铃声插曲)",
		"Song (Movie OST Ringtone)",
		"某曲 (电影《xxx》Piano Ver. 主题曲)",
		"某曲 (电影《xxx》Guitar Ver. 插曲)",
		"Song (电视剧《xxx》主题曲 0.8x)",
		"Song (电影插曲 1.2x)",
		"某曲 (电影《xxx》DJ 主题曲)",
		"某曲 (电视剧《xxx》粤语版主题曲)",
		"某曲 (动画《xxx》TV Size 片头曲)",
		"某曲 (电影《xxx》中文版主题曲)",
	}
	for _, input := range preservedCases {
		if got := StripPromoAnnotations(input); got != input {
			t.Errorf("StripPromoAnnotations(%q) = %q, want preserved unchanged", input, got)
		}
	}

	// 真实版本括号保留后，ConflictForStreaming 必须与原曲报冲突；纯宣发嵌套括号不冲突。
	if ConflictForStreaming("某曲", "某曲 (《剧名 (第一季)》主题曲)") {
		t.Fatal("nested promo bracket should not conflict with bare title")
	}
	for _, pair := range [][2]string{
		{"某曲", "某曲 (电影《xxx》器乐主题曲)"},
		{"某曲", "某曲 (《剧名 (第一季)》演奏版插曲)"},
		{"Song", "Song (Movie OST Extended)"},
		{"Song", "Song (Movie OST Radio Edit)"},
		{"Song", "Song (电视剧《xxx》主题曲 0.8x)"},
		{"Song", "Song (Movie OST Ringtone)"},
	} {
		if !ConflictForStreaming(pair[0], pair[1]) {
			t.Errorf("ConflictForStreaming(%q, %q) = false, want true", pair[0], pair[1])
		}
	}
}

func TestAlbumConflictAllowsOrdinaryLanguageAlbumAndBlocksExplicitVersions(t *testing.T) {
	allow := [][2]string{
		{"孤勇者", "双城之战 中文原声带"},
		{"晴天", "周杰伦 国语专辑"},
		{"大鱼", "大鱼海棠 (动画电影中文原声带)"},
		{"Song", "English Pop Hits 2024"},
		{"歌曲（粤语）", "歌曲(粤语版)"},
	}
	for _, pair := range allow {
		if AlbumConflict(pair[0], pair[1]) {
			t.Errorf("AlbumConflict(%q, %q) = true, want false", pair[0], pair[1])
		}
	}

	block := [][2]string{
		{"Song", "Song (中文版)"},
		{"Song", "Song (国语版)"},
		{"Song", "Song (English Ver.)"},
		{"Song", "Song (Japanese Version)"},
		{"NIGHT DANCER", "NIGHT DANCER(粤语版)"},
	}
	for _, pair := range block {
		if !AlbumConflict(pair[0], pair[1]) {
			t.Errorf("AlbumConflict(%q, %q) = false, want true", pair[0], pair[1])
		}
	}
}
