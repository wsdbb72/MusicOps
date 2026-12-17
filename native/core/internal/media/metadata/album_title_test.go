package metadata

import (
	"slices"
	"testing"
)

func TestAlbumDisplay(t *testing.T) {
	for _, tc := range []struct {
		name, title, edition string
		types                []string
		want                 string
	}{
		{"edition_and_type", "给你的歌 (Live Piano Session II) - Single", "Live Piano Session II", []string{"Single"}, "给你的歌"},
		{"matching_type_in_list", "X - Single", "", []string{"Album", "Single"}, "X"},
		{"missing_type", "X - Single", "", nil, "X - Single"},
		{"different_type", "X - Single", "", []string{"EP"}, "X - Single"},
		{"mini_ep", "X Mini-EP", "", []string{"EP"}, "X Mini-EP"},
		{"re_single", "X Re-Single", "", []string{"Single"}, "X Re-Single"},
		{"en_dash", "X – EP", "", []string{"EP"}, "X"},
		{"em_dash", "X —Single", "", []string{"Single"}, "X"},
		{"type_case_and_space", "X　- sINGLE ", "", []string{" single "}, "X"},
		{"edition_case_and_space", "X (Live　Piano  Session II)", "  live piano\tsession ii  ", nil, "X"},
		{"different_edition", "X (Live Piano Session II)", "Live Piano Session", nil, "X (Live Piano Session II)"},
		{"fullwidth_parentheses", "X（豪华版）", "豪华版", nil, "X"},
		{"square_brackets", "X [Deluxe Edition]", "Deluxe Edition", nil, "X"},
		{"fullwidth_square_brackets", "X［豪华版］", "豪华版", nil, "X"},
		{"nested_brackets", "X (Live [Session (II)])", "Live [Session (II)]", nil, "X"},
		{"last_bracket_only", "X (Live) (Live)", "Live", nil, "X (Live)"},
		{"middle_bracket", "X (Deluxe Edition) Y", "Deluxe Edition", nil, "X (Deluxe Edition) Y"},
		{"leading_lenticular_bracket", "【豪华版】X", "豪华版", nil, "【豪华版】X"},
		{"mismatched_brackets", "X (Deluxe Edition]", "Deluxe Edition", nil, "X (Deluxe Edition]"},
		{"empty_after_stripping", "(Live) - Single", "Live", []string{"Single"}, "(Live) - Single"},
		{"punctuation_after_stripping", "… (Live) - Single", "Live", []string{"Single"}, "… (Live) - Single"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireAlbumDisplay(t, tc.title, tc.edition, tc.types, false, tc.want, tc.edition, tc.types)
		})
	}
}

func TestAlbumDisplayFallback(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		edition     string
		types       []string
		allow       bool
		want        string
		wantEdition string
		wantTypes   []string
	}{
		{"instrumental_edition_and_single", "X (Instrumental Edition) - Single", "", nil, true, "X", "Instrumental Edition", []string{"Single"}},
		{"anime_ver", "X (アニメver.)", "", nil, true, "X", "アニメver.", nil},
		{"deluxe_chinese", "X（豪华版）", "", nil, true, "X", "豪华版", nil},
		{"live_at_venue_and_ep", "X [Live at X] – EP", "", nil, true, "X", "Live at X", []string{"EP"}},
		{"taylors_version", "X (Taylor's Version)", "", nil, true, "X", "Taylor's Version", nil},
		{"season", "X (Season 3)", "", nil, true, "X (Season 3)", "", nil},
		{"featured_artist", "X (feat. X)", "", nil, true, "X (feat. X)", "", nil},
		{"chinese_word_fragment", "X (版本)", "", nil, true, "X (版本)", "", nil},
		{"english_word_fragment", "X (Deliverance)", "", nil, true, "X (Deliverance)", "", nil},
		{"keep_existing_edition", "X (Live at X) - EP", "Studio Edition", nil, true, "X (Live at X)", "Studio Edition", []string{"EP"}},
		{"keep_existing_type", "X - Single", "", []string{"Album"}, true, "X - Single", "", []string{"Album"}},
		{"edition_fallback_with_existing_type", "X (Instrumental Edition) - Single", "", []string{"Single"}, true, "X", "Instrumental Edition", []string{"Single"}},
		{"disabled_edition_fallback", "X (Instrumental Edition) - Single", "", []string{"Single"}, false, "X (Instrumental Edition)", "", []string{"Single"}},
		{"disabled_type_fallback", "X - Single", "", nil, false, "X - Single", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireAlbumDisplay(t, tc.title, tc.edition, tc.types, tc.allow, tc.want, tc.wantEdition, tc.wantTypes)
		})
	}
}

func requireAlbumDisplay(t *testing.T, title, edition string, types []string, allowFallback bool, wantTitle, wantEdition string, wantTypes []string) {
	t.Helper()
	var inputEdition *string
	if edition != "" {
		inputEdition = &edition
	}
	gotTitle, gotEdition, gotTypes := AlbumDisplay(title, inputEdition, types, allowFallback)
	if gotTitle != wantTitle {
		t.Errorf("显示名为 %q，期望 %q", gotTitle, wantTitle)
	}
	if gotEdition == nil {
		if wantEdition != "" {
			t.Errorf("版本说明为空，期望 %q", wantEdition)
		}
	} else if wantEdition == "" || *gotEdition != wantEdition {
		t.Errorf("版本说明为 %q，期望 %q", *gotEdition, wantEdition)
	}
	if !slices.Equal(gotTypes, wantTypes) {
		t.Errorf("专辑类型为 %q，期望 %q", gotTypes, wantTypes)
	}
}
