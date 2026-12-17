package similar

import "github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"

// RecommendationIndex 对一次索引快照只提供只读访问。
type RecommendationIndex struct{ index *Index }

// NewRecommendationIndex 包装一个只读推荐视图。
func NewRecommendationIndex(idx *Index) *RecommendationIndex {
	if idx == nil {
		idx = NewIndex()
	}
	return &RecommendationIndex{index: idx}
}

// SoundTrack 只读引用一次发布的量化向量；不向调用方暴露可写切片。
type SoundTrack struct{ t *track }

func (s SoundTrack) AddTo(sum *Center, weight float64) {
	factor := weight * s.t.invNorm
	for i, v := range s.t.values {
		sum[i] += factor * float64(v)
	}
}

func (s SoundTrack) Cosine(center *Center) float64 {
	var dot float64
	for i, v := range s.t.values {
		dot += float64(v) * center[i]
	}
	return dot * s.t.invNorm
}

type Center [sonic.EmbeddingDim]float64

type TrackIdentity struct{ ID, Album, Artist, Title string }

func (idx *RecommendationIndex) EachTrack(visit func(TrackIdentity, SoundTrack)) {
	if idx == nil || idx.index == nil {
		return
	}
	for _, t := range idx.index.tracks {
		visit(TrackIdentity{t.id, t.album, t.artist, t.title}, SoundTrack{t})
	}
}

// MainGenre 只在冷启动分层时读取当前版本的流派标签。
func (s SoundTrack) MainGenre() string {
	if s.t.tags == nil {
		return ""
	}
	best := 0
	for i := 1; i < sonic.GenreCount; i++ {
		if s.t.tags[i] > s.t.tags[best] {
			best = i
		}
	}
	return tagKeys[best]
}
