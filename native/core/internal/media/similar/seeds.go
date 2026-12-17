package similar

import (
	"math"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

// Seed 是一个独立的加权起点；专辑、艺人先在自己的向量集合内取中心。
type Seed struct {
	Type   string   `json:"type"`
	ID     string   `json:"id"`
	Weight *float64 `json:"weight,omitempty"`
}

func (s Seed) weight() float64 {
	if s.Weight == nil {
		return 1
	}
	return *s.Weight
}

// SeededTracks 按混合种子计算中心向量并选出相似曲目。
func (idx *Index) SeededTracks(seeds []Seed, allow map[string]bool, exclude []string, count int, random func() float64) ([]string, int, bool) {
	if idx == nil || len(seeds) == 0 {
		return nil, 0, false
	}
	var maxWeight float64
	for _, seed := range seeds {
		maxWeight = max(maxWeight, seed.weight())
	}
	if maxWeight <= 0 {
		return nil, 0, false
	}
	start := Start{Allow: allow, Exclude: append([]string(nil), exclude...), OmitStart: true}
	seedAlbums := map[string]bool{}
	var sum [sonic.EmbeddingDim]float64
	for _, seed := range seeds {
		v, ok := idx.seed(Start{Kind: seed.Type, ID: seed.ID})
		if !ok {
			return nil, 0, false
		}
		w := seed.weight()
		for i, x := range v.values {
			sum[i] += float64(x) * v.invNorm * (w / maxWeight)
		}
		switch seed.Type {
		case "track":
			start.Exclude = append(start.Exclude, seed.ID)
		case "album":
			seedAlbums[seed.ID] = true
		}
		if len(seeds) == 1 {
			start.Kind, start.ID = seed.Type, seed.ID
		}
	}
	// 先按峰值缩放，避免非常小的种子权重在转为 float32 时丢失。
	var peak float64
	for _, x := range sum {
		peak = max(peak, math.Abs(x))
	}
	var raw sonic.Embedding
	if peak > 0 {
		for i, x := range sum {
			raw[i] = float32(x / peak)
		}
	}
	v := quantize(&raw)
	tracks, n := idx.selectWithSeed(start, count, random, &v, seedAlbums)
	return tracks, n, true
}
