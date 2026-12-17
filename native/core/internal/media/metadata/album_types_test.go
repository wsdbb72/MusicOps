package metadata

import (
	"slices"
	"testing"
)

func TestNormalizeAlbumTypesDirect(t *testing.T) {
	for _, tc := range []struct {
		name        string
		input, want []string
		valid       bool
	}{
		{"no_types", nil, nil, true},
		{"keep_known_types_with_unknown_word", []string{"EP", "unlisted", "DJ-mix"}, []string{"EP", "DJ-mix"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, valid := NormalizeAlbumTypes(tc.input)
			if !slices.Equal(got, tc.want) || valid != tc.valid {
				t.Errorf("规范化 %q 得到 (%q, %t)，期望 (%q, %t)", tc.input, got, valid, tc.want, tc.valid)
			}
		})
	}
}
