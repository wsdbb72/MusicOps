package app

import "testing"

// Issue #13 P2: the missing tracks were sliced from trackIds by the number of
// parsed rows, which asks for the wrong songs once one entry is skipped.
func TestMissingNeteaseTrackIDsMatchesByID(t *testing.T) {
	ids := []int{11, 22, 33, 44}
	tracks := []playlistTrack{
		{NeteaseSongID: 11},
		{NeteaseSongID: 33},
		{NeteaseSongID: 44},
	}
	missing := missingNeteaseTrackIDs(ids, tracks)
	if len(missing) != 1 || missing[0] != 22 {
		t.Fatalf("missing = %v, want [22]", missing)
	}

	// Nothing missing: do not fetch details again.
	complete := []playlistTrack{{NeteaseSongID: 11}, {NeteaseSongID: 22}, {NeteaseSongID: 33}, {NeteaseSongID: 44}}
	if got := missingNeteaseTrackIDs(ids, complete); len(got) != 0 {
		t.Fatalf("complete playlist reported %v as missing", got)
	}

	// Rows without ids keep the old count heuristic.
	anonymous := []playlistTrack{{Title: "a"}, {Title: "b"}}
	if got := missingNeteaseTrackIDs(ids, anonymous); len(got) != 2 || got[0] != 33 || got[1] != 44 {
		t.Fatalf("anonymous fallback = %v, want [33 44]", got)
	}

	// More ids than tracks, all tracks already known: only the unknown remain.
	if got := missingNeteaseTrackIDs([]int{11, 22}, []playlistTrack{{NeteaseSongID: 11}}); len(got) != 1 || got[0] != 22 {
		t.Fatalf("partial = %v, want [22]", got)
	}
}
