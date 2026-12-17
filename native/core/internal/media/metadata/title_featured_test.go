package metadata

import (
	"slices"
	"testing"
)

func TestTitleFeaturedArtists(t *testing.T) {
	for _, tc := range []struct {
		title string
		want  []string
	}{
		{"雲朵 (feat. 九維)", []string{"九維"}},
		{"Track [ft. X]", []string{"X"}},
		{"Track（feat. X）", []string{"X"}},
		{"Track (FEAT. X)", []string{"X"}},
		{"Chulx feat. Eladio Carrion", []string{"Eladio Carrion"}},
		{"Track ft. X", []string{"X"}},
		{"Track featuring X", []string{"X"}},
		{"Concerto (with Orchestra)", nil},
		{"Dancing with Myself", nil},
		{"Track (feat. A & B)", []string{"A & B"}},
		{"Track (featuring A, B)", []string{"A, B"}},
		{"Track (feat. A / B) [ft. A]", []string{"A", "B"}},
		{"Track (feat. )", nil},
		{"Track feat.X", nil},
		{"Track (Live)", nil},
	} {
		t.Run(tc.title, func(t *testing.T) {
			if got := TitleFeaturedArtists(tc.title); !slices.Equal(got, tc.want) {
				t.Errorf("曲名嘉宾 = %q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestMissingFeaturedArtists(t *testing.T) {
	for _, tc := range []struct {
		name, credit string
		guests, want []string
	}{
		{name: "no_guests", credit: "North"},
		{name: "empty_credit", guests: []string{"Lumen", "Willow"}, want: []string{"Lumen", "Willow"}},
		{
			name: "existing_names_in_explicit_credit", credit: "North / Harbor feat. Lumen",
			guests: []string{"Willow", "Lumen", "Cobalt", "Harbor"}, want: []string{"Willow", "Cobalt"},
		},
		{
			name: "existing_name_in_comma_credit", credit: "North, Lumen",
			guests: []string{"Lumen", "Willow"}, want: []string{"Willow"},
		},
		{
			name: "ampersand_credit_is_one_name", credit: "North feat. Lumen & Willow",
			guests: []string{"Lumen & Willow", "Willow"}, want: []string{"Willow"},
		},
		{name: "exact_spelling", credit: "North feat. Lumen", guests: []string{"lumen"}, want: []string{"lumen"}},
		{name: "all_present", credit: "North feat. Lumen", guests: []string{"Lumen"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MissingFeaturedArtists(tc.credit, tc.guests); !slices.Equal(got, tc.want) {
				t.Errorf("署名 %q 缺少的嘉宾 = %q，期望 %q", tc.credit, got, tc.want)
			}
		})
	}
}
