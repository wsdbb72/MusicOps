package ingest

import (
	"sort"
	"strconv"
)

// orderedTracks 按碟号升序、碟内按位置升序列出候选的全部曲目；不依赖 organizer 已排好的隐含顺序。
func (candidate OrganizedCandidate) orderedTracks() []OrganizedTrack {
	discs := make([]int, 0, len(candidate.Mediums))
	for disc := range candidate.Mediums {
		discs = append(discs, disc)
	}
	sort.Ints(discs)
	var tracks []OrganizedTrack
	for _, disc := range discs {
		medium := append([]OrganizedTrack(nil), candidate.Mediums[disc]...)
		sort.SliceStable(medium, func(i, j int) bool {
			if medium[i].SortPosition != medium[j].SortPosition {
				return medium[i].SortPosition < medium[j].SortPosition
			}
			return medium[i].Position < medium[j].Position
		})
		tracks = append(tracks, medium...)
	}
	return tracks
}

func releaseYear(candidate OrganizedCandidate) any {
	// Release 核心列必须与 organizer 已保存的字段决定一致，不能在持久化层把
	// inferred 年份重新计票并覆盖权威 tag/CUE 证据。
	for _, decision := range candidate.Decisions {
		if decision.Field != "year" {
			continue
		}
		year, err := strconv.Atoi(decision.Value)
		if err == nil && year > 0 {
			return year
		}
	}
	return nil
}
