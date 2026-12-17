package ingest

import (
	"regexp"
	"slices"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// applyCompilation 按候选实际曲目统计艺人分布与合辑标志。
func applyCompilation(observations []SourceObservation, artist, albumArtist *FieldDecision) {
	taggedAlbumArtist := false
	counts := metadata.PrimaryArtistCounts{}
	compilations := 0
	for _, observation := range observations {
		taggedAlbumArtist = taggedAlbumArtist || observation.AlbumArtist != "" && !observation.InferredFields["album_artist"]
		if metadata.FieldAuthenticity("artist", observation.Artist, observation.FieldSources["artist"], observation.InferredFields["artist"], false) == metadata.Real {
			counts.Add(firstTrackArtistCredit(observation))
		}
		if observation.Compilation {
			compilations++
		}
	}
	if albumArtist.Reason == "tied_candidates" {
		return
	}
	if albumArtist.Value != "" && !metadata.IsCompilationPlaceholder(albumArtist.Value) {
		if taggedAlbumArtist {
			if len(albumArtist.Candidates) == 1 && counts.MatchesAlbumArtistRoster(albumArtist.Value, len(observations)) {
				for _, decision := range []*FieldDecision{artist, albumArtist} {
					decision.Value = "Various Artists"
					decision.Source = "artist_distribution"
					decision.RuleID = "album_artist_roster_v1"
					decision.Confidence, decision.Action, decision.Reason = "high", "auto_apply", ""
				}
			}
			return
		}
		if albumArtist.Source == "folder" {
			if name := unanimousTrackArtist(observations); name != "" && folderArtistMatches(albumArtist.Value, name) {
				setDistributedArtist(artist, albumArtist, FieldDecision{
					Value: name, CandidateTrackCounts: []int{len(observations)}, Candidates: []string{name}, Confidence: "high", Action: "auto_apply",
				})
			}
			return
		}
	}
	if metadata.IsCompilationPlaceholder(artist.Value) || compilations*2 > len(observations) {
		*artist = FieldDecision{Field: "artist", Value: metadata.CompilationDisplayName, Source: "compilation", Confidence: "high", Action: "auto_apply", RuleID: "compilation_v1", CandidateTrackCounts: artist.CandidateTrackCounts, Candidates: artist.Candidates}
		*albumArtist = FieldDecision{}
		return
	}
	if !taggedAlbumArtist {
		if name := counts.ReleaseArtist(len(observations)); name != "" {
			setDistributedArtist(artist, albumArtist, FieldDecision{
				Value: name, CandidateTrackCounts: artist.CandidateTrackCounts, Candidates: artist.Candidates, Confidence: "low", Action: "uncertain_apply", Reason: "inferred_value",
			})
		}
	}
}

func setDistributedArtist(artist, albumArtist *FieldDecision, decision FieldDecision) {
	decision.Field = "album_artist"
	decision.Source = "artist_distribution"
	decision.RuleID = "artist_distribution_v3"
	*albumArtist = decision
	*artist = decision
	artist.Field = "artist"
	if metadata.IsCompilationPlaceholder(decision.Value) {
		artist.Value = metadata.CompilationDisplayName
	}
}

func unanimousTrackArtist(observations []SourceObservation) string {
	var name string
	for i, observation := range observations {
		credit := firstTrackArtistCredit(observation)
		if i > 0 && credit != name {
			return ""
		}
		if metadata.FieldAuthenticity("artist", credit, observation.FieldSources["artist"], observation.InferredFields["artist"], false) != metadata.Real {
			return ""
		}
		name = credit
	}
	return name
}

var invalidFilenameCharacter = regexp.MustCompile(`[/\\:*?"<>|]`)

// 比较分隔符只用于核对目录署名；写入时仍保留曲目标签原文。
func folderArtistMatches(folder, tag string) bool {
	fold := func(value string) string { return cases.Fold().String(norm.NFKC.String(value)) }
	if names := metadata.ArtistListParts(folder); len(names) > 0 && slices.Equal(names, metadata.ArtistListParts(tag)) {
		return true
	}
	if names := strings.Split(fold(folder), ","); len(names) == 2 {
		surname, givenName := metadata.NormalizeValue(names[0]), metadata.NormalizeValue(names[1])
		if surname != "" && givenName != "" && givenName+" "+surname == metadata.NormalizeValue(fold(tag)) {
			return true
		}
	}
	if invalidFilenameCharacter.MatchString(tag) {
		folderKey := metadata.NormalizeValue(fold(folder))
		for _, replacement := range []string{" ", "_", ""} {
			if folderKey == metadata.NormalizeValue(fold(invalidFilenameCharacter.ReplaceAllString(tag, replacement))) {
				return true
			}
		}
	}
	return false
}

// 展示串已按名字排序。原始署名按出现序号和标签键取首项，与整理读取的次序一致。
func firstTrackArtistCredit(o SourceObservation) string {
	var first *metadata.ArtistTagEvidence
	for i := range o.ArtistTagEvidence {
		tag := &o.ArtistTagEvidence[i]
		if tag.Role != "track_artist" {
			continue
		}
		if first == nil || tag.OccurrenceIndex < first.OccurrenceIndex || tag.OccurrenceIndex == first.OccurrenceIndex && tag.TagKey < first.TagKey {
			first = tag
		}
	}
	if first != nil {
		return first.RawValue
	}
	return o.Artist
}
