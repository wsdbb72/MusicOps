package similar

import (
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

var ErrTagCondition = errors.New("声音标签条件无效")

var tagKeys = sonic.TagKeys()

// TagCondition 的上下限均包含端点，可只指定一侧。
type TagCondition struct {
	Key      string
	Min, Max *float64
}

// TagMatch 按条件的传入顺序返回量化还原的分数。
type TagMatch struct {
	TrackID string    `json:"track_id"`
	Scores  []float64 `json:"scores"`
}

func probability(score uint8) float64 { return float64(score) / 255 }

func validProbability(value float64) bool { return value >= 0 && value <= 1 }

// TagMatches 返回满足全部条件的曲目，按首个条件分数降序、同分按曲目 ID 升序。
func (idx *Index) TagMatches(conditions []TagCondition) ([]TagMatch, error) {
	if idx == nil {
		return nil, ErrTagCondition
	}
	if len(conditions) == 0 {
		return nil, fmt.Errorf("%w：需要至少一个条件", ErrTagCondition)
	}
	columns := make([]int, len(conditions))
	for i, c := range conditions {
		col := slices.Index(tagKeys[:], c.Key)
		if col < 0 {
			return nil, fmt.Errorf("%w：未知标签 %q", ErrTagCondition, c.Key)
		}
		if (c.Min == nil && c.Max == nil) ||
			(c.Min != nil && !validProbability(*c.Min)) ||
			(c.Max != nil && !validProbability(*c.Max)) ||
			(c.Min != nil && c.Max != nil && *c.Min > *c.Max) {
			return nil, fmt.Errorf("%w：标签 %q 需要有效的分数范围", ErrTagCondition, c.Key)
		}
		columns[i] = col
	}
	matches := []TagMatch{}
tracks:
	for _, t := range idx.tracks {
		if t.tags == nil {
			continue
		}
		for i, c := range conditions {
			value := probability(t.tags[columns[i]])
			if c.Min != nil && value < *c.Min || c.Max != nil && value > *c.Max {
				continue tracks
			}
		}
		m := TagMatch{TrackID: t.id, Scores: make([]float64, len(columns))}
		for i, col := range columns {
			m.Scores[i] = probability(t.tags[col])
		}
		matches = append(matches, m)
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].Scores[0] == matches[j].Scores[0] {
			return matches[i].TrackID < matches[j].TrackID
		}
		return matches[i].Scores[0] > matches[j].Scores[0]
	})
	return matches, nil
}

// TagCounts 返回达到给定阈值的曲目数，含计数为零的标签键。
func (idx *Index) TagCounts(threshold float64) (map[string]int, error) {
	if !validProbability(threshold) {
		return nil, fmt.Errorf("invalid tag threshold %g", threshold)
	}
	if idx == nil {
		return map[string]int{}, nil
	}
	var counts [sonic.TagCount]int
	for _, t := range idx.tracks {
		if t.tags == nil {
			continue
		}
		for i, v := range t.tags {
			if probability(v) >= threshold {
				counts[i]++
			}
		}
	}
	result := make(map[string]int, len(counts))
	for i, n := range counts {
		result[tagKeys[i]] = n
	}
	return result, nil
}

// TrackTags 返回曲目全部标签的量化分数；曲目未入索引或没有标签时返回 nil。
func (idx *Index) TrackTags(id string) map[string]float64 {
	if idx == nil {
		return nil
	}
	t := idx.byID[id]
	if t == nil || t.tags == nil {
		return nil
	}
	result := make(map[string]float64, sonic.TagCount)
	for i, v := range t.tags {
		result[tagKeys[i]] = probability(v)
	}
	return result
}

// Len 返回索引内曲目数量。
func (idx *Index) Len() int {
	if idx == nil {
		return 0
	}
	return len(idx.tracks)
}
