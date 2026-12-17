package similar

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

func addSimilarTrack(idx *Index, id, album, artist, title string, components ...float32) {
	var v sonic.Embedding
	copy(v[:], components)
	idx.Add(id, album, artist, title, &v, nil)
}

func selectSimilarTracks(t *testing.T, idx *Index, start Start, count int, seed uint64) []string {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 7))
	got, ok := idx.Select(start, count, rng.Float64)
	if !ok {
		t.Fatalf("起点没有可用向量：%+v", start)
	}
	return got
}

func TestSelectSimilarFromTrack(t *testing.T) {
	idx := NewIndex()
	addSimilarTrack(idx, "start", "album-a", "artist-a", "  MiXeD Song ", 1, 0)
	addSimilarTrack(idx, "duplicate-start", "album-b", "artist-a", "mixed\t\tSONG", 1, 0)
	addSimilarTrack(idx, "album-second", "album-a", "artist-b", "Second", 1, 0.1)
	addSimilarTrack(idx, "album-overflow", "album-a", "artist-c", "Third", 1, 0.2)
	addSimilarTrack(idx, "duet", "album-c", "artist-a", "A Duet", 1, 0.3)
	addSimilarTrack(idx, "duplicate-duet", "album-d", "artist-a", " a\u00a0duet ", 1, 0.4)
	addSimilarTrack(idx, "artist-third", "album-e", "artist-a", "Another Track", 1, 0.5)
	addSimilarTrack(idx, "artist-fourth", "album-f", "artist-a", "Fourth", 1, 0.6)
	addSimilarTrack(idx, "artist-overflow", "album-g", "artist-a", "Fifth", 1, 0.7)
	addSimilarTrack(idx, "same-title-other-artist", "album-h", "artist-d", "mixed song", 1, 0.8)

	want := []string{"start", "album-second", "duet", "artist-third", "artist-fourth", "same-title-other-artist"}
	got := selectSimilarTracks(t, idx, Start{Kind: "track", ID: "start"}, len(want), 42)
	if !slices.Equal(got, want) {
		t.Fatalf("曲目起点结果 = %v，期望 %v", got, want)
	}
}

func TestSelectSimilarFromAlbumAverage(t *testing.T) {
	idx := NewIndex()
	addSimilarTrack(idx, "first-seed", "start", "artist", "First", 1, 0)
	addSimilarTrack(idx, "second-seed", "start", "artist", "Second", 0, 1)
	addSimilarTrack(idx, "middle", "album-a", "artist-a", "Middle", 1, 1)
	addSimilarTrack(idx, "near-first", "album-b", "artist-b", "Near First", 1, 0.3)
	addSimilarTrack(idx, "first-only", "album-c", "artist-c", "First Only", 1, 0)
	addSimilarTrack(idx, "second-only", "album-d", "artist-d", "Second Only", 0, 1)

	want := []string{"middle", "near-first", "first-only", "second-only"}
	got := selectSimilarTracks(t, idx, Start{Kind: "album", ID: "start"}, 10, 42)
	if !slices.Equal(got, want) {
		t.Fatalf("专辑起点结果 = %v，期望 %v", got, want)
	}
}

func TestSelectSimilarFromArtistQuotas(t *testing.T) {
	idx := NewIndex()
	counts := map[string]int{"start": 11, "other": 5, "third": 5}
	artists := make(map[string]string)
	for _, artist := range []string{"start", "other", "third"} {
		for i := range counts[artist] {
			id := fmt.Sprintf("%s-%02d", artist, i)
			artists[id] = artist
			addSimilarTrack(idx, id, id, artist, id, 1, float32(i)*0.05)
		}
	}
	got := selectSimilarTracks(t, idx, Start{Kind: "artist", ID: "start"}, 30, 42)
	actual := make(map[string]int)
	for _, id := range got {
		actual[artists[id]]++
	}
	if len(got) != 18 || actual["start"] != 10 || actual["other"] != 4 || actual["third"] != 4 {
		t.Fatalf("艺人起点结果 = %v，艺人曲目数 = %v，期望本人 10、两位其他艺人各 4", got, actual)
	}
}

func TestSelectSimilarFromWeightedTracks(t *testing.T) {
	idx := NewIndex()
	start := Start{Exclude: []string{"excluded-best"}}
	for i, weight := range []float64{5, 4, 3, 2, 1} {
		seed := fmt.Sprintf("seed-%d", i+1)
		candidate := fmt.Sprintf("candidate-%d", 5-i)
		var basis sonic.Embedding
		basis[i] = 1
		idx.Add(seed, seed, seed, seed, &basis, nil)
		idx.Add(candidate, candidate, candidate, candidate, &basis, nil)
		start.Tracks = append(start.Tracks, WeightedTrack{ID: seed, Weight: weight})
		start.Exclude = append(start.Exclude, seed)
	}
	addSimilarTrack(idx, "blend", "blend", "blend", "Blend", 5, 4, 3, 2, 1)
	addSimilarTrack(idx, "excluded-best", "excluded", "excluded", "Excluded", 5, 4, 3, 2, 1)

	want := []string{"blend", "candidate-5", "candidate-4", "candidate-3", "candidate-2", "candidate-1"}
	got := selectSimilarTracks(t, idx, start, 10, 42)
	if !slices.Equal(got, want) {
		t.Fatalf("加权起点结果 = %v，期望 %v", got, want)
	}
}

func TestSelectSimilarWithAllowedCandidates(t *testing.T) {
	idx := NewIndex()
	addSimilarTrack(idx, "seed-x", "seed-x", "seed-x", "Seed X", 1, 0)
	addSimilarTrack(idx, "seed-y", "seed-y", "seed-y", "Seed Y", 0, 1)
	addSimilarTrack(idx, "x", "x", "x", "X", 1, 0)
	addSimilarTrack(idx, "y", "y", "y", "Y", 0, 1)
	addSimilarTrack(idx, "excluded", "excluded", "excluded", "Excluded", 1, 4)
	for _, tc := range []struct {
		name  string
		allow map[string]bool
		want  []string
	}{
		{"nil", nil, []string{"seed-y", "y", "seed-x", "x"}},
		{"empty", map[string]bool{}, nil},
		{"allow-and-exclude", map[string]bool{"x": true, "y": true, "excluded": true, "seed-y": false}, []string{"y", "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := Start{
				Tracks:  []WeightedTrack{{ID: "seed-x", Weight: 1}, {ID: "seed-y", Weight: 4}},
				Allow:   tc.allow,
				Exclude: []string{"excluded"},
			}
			got := selectSimilarTracks(t, idx, start, 10, 42)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("允许候选查询 = %v，期望 %v", got, tc.want)
			}
		})
	}
}

func TestSelectSimilarExcludesExplicitTrackStart(t *testing.T) {
	idx := NewIndex()
	addSimilarTrack(idx, "seed", "seed", "seed", "Seed", 1, 0)
	addSimilarTrack(idx, "candidate", "candidate", "candidate", "Candidate", 1, 1)
	start := Start{
		Kind: "track", ID: "seed",
		Allow:   map[string]bool{"seed": true, "candidate": true},
		Exclude: []string{"seed"},
	}
	if got := selectSimilarTracks(t, idx, start, 2, 42); !slices.Equal(got, []string{"candidate"}) {
		t.Fatalf("排除起点后的查询 = %v，期望只有 candidate", got)
	}
}

func TestSelectSimilarDiversity(t *testing.T) {
	idx := NewIndex()
	addSimilarTrack(idx, "start", "start", "start", "Start", 1, 0)
	all := []string{"start"}
	for rank := 1; rank <= 16; rank++ {
		id := fmt.Sprintf("rank-%02d", rank)
		album, artist := id, id
		if rank <= 2 {
			album = "shared-album"
		}
		if rank <= 4 {
			artist = "shared-artist"
		}
		addSimilarTrack(idx, id, album, artist, id, 1, float32(rank)*0.05)
		all = append(all, id)
	}
	addSimilarTrack(idx, "duplicate-start", "other-album", "start", " start ", 1, 0)
	addSimilarTrack(idx, "extra-album-track", "shared-album", "extra-artist", "Extra Album Track", 1, 0.12)
	addSimilarTrack(idx, "extra-artist-track", "extra-album", "shared-artist", "Extra Artist Track", 1, 0.22)
	start := Start{Kind: "track", ID: "start"}
	const count = 4
	first := selectSimilarTracks(t, idx, start, count, 42)
	repeat := selectSimilarTracks(t, idx, start, count, 42)
	second := selectSimilarTracks(t, idx, start, count, 43)
	if !slices.Equal(first, repeat) || slices.Equal(first, second) {
		t.Errorf("相同随机种子 = %v 与 %v，不同随机种子 = %v", first, repeat, second)
	}
	for _, got := range [][]string{first, second} {
		if len(got) != count || got[0] != "start" {
			t.Fatalf("应以起点开头并返回 %d 首，得到 %v", count, got)
		}
		lastRank := 0
		for _, id := range got[1:] {
			rank := slices.Index(all, id)
			if rank <= lastRank || rank > 3*count {
				t.Errorf("结果应从前 %d 名抽取并按相似度降序排列，得到 %v", 3*count, got)
				break
			}
			lastRank = rank
		}
	}
	if got := selectSimilarTracks(t, idx, start, 50, 42); !slices.Equal(got, all) {
		t.Errorf("可用曲目不足时应返回 %v，得到 %v", all, got)
	}
}

func TestSimilarInt8MatchesFloat32TopTen(t *testing.T) {
	for _, clustered := range []bool{false, true} {
		name := "random"
		if clustered {
			name = "clusters"
		}
		t.Run(name, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(42, 7))
			randomEmbedding := func() sonic.Embedding {
				var v sonic.Embedding
				for i := range v {
					v[i] = float32(rng.NormFloat64())
				}
				return v
			}
			query := randomEmbedding()
			idx := NewIndex()
			idx.Add("start", "start", "start", "start", &query, nil)
			centers := []sonic.Embedding{query, randomEmbedding(), randomEmbedding(), randomEmbedding()}
			const size = 120
			ids := make([]string, 0, size)
			scores := make(map[string]float32, size)
			for i := range size {
				v := randomEmbedding()
				if clustered {
					center := centers[i%len(centers)]
					spread := 0.15 + 0.035*float32(i/len(centers))
					for j := range v {
						v[j] = center[j] + spread*v[j]
					}
				}
				id := fmt.Sprintf("track-%03d", i)
				idx.Add(id, id, id, id, &v, nil)
				ids = append(ids, id)
				scores[id] = similarFloat32Cosine(&query, &v)
			}
			sort.Slice(ids, func(i, j int) bool { return scores[ids[i]] > scores[ids[j]] })
			start := Start{Kind: "track", ID: "start", OmitStart: true}
			got := selectSimilarTracks(t, idx, start, size, 42)
			if len(got) != size || !slices.Equal(got[:10], ids[:10]) {
				t.Fatalf("int8 前 10 名 = %v（共 %d 首），float32 前 10 名 = %v", got[:min(10, len(got))], len(got), ids[:10])
			}
		})
	}
}

func similarFloat32Cosine(a, b *sonic.Embedding) float32 {
	var dot, aa, bb float32
	for i := range a {
		dot += a[i] * b[i]
		aa += a[i] * a[i]
		bb += b[i] * b[i]
	}
	return dot / float32(math.Sqrt(float64(aa)*float64(bb)))
}
