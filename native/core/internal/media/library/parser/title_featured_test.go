package parser

import (
	"slices"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

func TestParseFLACTitleFeaturedArtist(t *testing.T) {
	const title = "雲朵 (feat. 九維)"
	for _, tc := range []struct {
		name, tagArtist, wantArtist, wantFeatured string
	}{
		{"guest_from_title", "竇靖童", "竇靖童", "竇靖童 feat. 九維"},
		{"guest_already_in_tag", "竇靖童, 九維", "竇靖童, 九維", ""},
		{"no_artist_tag", "", "未知艺术家", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			comments := []string{"TITLE=" + title}
			var wantEvidence []metadata.ArtistTagEvidence
			if tc.tagArtist != "" {
				comments = append(comments, "ARTIST="+tc.tagArtist)
				wantEvidence = []metadata.ArtistTagEvidence{{Role: "track_artist", TagKey: "ARTIST", RawValue: tc.tagArtist, SourceKind: "flac_vorbis_comment"}}
			}
			observation := parseLyricsFixture(t, "track.flac", repairFLACComments(comments...))
			if observation.Title != title || observation.Artist != tc.wantArtist {
				t.Errorf("曲名与原艺人 = %q / %q，期望 %q / %q", observation.Title, observation.Artist, title, tc.wantArtist)
			}
			if inferred := observation.InferredFields["artist"]; inferred != (tc.tagArtist == "") {
				t.Errorf("艺人推断标记 = %t，ARTIST = %q", inferred, tc.tagArtist)
			}
			var featured string
			if observation.ScanTags != nil {
				featured = observation.ScanTags.TitleFeaturedArtist
			}
			if featured != tc.wantFeatured {
				t.Errorf("曲名补全署名 = %q，期望 %q", featured, tc.wantFeatured)
			}
			if !slices.Equal(observation.ArtistTagEvidence, wantEvidence) {
				t.Errorf("原始艺人标签证据 = %+v，期望 %+v", observation.ArtistTagEvidence, wantEvidence)
			}
		})
	}
}

func TestTitleFeaturedArtistCommonVersion(t *testing.T) {
	if CommonVersion != 11 {
		t.Errorf("CommonVersion = %d，期望 11", CommonVersion)
	}
}
