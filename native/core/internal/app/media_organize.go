package app

// 曲库整理预览：使用 internal/media 的 library/parser 与 catalog/ingest organizer，
// 对给定曲库相对路径做纯计算，不写入数据库或文件。适合在批量改标签/改目录前
// 查看 organizer 会把哪些文件归为同一发行、碟号/曲号如何定位以及字段决定来源。

import (
	"net/http"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/ingest"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

func mediaObservationFieldSources(observation parser.AudioObservation) map[string]string {
	sources := map[string]string{}
	if observation.SourceKind == "mp3_id3v1" {
		for _, field := range []string{"title", "artist", "album", "year", "track_number", "genre"} {
			sources[field] = observation.SourceKind
		}
	}
	for field, inferred := range observation.InferredFields {
		if !inferred {
			continue
		}
		switch field {
		case "album":
			sources[field] = "folder_fallback"
		case "title":
			sources[field] = "filename_fallback"
		case "artist":
			sources[field] = "display_fallback"
		default:
			sources[field] = "default_fallback"
		}
	}
	if observation.ScanTags != nil {
		for field := range observation.ScanTags.LegacyArtistParts {
			sources[field] = "garbled"
		}
	}
	for field := range observation.LegacyText {
		sources[field] = "garbled"
	}
	if observation.VinylSide > 0 {
		sources["track_number"] = "vinyl_side"
		if observation.InferredFields["disc_number"] {
			sources["disc_number"] = "vinyl_side"
		}
	}
	return sources
}

func mediaSourceObservationFromParser(relative string, observation parser.AudioObservation) ingest.SourceObservation {
	sourceKind := observation.SourceKind
	if sourceKind == "mp3_id3v1" {
		sourceKind = "mp3_id3v2"
	}
	albumTypes, _ := metadata.NormalizeAlbumTypes(observation.AlbumTypeTags)
	relative = strings.TrimPrefix(strings.ReplaceAll(relative, "\\", "/"), "/")
	return ingest.SourceObservation{
		Format: observation.Format, ScanTags: observation.ScanTags,
		RelativePath: relative, Directory: ingest.DirectoryOf(relative),
		Title: observation.Title, Album: observation.Album,
		Artist: observation.Artist, AlbumArtist: observation.AlbumArtist,
		SourceType: observation.SourceType, MediaType: observation.MediaType, MediumTitle: observation.MediumTitle,
		Country: observation.Country, Status: observation.Status, Language: observation.Language, Script: observation.Script,
		AlbumTypes: albumTypes, Genres: append([]string(nil), observation.Genres...),
		Identifiers: observation.Identifiers, FileIDs: observation.FileIDs, CatalogNumber: observation.Catalog,
		Work: observation.Work, MovementName: observation.MovementName, MovementNumber: observation.MovementNumber,
		Edition: observation.Edition, Label: observation.Label, Barcode: observation.Barcode, Year: observation.Year,
		TrackNumber: observation.TrackNumber, DiscNumber: observation.DiscNumber, VinylSide: observation.VinylSide,
		SourceKind: sourceKind, LegacyText: observation.LegacyText,
		InferredFields: observation.InferredFields, FieldSources: mediaObservationFieldSources(observation),
		DurationSeconds: observation.DurationSeconds, Codec: observation.Codec, Compilation: observation.Compilation,
		BitDepth: observation.BitDepth, SampleRate: observation.SampleRate, Channels: observation.Channels, Bitrate: observation.Bitrate,
		Artwork: observation.Artwork, ArtworkMIME: observation.ArtworkMIME, ArtworkRelativePath: relative,
		Credits:           append([]metadata.Credit(nil), observation.Credits...),
		ArtistTagEvidence: append([]metadata.ArtistTagEvidence(nil), observation.ArtistTagEvidence...),
		Lyrics:            observation.Lyrics, LyricsSource: observation.LyricsSource, ContentFingerprint: observation.ContentFingerprint,
	}
}

func mediaOrganizedCandidateView(candidate ingest.OrganizedCandidate) map[string]any {
	mediums := make(map[int]any, len(candidate.Mediums))
	for disc, tracks := range candidate.Mediums {
		list := make([]map[string]any, 0, len(tracks))
		for _, track := range tracks {
			list = append(list, map[string]any{
				"relative_path": track.Observation.RelativePath,
				"title":         track.Observation.Title,
				"artist":        track.Observation.Artist,
				"album":         track.Observation.Album,
				"position":      track.Position,
				"sort_position": track.SortPosition,
				"disc":          track.Disc,
				"format":        track.Observation.Format,
				"duration":      track.Observation.DurationSeconds,
			})
		}
		mediums[disc] = list
	}
	decisions := make([]map[string]any, 0, len(candidate.Decisions))
	for _, decision := range candidate.Decisions {
		decisions = append(decisions, map[string]any{
			"field": decision.Field, "value": decision.Value, "source": decision.Source,
			"confidence": decision.Confidence, "action": decision.Action,
			"rule_id": decision.RuleID, "reason": decision.Reason,
			"candidates": decision.Candidates, "candidate_track_counts": decision.CandidateTrackCounts,
		})
	}
	return map[string]any{
		"kind": candidate.Anchor.Kind, "scope": candidate.Anchor.Scope, "partition": candidate.Anchor.Partition,
		"release_group_key": candidate.ReleaseGroupKey,
		"title":             candidate.Title, "artist": candidate.Artist, "album_artist": candidate.AlbumArtist,
		"mediums": mediums, "decisions": decisions, "attention": candidate.Attention,
		"grouping_refs": candidate.GroupingRefs, "album_types": candidate.AlbumTypes,
		"source_type": candidate.SourceType, "media_type": candidate.MediaType, "genres": candidate.Genres,
		"version_terms": candidate.VersionTerms, "catalog_number": candidate.CatalogNumber,
		"edition": candidate.Edition, "label": candidate.Label, "barcode": candidate.Barcode,
		"version_group": candidate.VersionGroup, "join_group_id": candidate.JoinGroupID,
		"medium_titles": candidate.MediumTitles,
	}
}

// mediaOrganizePreview is POST /v1/media/organize.
func (a *App) mediaOrganizePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Paths []string `json:"paths"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if len(body.Paths) == 0 || len(body.Paths) > 200 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "paths 需要 1 到 200 个曲库相对路径"})
		return
	}
	observations := make([]ingest.SourceObservation, 0, len(body.Paths))
	for _, rel := range body.Paths {
		full, err := a.resolveLibraryRelative(rel)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": rel + ": " + err.Error()})
			return
		}
		observation, err := parser.ParseAudioFile(full)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "PARSE_FAILED", "error": rel + ": " + err.Error()})
			return
		}
		observations = append(observations, mediaSourceObservationFromParser(rel, observation))
	}
	candidates := ingest.OrganizeObservations(observations)
	views := make([]map[string]any, 0, len(candidates))
	for _, candidate := range candidates {
		views = append(views, mediaOrganizedCandidateView(candidate))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "count": len(views), "candidates": views,
		"note": "仅整理预览：不写入数据库、不移动或修改文件。",
	})
}
