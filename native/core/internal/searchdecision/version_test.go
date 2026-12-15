package searchdecision

import "testing"

func TestTitlesConflictBidirectionalVersionTokens(t *testing.T) {
	cases := []struct {
		observed string
		expected string
		want     bool
	}{
		{"Song (Live)", "Song", true},
		{"Song", "Song (Live)", true},
		{"Song (伴奏)", "Song", true},
		{"Song", "Song (Sped Up)", true},
		{"Song (Live)", "Song (Live)", false},
		{"Alive", "Alive", false},
		{"Album (Remastered)", "Album", true},
		{"Live in Tokyo", "Live in Tokyo", false},
	}
	for _, tc := range cases {
		if got := TitlesConflict(tc.observed, tc.expected); got != tc.want {
			t.Fatalf("TitlesConflict(%q,%q)=%v want %v", tc.observed, tc.expected, got, tc.want)
		}
	}
}
