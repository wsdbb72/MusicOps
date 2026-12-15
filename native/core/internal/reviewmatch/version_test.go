package reviewmatch

import "testing"

func TestVersionQualifiersBeyondLegacyEditionList(t *testing.T) {
	cases := []struct {
		name     string
		expected string
		hit      Hit
		want     bool
	}{
		{"acoustic conflict", "Song", Hit{Title: "Song", Edition: "Acoustic"}, false},
		{"both acoustic", "Song (Acoustic)", Hit{Title: "Song (Acoustic)"}, true},
		{"instrumental chinese", "Song", Hit{Title: "Song (伴奏)"}, false},
		{"alive is not live", "Alive", Hit{Title: "Alive"}, true},
		{"remaster still normalized", "Album", Hit{Title: "Album", Edition: "Remastered"}, true},
		{"sped up conflict", "Song", Hit{Title: "Song (Sped Up)"}, false},
	}
	for _, tc := range cases {
		if got := Compare(tc.expected, "", tc.hit).Pass; got != tc.want {
			t.Fatalf("%s: Pass=%v want %v", tc.name, got, tc.want)
		}
	}
}
