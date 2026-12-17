// Package similar 按曲目的声音向量发现相似曲目。
package similar

import (
	"math"
	"sort"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/text/width"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

type vector struct {
	values  [sonic.EmbeddingDim]int8
	invNorm float64
}

func quantize(raw *sonic.Embedding) vector {
	var peak float64
	for _, x := range raw {
		peak = max(peak, math.Abs(float64(x)))
	}
	var v vector
	if peak == 0 {
		return v
	}
	// L2 归一化的因子在随后除以本向量峰值时约掉；保存量化向量的逆范数用于余弦与加权平均。
	var squares int32
	for i, x := range raw {
		q := int8(math.Round(float64(x) * 127 / peak))
		v.values[i] = q
		squares += int32(q) * int32(q)
	}
	if squares > 0 {
		v.invNorm = 1 / math.Sqrt(float64(squares))
	}
	return v
}

type track struct {
	id, album, artist, title string
	analyzedAt               time.Time
	rowVersion               string
	tags                     *[sonic.TagCount]uint8
	vector
}

type Index struct {
	tracks []*track
	byID   map[string]*track
}

func NewIndex() *Index { return &Index{byID: make(map[string]*track)} }

// Clone 返回一个独立的索引副本，副本中的曲目记录也各自独立。
// 发布后不再修改旧索引，使读请求可以在无锁状态下安全使用旧快照。
func (idx *Index) Clone() *Index {
	if idx == nil {
		return NewIndex()
	}
	clone := &Index{
		tracks: make([]*track, 0, len(idx.tracks)),
		byID:   make(map[string]*track, len(idx.byID)),
	}
	for _, track := range idx.tracks {
		if track == nil {
			continue
		}
		copied := *track
		if track.tags != nil {
			tags := *track.tags
			copied.tags = &tags
		}
		clone.tracks = append(clone.tracks, &copied)
		clone.byID[copied.id] = &copied
	}
	return clone
}

func TitleKey(title string) string {
	return strings.ToLower(strings.Join(strings.Fields(norm.NFC.String(width.Fold.String(title))), " "))
}

// Add 在索引发布前装入一首曲目。全半角折叠后再组合片假名的浊音。
func (idx *Index) Add(id, album, artist, title string, raw *sonic.Embedding, tags *sonic.Tags) {
	key := TitleKey(title)
	t := &track{id: id, album: album, artist: artist, title: key}
	t.setVector(raw, tags)
	idx.tracks = append(idx.tracks, t)
	idx.byID[id] = t
}

// Upsert 在已有同 ID 曲目时原地更新字段与向量，避免重复条目；否则追加。
func (idx *Index) Upsert(id, album, artist, title string, raw *sonic.Embedding, tags *sonic.Tags) {
	if t := idx.byID[id]; t != nil {
		t.album, t.artist, t.title = album, artist, TitleKey(title)
		t.setVector(raw, tags)
		return
	}
	idx.Add(id, album, artist, title, raw, tags)
}

// Remove 删除指定 ID 的曲目；不存在或索引为空时返回 false。
func (idx *Index) Remove(id string) bool {
	t := idx.byID[id]
	if t == nil {
		return false
	}
	delete(idx.byID, id)
	for i, candidate := range idx.tracks {
		if candidate == t {
			idx.tracks = append(idx.tracks[:i], idx.tracks[i+1:]...)
			break
		}
	}
	return true
}

func (t *track) setVector(raw *sonic.Embedding, tags *sonic.Tags) {
	t.vector = quantize(raw)
	t.tags = nil
	if tags != nil {
		t.tags = new([sonic.TagCount]uint8)
		for i, score := range tags {
			t.tags[i] = uint8(score*255 + 0.5)
		}
	}
}

type WeightedTrack struct {
	ID     string
	Weight float64
}

type Start struct {
	Kind, ID  string
	Tracks    []WeightedTrack
	Exclude   []string
	OmitStart bool
	// Allow 为 nil 时使用全部候选；空集合表示没有允许的候选。
	Allow map[string]bool
}

func (idx *Index) seed(start Start) (*vector, bool) {
	if start.Kind == "track" {
		t := idx.byID[start.ID]
		if t == nil {
			return nil, false
		}
		return &t.vector, true
	}
	var sum sonic.Embedding
	found := false
	add := func(t *track, w float64) {
		found = true
		factor := w * t.invNorm
		for i, x := range t.values {
			sum[i] += float32(float64(x) * factor)
		}
	}
	if len(start.Tracks) > 0 {
		for _, s := range start.Tracks {
			if t := idx.byID[s.ID]; t != nil && s.Weight > 0 {
				add(t, s.Weight)
			}
		}
	} else {
		for _, t := range idx.tracks {
			if start.Kind == "album" && t.album == start.ID || start.Kind == "artist" && t.artist == start.ID {
				add(t, 1)
			}
		}
	}
	v := quantize(&sum)
	return &v, found
}

type candidate struct {
	t     *track
	score float64
}

// Select 从满足去重和配额的前 3×count 首里按相似度无放回抽样。返回值标明起点有可用向量。
func (idx *Index) Select(start Start, count int, random func() float64) ([]string, bool) {
	seed, ok := idx.seed(start)
	if !ok {
		return nil, false
	}
	ids, _ := idx.selectWithSeed(start, count, random, seed, nil)
	return ids, true
}

// selectWithSeed 同时计数抽样前允许的候选；混合种子专辑沿用单专辑起点的排除规则。
func (idx *Index) selectWithSeed(start Start, count int, random func() float64, seed *vector, seedAlbums map[string]bool) ([]string, int) {
	out := make([]string, 0, count)
	if count == 0 {
		return out, len(out)
	}
	excluded := make(map[string]bool, len(start.Exclude))
	for _, id := range start.Exclude {
		excluded[id] = true
	}
	titles := map[[2]string]bool{}
	albums, artists := map[string]int{}, map[string]int{}
	reserve := func(t *track) {
		titles[[2]string{t.artist, t.title}] = true
		albums[t.album]++
		artists[t.artist]++
	}
	if start.Kind == "track" {
		t := idx.byID[start.ID]
		// 即使协议省略起点，也排除它的同名版本。
		titles[[2]string{t.artist, t.title}] = true
		if !start.OmitStart && !excluded[t.id] && (start.Allow == nil || start.Allow[t.id]) {
			reserve(t)
			out = append(out, t.id)
		}
		excluded[t.id] = true
	}
	needed := count - len(out)
	if needed == 0 {
		return out, len(out)
	}
	ranked := make([]candidate, 0, len(idx.tracks))
	for _, t := range idx.tracks {
		if (start.Allow != nil && !start.Allow[t.id]) || excluded[t.id] || seedAlbums[t.album] || start.Kind == "album" && t.album == start.ID {
			continue
		}
		var dot int32
		for i := range seed.values {
			dot += int32(seed.values[i]) * int32(t.values[i])
		}
		ranked = append(ranked, candidate{t, float64(dot) * seed.invNorm * t.invNorm})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score == ranked[j].score {
			return ranked[i].t.id < ranked[j].t.id
		}
		return ranked[i].score > ranked[j].score
	})
	matchedCount := len(ranked) + len(out)
	pool := ranked[:0]
	for _, c := range ranked {
		t := c.t
		limit := 4
		if start.Kind == "artist" && t.artist == start.ID {
			limit = 10
		}
		if titles[[2]string{t.artist, t.title}] || albums[t.album] >= 2 || artists[t.artist] >= limit {
			continue
		}
		reserve(t)
		pool = append(pool, c)
		if len(pool) == 3*count {
			break
		}
	}
	for _, i := range sample(pool, needed, random) {
		out = append(out, pool[i].t.id)
	}
	return out, matchedCount
}

// 同一候选只抽一次。有负余弦时按最低分平移权重，剩余权重全为零时等概率补足。
func sample(pool []candidate, n int, random func() float64) []int {
	n = min(n, len(pool))
	result := make([]int, n)
	if n == len(pool) {
		for i := range result {
			result[i] = i
		}
		return result
	}
	available := make([]int, len(pool))
	for i := range available {
		available[i] = i
	}
	offset := min(0, pool[len(pool)-1].score)
	for k := range result {
		var total float64
		for _, i := range available {
			total += pool[i].score - offset
		}
		r := random()
		at := int(r * float64(len(available)))
		if total > 0 {
			target := r * total
			for j, i := range available {
				target -= pool[i].score - offset
				if target < 0 {
					at = j
					break
				}
			}
		}
		result[k] = available[at]
		available[at] = available[len(available)-1]
		available = available[:len(available)-1]
	}
	sort.Ints(result)
	return result
}
