package similar

import (
	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
	"testing"
)

func TestRecommendationMainGenre(t *testing.T) {
	idx := NewIndex()
	var tags sonic.Tags
	tags[5], tags[2], tags[sonic.GenreCount] = 0.7, 0.5, 1
	var v sonic.Embedding
	v[1] = 1
	idx.Add("tagged", "a", "b", "c", &v, &tags)
	idx.Add("pending", "a", "b", "d", &v, nil)
	keys := sonic.TagKeys()
	view := RecommendationIndex{idx}
	view.EachTrack(func(id TrackIdentity, s SoundTrack) {
		want := ""
		if id.ID == "tagged" {
			want = keys[5]
		}
		if got := s.MainGenre(); got != want {
			t.Errorf("%s 的主流派为 %s，期望 %s", id.ID, got, want)
		}
	})
}
