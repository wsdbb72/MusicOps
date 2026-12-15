package songversion

import (
	"reflect"
	"testing"
)

func TestTokensAvoidsSubstringFalsePositives(t *testing.T) {
	cases := map[string][]string{
		"Alive":             nil,
		"Demons":            nil,
		"Discover":          nil,
		"Deliver":           nil,
		"Song (Live)":       {"live"},
		"Song - TV Ver.-":   {"tv"},
		"Song (Remix Edit)": {"edit", "remix"},
		"Alive (Live)":      {"live"},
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
		"Song (Slowed + Reverb)":  {"slowed"},
		"Song (Nightcore)":        {"nightcore"},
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
