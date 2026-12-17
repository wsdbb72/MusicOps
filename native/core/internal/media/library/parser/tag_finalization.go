package parser

import (
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

// finalizeTags 在文件名补位前合并歌词署名、决定专辑艺人，决定作品与乐章字段，仅在本版年份缺失时采用原始年份。
func finalizeTags(observation *AudioObservation) {
	finalScanTags(observation)
	observation.collectLegacyArtists()
	observation.ScanTags = observation.ScanTags.WithTitleFeaturedArtist(observation.Title, observation.Artist, observation.ArtistTagEvidence)
	finalizeWorkTags(observation)
	addLyricsCredits(observation)
	observation.Credits = metadata.CanonicalCredits(observation.Credits)
	var albumArtists [4][]string
	for _, entry := range observation.ArtistTagEvidence {
		if entry.Role != "album_artist" {
			continue
		}
		if priority := albumArtistTagPriority(entry.TagKey); priority > 0 {
			albumArtists[priority-1] = append(albumArtists[priority-1], entry.RawValue)
		}
	}
	for _, values := range albumArtists {
		if value := metadata.JoinArtistValues(values...); value != "" {
			observation.AlbumArtist = value
			break
		}
	}
}

func albumArtistTagPriority(key string) int {
	key = strings.ToUpper(key)
	spec := audioTagKeys[tagName(key)]
	if spec.field != "album_artist" {
		return 0
	}
	if spec.priority < 3 && (strings.HasPrefix(key, "TXXX:") || strings.HasPrefix(key, "----:")) {
		return spec.priority + 1
	}
	return spec.priority
}
