package parser

import "strings"

// 每行给出一个字段的各档键名，从左到右优先级递减；同一档用 | 分隔。
// 原始键仍用于署名证据与原始标签视图。
var audioTagKeys = func() map[string]tagKey {
	fields := map[string][]string{
		"title":                {"TITLE|TIT2|©NAM", "TRACKTITLE", "INAM"},
		"album":                {"ALBUM|TALB|©ALB", "ALBUMTITLE", "IPRD"},
		"track_artist":         {"ARTIST|TPE1|©ART|IART", "ARTISTS", "FEATURING"},
		"album_artist":         {"ALBUMARTIST|TPE2|AART", "ALBUM_ARTIST", "ALBUM ARTIST", "ALBUMPERFORMER"},
		"track_number":         {"TRACKNUMBER|TRCK|TRKN", "TRACK", "ITRK"},
		"disc_number":          {"DISCNUMBER|TPOS|DISK", "DISC", "DISC #"},
		"track_total":          {"TRACKTOTAL", "TOTALTRACKS"},
		"track_count":          {"TRACKCOUNT"},
		"disc_total":           {"DISCTOTAL", "DISCCOUNT", "TOTALDISCS", "DISCC"},
		"media_count":          {"MEDIACOUNT"},
		"recording_date":       {"RECORDING DATE", "PERFORMANCE DATE", "RECORDINGDATE", "PERFORMANCEDATE"},
		"recording_start_date": {"RECORDING START DATE", "PERFORMANCE START DATE", "RECORDINGSTARTDATE", "PERFORMANCESTARTDATE"},
		"recording_end_date":   {"RECORDING END DATE", "PERFORMANCE END DATE", "RECORDINGENDDATE", "PERFORMANCEENDDATE"},
		"compilation":          {"COMPILATION|TCMP|CPIL", "ITUNESCOMPILATION"},
		"genre":                {"GENRE|TCON|©GEN", "GNRE", "IGNR"},
		"catalog_number":       {"CATALOGNUMBER", "CATALOG|CATALOGNO"},
		"label":                {"LABEL", "PUBLISHER|TPUB|©PUB", "ORGANIZATION"},
		"barcode":              {"BARCODE", "UPC|EAN"},
		"edition":              {"EDITION", "VERSION|RELEASEVERSION", "SUBTITLE|TIT3"},
		"isrc":                 {"ISRC|TSRC"},
		"source_type":          {"SOURCETYPE", "SOURCE"},
		"media_type":           {"MEDIATYPE|MEDIA_TYPE", "MEDIA|TMED", "IMED"},
		"medium_title":         {"DISCSUBTITLE|TSST"},
		"country":              {"RELEASECOUNTRY", "MUSICBRAINZ ALBUM RELEASE COUNTRY|MUSICBRAINZ_ALBUMRELEASECOUNTRY", "ICNT"},
		"status":               {"RELEASESTATUS", "MUSICBRAINZ ALBUM STATUS|MUSICBRAINZ_ALBUMSTATUS"},
		"language":             {"LANGUAGE|TLAN", "ILNG"},
		"script":               {"SCRIPT"},
		"release_date":         {"DATE|©DAY", "TDRC", "TDRL", "RELEASEDATE", "RELEASED", "TYER", "YEAR", "ICRD"},
		"original_date":        {"ORIGINALDATE", "TDOR", "ORIGINALYEAR", "TORY", "ORIGINALRELEASEDATE"},
		"day_month":            {"TDAT"},
		"composer":             {"COMPOSER|TCOM|©WRT|IMUS"},
		"lyricist":             {"LYRICIST|TEXT|AUTHOR|IWRI"},
		"conductor":            {"CONDUCTOR|TPE3|©CON"},
		"performer":            {"PERFORMER|PERFORMERS|©PRF"},
		"soloist":              {"SOLOIST|SOLOISTS"},
		"remixer":              {"REMIXER|MIXARTIST|REMIXED BY|TPE4"},
		"producer":             {"PRODUCER|IPRO"},
		"engineer":             {"ENGINEER|IENG"},
		"work":                 {"TIT1|©WRK", "WORK"},
		"movement_name":        {"MVNM|©MVN", "MOVEMENTNAME"},
		"movement_number":      {"MVIN|©MVI", "MOVEMENTNUMBER"},
		"movement":             {"MOVEMENT"},
		"movement_total":       {"MOVEMENTTOTAL|©MVC"},
	}
	keys := make(map[string]tagKey)
	for field, groups := range fields {
		for i, group := range groups {
			for key := range strings.SplitSeq(group, "|") {
				keys[key] = tagKey{field: field, priority: i + 1}
			}
		}
	}
	return keys
}()

type tagKey struct {
	field    string
	priority int
}

func tagName(key string) string {
	return strings.TrimPrefix(strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(key)), "TXXX:"), "----:")
}

type selectedTag struct {
	name, value string
	priority    int
}

// 同档取第一个非空值；读到更明确的键时替换低优先级值。
func (o *AudioObservation) selectTag(key tagKey, name, value string) bool {
	if key.field == "" || value == "" {
		return false
	}
	if o.scanInput.selected == nil {
		o.scanInput.selected = make(map[string]selectedTag)
	}
	previous := o.scanInput.selected[key.field].priority
	if previous != 0 && previous <= key.priority {
		return false
	}
	o.scanInput.selected[key.field] = selectedTag{name: name, value: value, priority: key.priority}
	return true
}
