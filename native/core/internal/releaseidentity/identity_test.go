package releaseidentity

import "testing"

func TestDeluxeAlbumEditionDoesNotConflictWithTrackTitle(t *testing.T) {
	query := Query{
		Album: "Thriller (Deluxe Edition)", Title: "Billie Jean", Artists: []string{"Michael Jackson"},
		Duration: 294, HasDuration: true,
	}
	obs := &Observation{
		Source: "fixture", Kind: "catalog", ReleaseID: "rel-thriller-deluxe",
		Album: "Thriller (Deluxe Edition)", Artists: []string{"Michael Jackson"}, TracklistComplete: true,
		Tracks: []Track{{Title: "Billie Jean", Artists: []string{"Michael Jackson"}, Duration: 294, HasDuration: true}},
	}
	result := classify(query, obs)
	if !result.IdentityConfirmed || result.Status != "confirmed" {
		t.Fatalf("deluxe album track was rejected: %+v", result)
	}
}

func TestTrackVersionComparesMatchedTrackTitle(t *testing.T) {
	query := trackQuery("So What (Live)", 562)
	result := classify(query, ptr(studioObservation()))
	if result.Status != "conflict" || result.Reason != "edition_or_release_conflict" {
		t.Fatalf("live query against studio track = %+v", result)
	}
}
