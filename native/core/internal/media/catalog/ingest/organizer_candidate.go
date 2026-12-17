package ingest

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

func buildCandidate(key string, group *candidateGroup, discPlans map[string]discParentPlan) OrganizedCandidate {
	obs := group.observations
	scope := group.scope
	if len(obs) > 0 && obs[0].ModelGroup != "" {
		scope = locateObservation(obs[0]).dir
	}
	sort.Slice(obs, func(i, j int) bool { return observationSortKey(obs[i]) < observationSortKey(obs[j]) })
	c := OrganizedCandidate{
		Anchor:                 CandidateAnchor{Kind: group.kind, Scope: scope, Partition: stableAnchorPartition(group.kind, group.partition, obs)},
		ReleaseGroupKey:        key,
		Mediums:                map[int][]OrganizedTrack{},
		MediumTitles:           map[int]string{},
		VersionGroup:           group.versionGroup,
		SharedArtworkDirectory: group.sharedArtwork,
	}
	obs = decodeCandidateLegacy(obs)
	if group.kind == CandidateFormatSplit {
		c.OriginalKind = group.originalKind
	}
	folderDecisionScope := scope
	strictMultidisc := group.originalKind == CandidateMultiDisc
	parentYear := 0
	if strictMultidisc && len(obs) > 0 {
		// 严格多碟的目录字段取自首个物理碟目录，父目录年份仅作佐证。
		folderDecisionScope = DirectoryOf(obs[0].RelativePath)
		parent, _ := parseFolderMetadata(filepath.Base(filepath.FromSlash(scope)))
		parentYear = parent.Year
	}
	c.VersionTerms = versionTerms(scope, obs)
	decisionObservations := appendFolderDecisionObservation(obs, folderDecisionScope)
	albumDecision := chooseValue(decisionObservations, "title", albumWithoutDiscMarker)
	if strictMultidisc && len(albumDecision.Candidates) == 2 {
		albumDecision, c.MediumTitles = separateDiscAlbumTitle(decisionObservations, albumDecision)
	}
	if strictMultidisc && !hasAuthoritativeAlbum(obs) {
		fallback := discPlans[scope].label
		if fallback == "" {
			fallback = metadata.NormalizeValue(filepath.Base(filepath.FromSlash(scope)))
		}
		fallback = metadata.StripFormatNoise(fallback)
		if fallback != "" && fallback != "." {
			albumDecision = FieldDecision{Field: "title", Value: fallback, Source: "folder_fallback", Confidence: "low", Action: "uncertain_apply", RuleID: "multidisc_parent_fallback_v1", Reason: "inferred_value", Candidates: []string{fallback}, CandidateTrackCounts: []int{0}}
		}
	}
	artistDecision := chooseReleaseArtist(decisionObservations)
	albumArtistDecision := chooseValue(decisionObservations, "album_artist", func(o SourceObservation) string { return o.AlbumArtist })
	tracks := resolveCuePhysicalCoexistence(obs)
	applyVinylPositions(tracks)
	applyCompilation(tracks, &artistDecision, &albumArtistDecision)
	yearDecision := chooseYear(decisionObservations)
	corroborateYear(&yearDecision, parentYear)
	sourceDecision := chooseValue(decisionObservations, "source_type", func(o SourceObservation) string { return o.SourceType })
	mediaDecision := chooseValue(decisionObservations, "media_type", func(o SourceObservation) string { return o.MediaType })
	typeDecision := chooseValue(decisionObservations, "album_type", func(o SourceObservation) string { return strings.Join(o.AlbumTypes, "; ") })
	genreDecision := chooseGenres(decisionObservations)
	catalogDecision := chooseValue(decisionObservations, "catalog_number", func(o SourceObservation) string { return o.CatalogNumber })
	editionDecision := chooseValue(decisionObservations, "edition", func(o SourceObservation) string { return o.Edition })
	labelDecision := chooseValue(decisionObservations, "label", func(o SourceObservation) string { return o.Label })
	barcodeDecision := chooseBarcode(decisionObservations, tracks, strictMultidisc)
	c.Decisions = []FieldDecision{albumDecision, artistDecision}
	for _, optionalDecision := range []FieldDecision{albumArtistDecision, yearDecision, sourceDecision, mediaDecision, typeDecision, genreDecision, catalogDecision, editionDecision, labelDecision, barcodeDecision} {
		if optionalDecision.Value != "" || optionalDecision.Reason == "tied_candidates" || optionalDecision.RuleID == perDiscMCNRule {
			c.Decisions = append(c.Decisions, optionalDecision)
		}
	}
	for _, field := range releaseScanFields {
		decision := chooseValue(tracks, field, func(o SourceObservation) string { return fieldValue(o, field) })
		if field == "release_date" {
			corroborateYear(&decision, parentYear)
		}
		if decision.Value != "" || decision.Reason == "tied_candidates" {
			c.Decisions = append(c.Decisions, decision)
		}
	}
	c.Title = albumDecision.Value
	if c.Title == "" {
		c.Title = unknownCandidateTitle
	}
	c.Artist = artistDecision.Value
	c.AlbumArtist = albumArtistDecision.Value
	c.SourceType = sourceDecision.Value
	c.MediaType = mediaDecision.Value
	if typeDecision.Value != "" {
		c.AlbumTypes = strings.Split(typeDecision.Value, "; ")
	}
	c.Genres = genreDecision.Candidates
	c.CatalogNumber = catalogDecision.Value
	c.Edition = editionDecision.Value
	c.Label = labelDecision.Value
	c.Barcode = barcodeDecision.Value
	// Attention 只保存独立的归组问题；字段不确定性已由 release_field_decisions 表达，
	// 不应再写入 grouping reason 导致 REST 重复计数。
	if group.kind == CandidateSameDirSplit {
		c.Attention = append(c.Attention, "same_directory_conflict")
	}
	c.GroupingRefs = observationRefs(obs)
	var discTitles map[int]string
	if strictMultidisc {
		discTitles = discPlans[scope].titles
	}
	arrangeCandidateTracks(&c, tracks, discTitles)
	return c
}

func arrangeCandidateTracks(c *OrganizedCandidate, tracks []SourceObservation, discTitles map[int]string) {
	for _, o := range tracks {
		disc := observationDiscNumber(o)
		position := o.TrackNumber
		if position < 1 || o.InferredFields["track_number"] && o.FieldSources["track_number"] != "filename_fallback" && o.FieldSources["track_number"] != "vinyl_side" && o.FieldSources["track_number"] != "model_inferred" {
			position = 0
		}
		c.Mediums[disc] = append(c.Mediums[disc], OrganizedTrack{Observation: o, Position: position, Disc: disc})
	}
	for disc, mediumTracks := range c.Mediums {
		title := discTitles[disc]
		if title == "" {
			title = mediumTracks[0].Observation.MediumTitle
			for _, track := range mediumTracks[1:] {
				if track.Observation.MediumTitle != title {
					title = ""
					break
				}
			}
		}
		if title != "" {
			c.MediumTitles[disc] = title
		}
		discardConflictingFilenamePositions(c.Mediums[disc])
		assignFallbackTrackPositions(c.Mediums[disc])
	}
}
