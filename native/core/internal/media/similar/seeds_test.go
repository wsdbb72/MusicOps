package similar

import (
	"math"
	"testing"
)

// 合成专辑和艺人的种子中心时，每首曲目按单位向量参与。
func TestAlbumAndArtistSeedDirections(t *testing.T) {
	idx := NewIndex()
	addSimilarTrack(idx, "first", "album", "artist", "First", 1, 0)
	addSimilarTrack(idx, "second", "album", "artist", "Second", 0, 10)
	addSimilarTrack(idx, "other", "other-album", "other-artist", "Other", 0, -1)
	for _, kind := range []string{"album", "artist"} {
		v, ok := idx.seed(Start{Kind: kind, ID: kind})
		if !ok {
			t.Fatalf("找不到 %s 种子", kind)
		}
		for i := range 2 {
			if got := float64(v.values[i]) * v.invNorm; math.Abs(got-math.Sqrt(0.5)) > 1e-6 {
				t.Errorf("%s 中心第 %d 维为 %g", kind, i, got)
			}
		}
	}
}
