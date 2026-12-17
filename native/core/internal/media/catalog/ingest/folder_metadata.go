package ingest

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

// folderMetadata 保存从目录名识别出的专辑信息，用于补充缺失的发行字段。
// 匹配到专辑格式的普通目录沿用专辑归组。
type folderMetadata struct {
	AlbumArtist string
	Album       string
	Year        int
	SourceType  string
	MediaType   string
	Edition     string
	Label       string
	Catalog     string
	discCount   int
	format      string
	provider    string
	bitDepth    string
	pattern     string
}

const folderMetadataMaxBytes = 1024

var (
	folderEACPattern           = regexp.MustCompile(`^\[EAC\]\[([^\]]+)\]\[([^\]]+)\]\[([^\]]+)\]\[([^\]]+)\](?:\[([^\]]*)\])?`)
	folderJPPTPattern          = regexp.MustCompile(`^\[([^\]]+)\]\[([^\]]*)\]\[([^\]]+)\]\[([^\]]+)\](?:\[([^\]]*)\])?(?:\[([^\]]+)\])?`)
	folderJPPTDashPattern      = regexp.MustCompile(`^\[([^\]]+)\]\s*(.+?)\s+-\s+(.+?)\s+((?:\[[^\]]+\])+)$`)
	folderDateTitlePattern     = regexp.MustCompile(`^\[([^\]]+)\]\s*(.+?)\s+((?:\[[^\]]+\]\s*)+)$`)
	folderWebDLPattern         = regexp.MustCompile(`^(.+?)\s+-\s+(.+?)\s+\((\d{4})\)\s+-\s+WEB-DL\s+-\s+(\d+)(?:bit)?\s+(\w+)`)
	folderDICPattern           = regexp.MustCompile(`^(.+?)\s+-\s+(.+?)\s+\((\d{4})\)\s+-\s+(\w+)\s+(\w+)\s+\[([^\]]+)\]$`)
	folderDICVariant2Pattern   = regexp.MustCompile(`^(.+?)\s+-\s+(.+?)\s+\((\d{4})\)\s+\[([^\]]+)\]\s+\{([^}]+)\}$`)
	folderDICVariant3Pattern   = regexp.MustCompile(`^(.+?)\s+-\s+(.+?)\s+\((\d{4})\)\s+\{([^}]+)\}(?:\s+\[([^\]]+)\])?$`)
	folderBracketSuffixPattern = regexp.MustCompile(`^(.+?)\s+-\s+(.+?)\s+\((\d{4})\)\s+((?:\[[^\]]+\]\s*)+)$`)
	folderYearAlbumPattern     = regexp.MustCompile(`^(?:(.+?)\s+-\s+)?((?:19|20)\d{2})\s+-\s+(.+)$`)
	folderBracketYearPattern   = regexp.MustCompile(`^\[((?:19|20)\d{2})\]\s*(.+)$`)
	folderSimplePattern        = regexp.MustCompile(`^(.+?)\s+-\s+(.+?)(?:\s*\((\d{4})\))?$`)
	folderBracketFieldPattern  = regexp.MustCompile(`\[([^\]]+)\]`)
	folderCatalogPattern       = regexp.MustCompile(`(?i)(?:^| )([A-Z]{2,}[A-Z0-9]*(?:-\d+)+|[A-Z]{2,}-?\d+|[A-Z]-\d{2,}|\d{3,}(?: \d+)+|\d{10,})$`)
	folderBitDepthPattern      = regexp.MustCompile(`(?i)^\d+bit$`)
	folderBitDepthTokenPattern = regexp.MustCompile(`(?i)(\d+)\s*bit`)
	folderMediaPattern         = regexp.MustCompile(`(?i)^(?:([1-9]\d?)\s*(?:[x×]\s*)?)?(CD|Vinyl|SACD|Blu-ray|DVD)$|^(?i:WEB)$`)
)

func parseFolderMetadata(name string) (folderMetadata, bool) {
	if len(name) == 0 || len(name) > folderMetadataMaxBytes {
		return folderMetadata{}, false
	}
	if match := folderEACPattern.FindStringSubmatch(name); match != nil {
		result := folderMetadata{AlbumArtist: match[3], Album: match[4], Catalog: metadata.NormalizeValue(match[2]), MediaType: "cd", pattern: "EAC"}
		if format := folderFormat(result.Catalog); format != "" {
			result.format, result.Catalog = format, ""
		}
		applyFolderDate(match[1], &result)
		result.Edition = match[5]
		return finishFolderMetadata(result), true
	}
	if match := folderJPPTPattern.FindStringSubmatch(name); match != nil {
		result := folderMetadata{AlbumArtist: match[3], Album: match[4], pattern: "JP-PT"}
		if isUpperFolderReleaseKind(match[2]) {
			result.Album, result.AlbumArtist = match[3], match[4]
		}
		applyFolderDate(match[1], &result)
		applyFolderBracketField(match[5], &result)
		applyFolderBracketField(match[6], &result)
		return finishFolderMetadata(result), true
	}
	if match := folderJPPTDashPattern.FindStringSubmatch(name); match != nil {
		result := folderMetadata{AlbumArtist: match[2], Album: match[3], pattern: "JP-PT-Dash"}
		applyFolderDate(match[1], &result)
		for _, field := range folderBracketFields(match[4]) {
			applyFolderBracketField(field, &result)
		}
		return finishFolderMetadata(result), true
	}
	if match := folderDateTitlePattern.FindStringSubmatch(name); match != nil {
		result := folderMetadata{Album: match[2], pattern: "Date-Title-Bracket"}
		applyFolderDate(match[1], &result)
		for _, field := range folderBracketFields(match[3]) {
			applyFolderBracketField(field, &result)
		}
		return finishFolderMetadata(result), true
	}
	if match := folderWebDLPattern.FindStringSubmatch(name); match != nil {
		year, _ := strconv.Atoi(match[3])
		return finishFolderMetadata(folderMetadata{AlbumArtist: match[1], Album: match[2], Year: year, MediaType: "web", bitDepth: match[4] + "bit", format: match[5], pattern: "WEB-DL"}), true
	}
	if match := folderDICPattern.FindStringSubmatch(name); match != nil {
		year, _ := strconv.Atoi(match[3])
		result := folderMetadata{AlbumArtist: match[1], Album: match[2], Year: year, MediaType: match[4], format: match[5], pattern: "DIC"}
		parseFolderExtraFields(match[6], &result)
		return finishFolderMetadata(result), true
	}
	if match := folderDICVariant2Pattern.FindStringSubmatch(name); match != nil {
		year, _ := strconv.Atoi(match[3])
		result := folderMetadata{AlbumArtist: match[1], Album: match[2], Year: year, pattern: "DIC-Variant"}
		applyFolderBracketField(match[4], &result)
		parseFolderExtraFields(match[5], &result)
		return finishFolderMetadata(result), true
	}
	if match := folderDICVariant3Pattern.FindStringSubmatch(name); match != nil {
		year, _ := strconv.Atoi(match[3])
		result := folderMetadata{AlbumArtist: match[1], Album: match[2], Year: year, pattern: "DIC-Variant"}
		parseFolderExtraFields(match[4], &result)
		applyFolderBracketField(match[5], &result)
		return finishFolderMetadata(result), true
	}
	if match := folderBracketSuffixPattern.FindStringSubmatch(name); match != nil {
		year, _ := strconv.Atoi(match[3])
		result := folderMetadata{AlbumArtist: match[1], Album: match[2], Year: year, pattern: "Bracket-Suffix"}
		for _, field := range folderBracketFields(match[4]) {
			applyFolderBracketField(field, &result)
		}
		return finishFolderMetadata(result), true
	}
	if match := folderYearAlbumPattern.FindStringSubmatch(name); match != nil {
		year, _ := strconv.Atoi(match[2])
		return finishFolderMetadata(folderMetadata{AlbumArtist: match[1], Year: year, Album: match[3]}), true
	}
	if match := folderBracketYearPattern.FindStringSubmatch(name); match != nil {
		year, _ := strconv.Atoi(match[1])
		return finishFolderMetadata(folderMetadata{Year: year, Album: match[2]}), true
	}
	if match := folderSimplePattern.FindStringSubmatch(name); match != nil {
		year, _ := strconv.Atoi(match[3])
		return finishFolderMetadata(folderMetadata{AlbumArtist: match[1], Album: match[2], Year: year, pattern: "Simple"}), true
	}
	return folderMetadata{}, false
}

func finishFolderMetadata(result folderMetadata) folderMetadata {
	result.AlbumArtist = metadata.StripFormatNoise(result.AlbumArtist)
	result.Album = metadata.StripFormatNoise(result.Album)
	result.MediaType = metadata.NormalizeMediaType(result.MediaType)
	result.SourceType = folderSourceType(result.MediaType)
	result.Edition = metadata.NormalizeValue(result.Edition)
	result.Label = metadata.NormalizeValue(result.Label)
	result.Catalog = metadata.NormalizeValue(result.Catalog)
	result.format = strings.ToLower(metadata.NormalizeValue(result.format))
	return result
}

func folderSourceType(media string) string {
	switch media {
	case "web", "cd", "sacd", "vinyl":
		return media
	default:
		return ""
	}
}

func applyFolderDate(value string, result *folderMetadata) {
	if result == nil {
		return
	}
	value = strings.TrimSpace(value)
	if len(value) >= 6 && value[:2] >= "00" && value[:2] <= "49" {
		result.Year, _ = strconv.Atoi("20" + value[:2])
	} else if len(value) >= 6 && value[:2] >= "50" && value[:2] <= "99" {
		result.Year, _ = strconv.Atoi("19" + value[:2])
	}
	if (len(value) == 4 || len(value) >= 8) && value[:4] >= "1900" && value[:4] <= "2099" {
		result.Year, _ = strconv.Atoi(value[:4])
	}
}

func isUpperFolderReleaseKind(value string) bool {
	trimmed := strings.TrimSpace(value)
	switch strings.ToLower(trimmed) {
	case "album", "single", "ep", "ost", "soundtrack", "hi-res", "hires":
		return trimmed == strings.ToUpper(trimmed)
	default:
		return false
	}
}

func folderBracketFields(value string) []string {
	matches := folderBracketFieldPattern.FindAllStringSubmatch(value, -1)
	result := make([]string, 0, len(matches))
	for _, match := range matches {
		if field := metadata.NormalizeValue(match[1]); field != "" {
			result = append(result, field)
		}
	}
	return result
}

func applyFolderBracketField(field string, result *folderMetadata) {
	if result == nil {
		return
	}
	field = metadata.NormalizeValue(field)
	if applyFolderMedia(field, result) {
		return
	}
	bundleMedia := folderMediaFromBundle(field)
	if bundleMedia != "" {
		result.MediaType = bundleMedia
	}
	format := folderFormat(field)
	edition, catalog := splitFolderCatalog(field)
	switch {
	case field == "":
		return
	case isFolderProvider(field):
		result.provider = field
	case format != "":
		result.format = format
	case catalog != "":
		result.Catalog = catalog
		appendFolderEdition(result, edition)
	case folderBitDepthPattern.MatchString(field):
		result.bitDepth = strings.ToLower(field)
	default:
		if format := folderBundleFormat(field); format != "" {
			result.format = format
			if bitDepth := folderBitDepth(field); bitDepth != "" {
				result.bitDepth = bitDepth
			}
			if result.MediaType == "" && folderBundleHasToken(field, "LOG") {
				result.MediaType = "cd"
			}
			return
		}
		if bundleMedia != "" {
			return
		}
		appendFolderEdition(result, field)
	}
}

func appendFolderEdition(result *folderMetadata, edition string) {
	if edition == "" {
		return
	}
	if result.Edition == "" {
		result.Edition = edition
	} else {
		result.Edition += ", " + edition
	}
}

func splitFolderCatalog(field string) (edition, catalog string) {
	match := folderCatalogPattern.FindStringSubmatchIndex(field)
	if match == nil {
		return "", ""
	}
	catalog = field[match[2]:]
	if folderFormat(catalog) != "" {
		return "", ""
	}
	if strings.Contains(catalog, " ") && len(strings.ReplaceAll(catalog, " ", "")) < 8 {
		return "", ""
	}
	return field[:match[0]], catalog
}

func applyFolderMedia(field string, result *folderMetadata) bool {
	match := folderMediaPattern.FindStringSubmatch(field)
	if match == nil {
		return false
	}
	result.MediaType = match[2]
	if result.MediaType == "" {
		result.MediaType = "web"
	}
	result.discCount, _ = strconv.Atoi(match[1])
	return true
}

func folderMediaFromBundle(value string) string {
	for _, token := range folderBundleTokens(value) {
		switch token {
		case "CD":
			return "cd"
		case "WEB":
			return "web"
		case "VINYL", "LP":
			return "vinyl"
		case "SACD":
			return "sacd"
		}
	}
	return ""
}

func folderBundleHasToken(value, expected string) bool {
	for _, token := range folderBundleTokens(value) {
		if token == expected {
			return true
		}
	}
	return false
}

func folderBundleTokens(value string) []string {
	return strings.FieldsFunc(strings.ToUpper(value), func(character rune) bool {
		return !((character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9'))
	})
}

func folderFormat(value string) string {
	format := folderBundleFormat(value)
	if suffix, ok := strings.CutPrefix(strings.ToLower(value), format); ok && strings.Trim(suffix, "0123456789") == "" {
		return format
	}
	return ""
}

func folderBundleFormat(value string) string {
	lower := strings.ToLower(value)
	for _, format := range []string{"flac", "mp3", "wav", "aac", "dsd"} {
		if strings.Contains(lower, format) {
			return format
		}
	}
	return ""
}

func folderBitDepth(value string) string {
	match := folderBitDepthTokenPattern.FindStringSubmatch(value)
	if match == nil {
		return ""
	}
	return strings.ToLower(match[1] + "bit")
}

func isFolderProvider(value string) bool {
	token := strings.NewReplacer(" ", "", "-", "", "_", "", ".", "", "/", "", "　", "").Replace(strings.ToLower(strings.TrimSpace(value)))
	switch token {
	case "netease", "neteasecloud", "neteasecloudmusic", "网易云", "网易云音乐", "qqmusic", "qq音乐", "applemusic", "itunes", "mora", "qobuz", "tidal", "bandcamp", "spotify", "deezer", "amazonmusic", "amazon", "ototoy", "booth", "hdtracks", "xiami", "虾米", "虾米音乐", "kugou", "酷狗", "酷狗音乐", "kuwo", "酷我", "酷我音乐", "linemusic":
		return true
	default:
		return false
	}
}

func parseFolderExtraFields(extra string, result *folderMetadata) {
	if result == nil {
		return
	}
	fields := make([]string, 0)
	for _, field := range strings.Split(extra, ",") {
		if field = metadata.NormalizeValue(field); field != "" {
			fields = append(fields, field)
		}
	}
	catalogIndex := -1
	unknown := make([]int, 0)
	edition := make([]string, len(fields))
	for index, field := range fields {
		if applyFolderMedia(field, result) {
			continue
		}
		format := folderFormat(field)
		switch {
		case format != "":
			result.format = format
		case folderBitDepthPattern.MatchString(field):
			result.bitDepth = strings.ToLower(field)
		case isFolderProvider(field):
			result.provider = field
		default:
			version, catalog := splitFolderCatalog(field)
			if catalog == "" {
				unknown = append(unknown, index)
				continue
			}
			result.Catalog = catalog
			catalogIndex = index
			edition[index] = version
		}
	}
	for _, index := range unknown {
		switch {
		case catalogIndex > 0 && index == catalogIndex-1:
			result.Label = fields[index]
		case len(unknown) == 1 && result.Catalog != "":
			result.Label = fields[index]
		default:
			edition[index] = fields[index]
		}
	}
	if result.Label == "" && len(unknown) > 1 {
		last := unknown[len(unknown)-1]
		result.Label = edition[last]
		edition[last] = ""
	}
	for _, field := range edition {
		appendFolderEdition(result, field)
	}
}
