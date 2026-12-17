package parser

import (
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

func ParseYear(value string) int {
	value = strings.TrimSpace(value)
	if len(value) < 4 {
		return 0
	}
	year, err := strconv.Atoi(value[:4])
	if err != nil || year < 1 {
		return 0
	}
	return year
}

func estimatedBitrateKbps(fileSize int64, durationSeconds float64) int {
	if fileSize <= 0 || durationSeconds <= 0 || math.IsNaN(durationSeconds) || math.IsInf(durationSeconds, 0) {
		return 0
	}
	bitrate := float64(fileSize) * 8 / durationSeconds / 1000
	if bitrate <= 0 || math.IsNaN(bitrate) || math.IsInf(bitrate, 0) || bitrate > float64(math.MaxInt32) {
		return 0
	}
	return int(bitrate)
}

func parseNumber(value string) int {
	returnValue, _ := strconv.Atoi(strings.SplitN(value, "/", 2)[0])
	return returnValue
}

// setTrackNumber 保留黑胶面的原标签序号，待同一候选内各面的长度已知再换算曲位。
func setTrackNumber(o *AudioObservation, value string) {
	number := strings.ToUpper(strings.TrimSpace(strings.SplitN(value, "/", 2)[0]))
	o.VinylSide = 0
	if len(number) >= 2 && number[0] >= 'A' && number[0] <= 'Z' && strings.Trim(number[1:], "0123456789") == "" {
		if pos, err := strconv.ParseUint(number[1:], 10, 30); err == nil && pos > 0 {
			o.VinylSide = int(number[0]-'A') + 1
			o.TrackNumber = int(pos)
			return
		}
	}
	o.TrackNumber = parseNumber(value)
}

func setAudioTag(observation *AudioObservation, key, value string) error {
	name := tagName(key)
	spec := audioTagKeys[name]
	observation.collectScanTag(name, value)
	identifierKey := name
	if spec.field == "isrc" {
		identifierKey = "ISRC"
	}
	if kind := metadata.IdentifierKindForTag(identifierKey); kind != "" {
		observation.Identifiers = metadata.AppendIdentifierValues(observation.Identifiers, kind, value)
	}
	if kind := personnelTagKind(name); kind == "PERSONNEL" || kind == "INVOLVEDPEOPLE" {
		return addPersonnelCredits(observation, key, value)
	}
	if collectWorkTag(observation, name, value) || setAudioLyrics(observation, name, value) {
		return nil
	}
	if role := artistTagRole(key); role != "" {
		if err := captureArtistTagRole(observation, role, key, value); err != nil {
			return err
		}
		addTagCredits(observation, key, value)
		return nil
	}
	if spec.field == "genre" {
		previous := observation.scanInput.selected[spec.field].priority
		if previous != 0 && previous < spec.priority {
			return nil
		}
		if genres := metadata.SplitGenres(value); len(genres) > 0 {
			if observation.selectTag(spec, name, genres[0]) {
				observation.Genres = nil
			}
			observation.Genres = metadata.SplitGenres(append(observation.Genres, genres...)...)
		}
		return nil
	}
	value = metadata.BoundedText(value)
	if name == "MEDIA" {
		if _, numeric := parseMovementNumber(value); numeric {
			spec = tagKey{field: "disc_number", priority: audioTagKeys["DISC #"].priority + 1}
		}
	}
	if !observation.selectTag(spec, name, value) {
		return nil
	}
	switch spec.field {
	case "title":
		observation.Title = value
		delete(observation.LegacyText, "title")
	case "album":
		observation.Album = value
		delete(observation.LegacyText, "album")
	case "compilation":
		switch strings.ToLower(value) {
		case "1", "yes", "true", "compilation":
			observation.Compilation = true
		default:
			observation.Compilation = false
		}
	case "track_number":
		setTrackNumber(observation, value)
	case "disc_number":
		observation.DiscNumber = parseNumber(value)
	case "catalog_number":
		observation.Catalog = value
	case "label":
		observation.Label = value
	case "barcode":
		observation.Barcode = value
	case "edition":
		observation.Edition = value
	case "isrc":
		observation.ISRC = value
	case "source_type":
		observation.SourceType = value
	case "media_type":
		observation.MediaType = value
	case "medium_title":
		observation.MediumTitle = value
	case "country":
		observation.Country = value
	case "language":
		observation.Language = value
	case "script":
		observation.Script = value
	case "status":
		observation.Status = value
	}
	return nil
}

func addObservationCredits(observation *AudioObservation, role, value string) {
	if observation == nil {
		return
	}
	role = strings.ToLower(metadata.NormalizeValue(role))
	if role == "" {
		return
	}
	addAssignedCredits(observation, metadata.RoleAssignment{Role: role}, value, "tag")
}

func splitCreditNames(value string) []string {
	return metadata.CanonicalArtistNames(value)
}

func applyFilenameFallback(path string, observation AudioObservation) AudioObservation {
	if observation.InferredFields == nil {
		observation.InferredFields = make(map[string]bool)
	}
	if observation.Title == "" {
		observation.Title = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		observation.Inferred = true
		observation.InferredFields["title"] = true
	}
	if observation.Artist == "" {
		observation.Artist = "未知艺术家"
		observation.Inferred = true
		observation.InferredFields["artist"] = true
	}
	if observation.Album == "" {
		observation.Album = filepath.Base(filepath.Dir(path))
		observation.Inferred = true
		observation.InferredFields["album"] = true
	}
	if observation.VinylSide > 0 {
		observation.Inferred = true
		observation.InferredFields["track_number"] = true
		if observation.DiscNumber <= 0 {
			observation.DiscNumber = (observation.VinylSide + 1) / 2
			observation.InferredFields["disc_number"] = true
		}
	}
	if observation.TrackNumber <= 0 {
		observation.TrackNumber = 1
		observation.Inferred = true
		observation.InferredFields["track_number"] = true
	}
	if observation.DiscNumber <= 0 {
		observation.DiscNumber = 1
		observation.Inferred = true
		observation.InferredFields["disc_number"] = true
	}
	return observation
}
