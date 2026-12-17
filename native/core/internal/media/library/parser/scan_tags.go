package parser

import (
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

// 只保留有固定优先级的键；长文本在读取时先分类。
type scanTagInput struct {
	values         map[string]string
	selected       map[string]selectedTag
	syncedPriority int
	firstGenreSeen bool
	bootlegType    bool
	sylt           [][]byte
}

func (o *AudioObservation) fileTags() *metadata.ScanTags {
	if o.ScanTags == nil {
		o.ScanTags = &metadata.ScanTags{}
	}
	return o.ScanTags
}

var timestampLine = regexp.MustCompile(`^\[[0-9]+:[0-9]+\.[0-9]+\]`)

func (o *AudioObservation) collectSynced(priority int, raw string) {
	if priority < o.scanInput.syncedPriority {
		return
	}
	text, ok := metadata.NormalizeLyrics(raw)
	if !ok {
		return
	}
	total, timed := 0, 0
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			total++
			if timestampLine.MatchString(line) {
				timed++
			}
		}
	}
	if timed*4 > total*3 {
		o.fileTags().SyncedLyrics = text
		o.scanInput.syncedPriority = priority
	}
}

func (o *AudioObservation) collectScanTag(key, value string) {
	key = tagName(key)
	switch key {
	case "COMMENT", "DESCRIPTION", "COMM", "©CMT":
		text := strings.TrimSpace(strings.ReplaceAll(value, "\x00", ""))
		if text != "" && utf8.ValidString(text) {
			tags := o.fileTags()
			tags.Comments = append(tags.Comments, metadata.ScanComment{Key: key, Value: text})
		}
	case "PCST", "ISPODCAST":
		o.fileTags().Podcast = true
	case "PCSP", "ISAUDIOBOOK":
		o.fileTags().Audiobook = true
	case "SYLT":
		o.collectSynced(1, value)
	case "SYNCED LYRICS", "SYNCEDLYRICS":
		o.collectSynced(2, value)
	case "LYRICS":
		o.collectSynced(3, value)
	case "©LYR":
		o.collectSynced(4, value)
	case "UNSYNCED LYRICS", "UNSYNCEDLYRICS":
		o.collectSynced(5, value)
	case "USLT":
		o.collectSynced(6, value)
	case "MEDIATYPE", "MEDIA_TYPE", "RELEASETYPE", "RELEASE_TYPE", "MUSICBRAINZ ALBUM TYPE", "MUSICBRAINZ_ALBUMTYPE":
		if key != "MEDIATYPE" && key != "MEDIA_TYPE" {
			o.AlbumTypeTags = append(o.AlbumTypeTags, splitAlbumTypeTag(value)...)
		}
		if strings.EqualFold(strings.TrimSpace(value), "bootleg") {
			o.scanInput.bootlegType = true
		}
	case "ISSINGLE", "LIVE", "BOOTLEG", "ISEXTENDEDPLAY", "ISSOUNDTRACK", "PRIMARYVERSION", "BESTVERSION",
		"REPLAYGAIN_TRACK_GAIN", "REPLAYGAIN_ALBUM_GAIN", "REPLAYGAIN_TRACK_PEAK", "REPLAYGAIN_ALBUM_PEAK":
		if o.scanInput.values == nil {
			o.scanInput.values = map[string]string{}
		}
		if o.scanInput.values[key] == "" {
			o.scanInput.values[key] = strings.TrimSpace(value)
		}
	}
}

// Mixtape/Street 的斜线属于类型名，同一标签的其他斜线分隔类型。
func splitAlbumTypeTag(value string) []string {
	var values []string
	for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == ';' || r == ',' || r == '\x00' }) {
		tokens := strings.Split(part, "/")
		for i := 0; i < len(tokens); i++ {
			if i+1 < len(tokens) && strings.EqualFold(strings.TrimSpace(tokens[i]), "Mixtape") && strings.EqualFold(strings.TrimSpace(tokens[i+1]), "Street") {
				values = append(values, "Mixtape/Street")
				i++
			} else {
				values = append(values, tokens[i])
			}
		}
	}
	return values
}

func scanInt(raw string) (int, bool) {
	n, err := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(raw), ",", ""))
	return n, err == nil
}

func scanTotal(number, fallback, canonical string) int {
	if n, ok := scanInt(canonical); ok {
		return n
	}
	if numerator, denominator, ok := strings.Cut(number, "/"); ok && numerator != "" {
		if n, ok := scanInt(denominator); ok && n != 0 {
			return n
		}
	}
	n, _ := scanInt(fallback)
	return n
}

func scanDate(raw string) *metadata.ScanDate {
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == ' ' || r == '/' || r == ':' })
	if len(parts) == 2 && len(parts[1]) == 4 && strings.Trim(parts[1], "0123456789") == "" {
		if year, err := strconv.Atoi(parts[1]); err == nil && year > 0 {
			month, err := strconv.Atoi(parts[0])
			if err == nil && strings.Trim(parts[0], "0123456789") == "" && month >= 1 && month <= 12 {
				return &metadata.ScanDate{Year: year, Month: month}
			}
			for m := time.January; m <= time.December; m++ {
				if strings.EqualFold(parts[0], m.String()) || strings.EqualFold(parts[0], m.String()[:3]) {
					return &metadata.ScanDate{Year: year, Month: int(m)}
				}
			}
		}
	}
	for _, layout := range []string{"2006", "2006-01", "2006-01-02", time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006/1/2", "1/2/2006", "January 2, 2006", "January 2 2006", "2 January 2006", "Jan 2, 2006", "2 Jan 2006"} {
		d, err := time.Parse(layout, raw)
		if err != nil || d.Year() == 0 {
			continue
		}
		date := &metadata.ScanDate{Year: d.Year()}
		if layout != "2006" {
			date.Month = int(d.Month())
		}
		if layout != "2006" && layout != "2006-01" {
			date.Day = d.Day()
		}
		return date
	}
	return &metadata.ScanDate{}
}

func finalScanTags(o *AudioObservation) {
	input := o.scanInput
	values := input.values
	for _, frame := range input.sylt {
		o.collectSYLT(frame)
	}
	o.scanInput = scanTagInput{}
	statusBootleg := strings.EqualFold(o.Status, "bootleg")
	if len(values) == 0 && !input.bootlegType && !statusBootleg && len(input.selected) == 0 {
		return
	}
	tags := o.fileTags()
	selected := input.selected
	tags.TrackTotal = scanTotal(selected["track_number"].value, selected["track_total"].value, selected["track_count"].value)
	tags.DiscTotal = scanTotal(selected["disc_number"].value, selected["disc_total"].value, selected["media_count"].value)
	if tags.DiscTotal != 0 {
		tags.DiscTotal = max(tags.DiscTotal, 1, o.DiscNumber)
	}
	if release := selected["release_date"]; release.value != "" {
		tags.ReleaseDate = scanDate(release.value)
		dayMonth := selected["day_month"].value
		if release.name == "TYER" && len(release.value) == 4 && len(dayMonth) == 4 {
			if full := scanDate(release.value + "-" + dayMonth[2:] + "-" + dayMonth[:2]); full.Day != 0 {
				tags.ReleaseDate = full
			}
		}
		o.Year = tags.ReleaseDate.Year
	}
	for _, spec := range []struct {
		field string
		dst   **metadata.ScanDate
	}{
		{"original_date", &tags.OriginalReleaseDate},
		{"recording_date", &tags.RecordingDate},
		{"recording_start_date", &tags.RecordingStartDate},
		{"recording_end_date", &tags.RecordingEndDate},
	} {
		if raw := selected[spec.field].value; raw != "" {
			*spec.dst = scanDate(raw)
		}
	}
	if o.Year == 0 && tags.OriginalReleaseDate != nil {
		o.Year = tags.OriginalReleaseDate.Year
	}
	if input.bootlegType || statusBootleg {
		v := true
		tags.Bootleg = &v
	}
	for _, spec := range []struct {
		key string
		dst **bool
	}{
		{"ISSINGLE", &tags.Single}, {"LIVE", &tags.Live}, {"BOOTLEG", &tags.Bootleg}, {"ISEXTENDEDPLAY", &tags.EP}, {"ISSOUNDTRACK", &tags.Soundtrack}, {"BESTVERSION", &tags.PrimaryVersion}, {"PRIMARYVERSION", &tags.PrimaryVersion},
	} {
		if raw, ok := values[spec.key]; ok {
			v := strings.ToLower(raw)
			truth := v == "1" || v == "yes" || v == "true"
			*spec.dst = &truth
		}
	}
	for _, spec := range []struct {
		key string
		dst **float64
	}{
		{"REPLAYGAIN_TRACK_GAIN", &tags.TrackGain}, {"REPLAYGAIN_ALBUM_GAIN", &tags.AlbumGain}, {"REPLAYGAIN_TRACK_PEAK", &tags.TrackPeak}, {"REPLAYGAIN_ALBUM_PEAK", &tags.AlbumPeak},
	} {
		raw := values[spec.key]
		if strings.HasSuffix(spec.key, "_GAIN") {
			raw = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(raw), "db"))
		}
		if n, err := strconv.ParseFloat(strings.ReplaceAll(raw, ",", ""), 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			*spec.dst = &n
		}
	}
	if reflect.ValueOf(*tags).IsZero() {
		o.ScanTags = nil
	}
}
