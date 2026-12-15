package app

import "testing"

func TestExternalCoverMatchingAllowsUnknownSongDuration(t *testing.T) {
	song := &neteaseSong{Name: "Song", Artists: []string{"Artist"}}
	candidates := []externalCoverCandidate{
		{URL: "https://is1-ssl.mzstatic.com/other-artist.jpg", Title: "Song", Artist: "Other Artist", DurationMS: 200000},
		{URL: "https://is1-ssl.mzstatic.com/wrong-title.jpg", Title: "Other Song", Artist: "Artist", DurationMS: 200000},
		{URL: "https://is1-ssl.mzstatic.com/match.jpg", Title: "Song", Artist: "Artist", DurationMS: 200000},
	}
	got := matchExternalCoverCandidates(song, candidates)
	if len(got) != 1 || got[0].URL != "https://is1-ssl.mzstatic.com/match.jpg" {
		t.Fatalf("matches=%+v", got)
	}
}

func TestExternalCoverMatchingFiltersDurationOnlyWhenBothKnown(t *testing.T) {
	song := &neteaseSong{Name: "Song", Artists: []string{"Artist"}, DurationMS: 200000}
	candidates := []externalCoverCandidate{
		{URL: "https://is1-ssl.mzstatic.com/far.jpg", Title: "Song", Artist: "Artist", DurationMS: 230000},
		{URL: "https://is1-ssl.mzstatic.com/unknown.jpg", Title: "Song", Artist: "Artist", DurationMS: 0},
		{URL: "https://is1-ssl.mzstatic.com/close.jpg", Title: "Song", Artist: "Artist", DurationMS: 202000},
	}
	got := matchExternalCoverCandidates(song, candidates)
	if len(got) != 2 {
		t.Fatalf("matches=%+v", got)
	}
	// 已知且在容差内的候选排在未知时长候选之前。
	if got[0].URL != "https://is1-ssl.mzstatic.com/close.jpg" || got[1].URL != "https://is1-ssl.mzstatic.com/unknown.jpg" {
		t.Fatalf("order=%+v", got)
	}
}
