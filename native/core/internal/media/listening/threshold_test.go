package listening

import "testing"

func TestThresholdAndMeetsThreshold(t *testing.T) {
	cases := []struct {
		duration  float64
		threshold float64
	}{
		{0, 240},
		{-5, 240},
		{100, 50},
		{480, 240},
		{481, 240},
		{600, 240},
	}
	for _, tc := range cases {
		if got := Threshold(tc.duration); got != tc.threshold {
			t.Errorf("Threshold(%v) = %v, want %v", tc.duration, got, tc.threshold)
		}
	}
	if !MeetsThreshold(100, 49) {
		t.Fatal("50 - 1 tolerance should qualify 49s")
	}
	if MeetsThreshold(100, 48.9) {
		t.Fatal("48.9s should not qualify a 100s track")
	}
	if !MeetsThreshold(0, 1) || !MeetsThreshold(0, 86400) {
		t.Fatal("unknown duration only relies on numeric validity")
	}
	if ValidPlayedSeconds(0) || ValidPlayedSeconds(-1) || ValidPlayedSeconds(86401) {
		t.Fatal("out-of-range played seconds must be rejected")
	}
	if !ValidPlayedSeconds(1) || !ValidPlayedSeconds(86400) {
		t.Fatal("valid boundary played seconds must be accepted")
	}
}
