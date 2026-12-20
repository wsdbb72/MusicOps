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
