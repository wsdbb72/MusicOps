package app

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/trackersearch"
)

var (
	qualityBitDepthPattern   = regexp.MustCompile(`(?i)(?:\b|/)(16|24|32)[ -]?bit\b`)
	qualitySampleRatePattern = regexp.MustCompile(`(?i)(?:\b|/)(44\.1|48|88\.2|96|176\.4|192|352\.8|384)\s?k(?:hz)?\b|(?:\b|/)(?:16|24|32)\s*(?:-?\s*bit)?\s*/\s*(44\.1|48|88\.2|96|176\.4|192|352\.8|384)(?:/|\b)`)
	qualityBitratePattern    = regexp.MustCompile(`(?i)(?:\b|_)(64|96|128|160|192|224|256|320|1411)\s?(?:kbps|k)\b`)
	qualityHiResMarker       = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:hi-?res|hi_res|hires|高解析)(?:[^a-z0-9]|$)`)
	qualityLossyMarker       = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:lossy|mp3|mpeg|aac|opus|vorbis|ogg|wma)(?:[^a-z0-9]|$)|有损|有損`)
)

// 统一音质档位：Hi-Res 严格高于普通无损，普通无损严格高于有损。
const (
	qualityTierLossy    = 0
	qualityTierLossless = 1
	qualityTierHiRes    = 2
)

type candidateQualityRank struct {
	Lossless   int
	BitDepth   int
	SampleRate int
	BitRate    int
	Codec      int
	Free       int
	Seeders    int
	SiteOrder  int
	// LossySource 标记来源明确为有损转码（例如引擎写入的 -lossy 标记），
	// 即使容器是 FLAC 也必须排在任何无损候选之后。
	LossySource int
	// HiRes 标记标题/元数据中明确声明 Hi-Res 但缺少具体位深/采样率的候选。
	HiRes int
	// SourceOrder 是归一化后的流媒体来源顺序（数值越大越靠前），
	// 仅在音质完全相同时用于确定性排序。
	SourceOrder int
	// Title/ID 作为最终的确定性平局裁决，避免同一批输入不同顺序得到不同结果。
	Title string
	ID    string
}

// qualityTier 返回候选所属的统一音质档位。LossySource 或未标记无损时一律按有损处理。
func (r candidateQualityRank) qualityTier() int {
	if r.LossySource > 0 || r.Lossless <= 0 {
		return qualityTierLossy
	}
	if r.HiRes > 0 || r.BitDepth >= 24 || r.SampleRate > 44100 {
		return qualityTierHiRes
	}
	return qualityTierLossless
}

// normalizeQualityTieText 归一化最终平局裁决使用的标题/标识，保证排序可复现。
func normalizeQualityTieText(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(value)), " "))
}

// streamSourcePriority 返回来源在规范回退顺序中的优先级，数值越大越靠前。
func streamSourcePriority(source string) int {
	name := strings.ToLower(strings.TrimSpace(source))
	name = strings.TrimSuffix(name, "-lossy")
	order := downloadpolicy.CanonicalOrder()
	for index, item := range order {
		if item == name {
			return len(order) - index
		}
	}
	return 0
}

func hasHiResQualityMarker(text string) bool {
	return qualityHiResMarker.MatchString(strings.ToLower(text))
}

func hasLossyQualityMarker(text string) bool {
	return qualityLossyMarker.MatchString(strings.ToLower(text))
}

func isLosslessQualityText(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" || hasLossyQualityMarker(lower) {
		return false
	}
	for _, marker := range []string{"flac", "alac", "wav", "aiff", "dsd", "lossless", "无损", "無損"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return isLosslessCandidateFormat("", "", lower)
}

// streamCandidateQualityRank 将流媒体引擎/来源与质量标签转换为同一套排序键。
// 带有 -lossy 或明确有损标签的候选始终属于有损档，不能压过任何无损候选。
func streamCandidateQualityRank(source, quality string) candidateQualityRank {
	baseSource := strings.ToLower(strings.TrimSpace(source))
	baseSource = strings.TrimSuffix(baseSource, "-lossy")
	text := strings.ToLower(strings.TrimSpace(strings.TrimSpace(source) + " " + quality))
	rank := candidateQualityRank{SourceOrder: streamSourcePriority(baseSource)}
	if strings.Contains(strings.ToLower(source), "-lossy") || hasLossyQualityMarker(text) {
		rank.LossySource = 1
		return rank
	}
	if !isLosslessQualityText(text) {
		return rank
	}
	rank.Lossless, rank.BitDepth, rank.SampleRate = 1, 16, 44100
	if bits := firstQualityInt(qualityBitDepthPattern, text); bits > 0 {
		rank.BitDepth = bits
	}
	if rate := firstQualityRate(text); rate > 0 {
		rank.SampleRate = rate
	}
	if hasHiResQualityMarker(text) || rank.BitDepth >= 24 || rank.SampleRate > 44100 {
		rank.HiRes = 1
	}
	return rank
}

// streamSongQualityRank 在来源质量标签基础上合并引擎返回的可选位深/采样率元数据。
func streamSongQualityRank(song streamSong) candidateQualityRank {
	rank := streamCandidateQualityRank(song.Source, song.Quality)
	if song.BitDepth > 0 || song.SampleRate > 0 {
		if rank.LossySource > 0 {
			return rank
		}
		rank.Lossless, rank.BitDepth, rank.SampleRate = 1, 16, 44100
		if song.BitDepth > 0 {
			rank.BitDepth = song.BitDepth
		}
		if song.SampleRate > 0 {
			rank.SampleRate = song.SampleRate
		}
		if rank.BitDepth >= 24 || rank.SampleRate > 44100 {
			rank.HiRes = 1
		}
	}
	rank.Title = normalizeQualityTieText(song.Name)
	rank.ID = normalizeQualityTieText(song.ID)
	return rank
}

// acquireCandidateQualityRank 解析持久化候选的质量说明，用于恢复质量优先顺序。
func acquireCandidateQualityRank(candidate AcquireCandidate) candidateQualityRank {
	text := strings.ToLower(strings.TrimSpace(candidate.Quality))
	rank := candidateQualityRank{
		SiteOrder:   siteOrder(candidate.Site),
		SourceOrder: streamSourcePriority(candidate.Site),
		Title:       normalizeQualityTieText(candidate.Title),
		ID:          normalizeQualityTieText(candidate.Site + "\x00" + candidate.CandidateID),
	}
	if text == "" {
		return rank
	}
	if hasLossyQualityMarker(text) && !strings.Contains(text, "lossless") {
		rank.BitRate = lossyBitrate(text)
		return rank
	}
	if !isLosslessQualityText(text) {
		rank.BitRate = lossyBitrate(text)
		return rank
	}
	rank.Lossless, rank.BitDepth, rank.SampleRate = 1, 16, 44100
	if bits := firstQualityInt(qualityBitDepthPattern, text); bits > 0 {
		rank.BitDepth = bits
	}
	if rate := firstQualityRate(text); rate > 0 {
		rank.SampleRate = rate
	}
	if hasHiResQualityMarker(text) || rank.BitDepth >= 24 || rank.SampleRate > 44100 {
		rank.HiRes = 1
	}
	return rank
}

func candidateQuality(plan SearchPlan, site string, candidate trackersearch.Candidate) (candidateQualityRank, bool) {
	text := strings.ToLower(strings.Join([]string{
		candidate.Title, mediaText(candidate.Media, "format"), mediaText(candidate.Media, "encoding"),
		mediaText(candidate.Media, "media"),
	}, " "))
	format := strings.ToUpper(strings.TrimSpace(mediaText(candidate.Media, "format")))
	encoding := strings.ToLower(mediaText(candidate.Media, "encoding"))
	lossless := isLosslessCandidateFormat(format, encoding, text)
	rank := candidateQualityRank{
		SiteOrder: siteOrder(site),
		Title:     normalizeQualityTieText(candidate.Title),
		ID:        normalizeQualityTieText(candidate.CandidateID),
	}
	switch format {
	case "DSD":
		rank.Codec = 9
	case "FLAC":
		rank.Codec = 8
	case "ALAC":
		rank.Codec = 7
	case "WAV", "AIFF":
		rank.Codec = 6
	case "OPUS":
		rank.Codec = 5
	case "AAC", "OGG", "VORBIS":
		rank.Codec = 4
	case "MP3":
		rank.Codec = 3
	}
	if lossless || format == "" && strings.Contains(text, "lossless") {
		rank.Lossless, rank.BitDepth, rank.SampleRate = 1, 16, 44100
	}
	if bits := firstQualityInt(qualityBitDepthPattern, text); bits > 0 {
		rank.BitDepth = bits
	}
	if bits := numericMedia(candidate.Media, "bitDepth", "bitsPerSample"); bits > 0 {
		rank.BitDepth = bits
	}
	if rate := firstQualityRate(text); rate > 0 {
		rank.SampleRate = rate
	}
	if rate := numericMedia(candidate.Media, "sampleRate", "samplingRate"); rate > 0 {
		rank.SampleRate = rate
	}
	if lossless && (format == "DSD" || hasHiResQualityMarker(text) || rank.BitDepth >= 24 || rank.SampleRate > 44100) {
		rank.HiRes = 1
	}
	if !lossless {
		rank.BitRate = lossyBitrate(text)
		if bitrate := numericMedia(candidate.Media, "bitrate", "bitRate"); bitrate > 0 {
			if bitrate < 1000 {
				bitrate *= 1000
			}
			rank.BitRate = bitrate
		}
	}
	seeders := 0
	if candidate.Seeders != nil {
		seeders = *candidate.Seeders
	}
	rank.Seeders = seeders
	free := candidateIsFree(candidate.SiteFlags)
	if free {
		rank.Free = 1
	}
	canToken, canTokenKnown := optionalMediaFlag(candidate.SiteFlags, "canUseToken")
	tokenSite := site == "dicmusic" || site == "orpheus"
	if tokenSite {
		// FL is mandatory on these sites. A non-free row that explicitly
		// cannot use the FL button, cannot fund the reservation, or has no
		// seeders must not block a lower-quality candidate that can complete.
		if !free && canTokenKnown && !canToken {
			return rank, false
		}
		if !free && seeders <= 0 {
			return rank, false
		}
	} else if site != "open.cd" && seeders <= 0 {
		return rank, false
	}
	return rank, true
}

func mediaText(media map[string]any, key string) string {
	if media == nil {
		return ""
	}
	switch value := media[key].(type) {
	case string:
		return strings.TrimSpace(value)
	case int:
		return strconv.Itoa(value)
	case int64:
		return strconv.FormatInt(value, 10)
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	default:
		return ""
	}
}

func numericMedia(media map[string]any, keys ...string) int {
	for _, key := range keys {
		value := mediaText(media, key)
		if value == "" {
			continue
		}
		value = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(value), "hz"))
		if parsed, err := strconv.Atoi(value); err == nil {
			return parsed
		}
	}
	return 0
}

func isLosslessCandidateFormat(format, encoding, text string) bool {
	if strings.Contains(encoding, "lossless") || strings.Contains(text, "lossless") || strings.Contains(text, "无损") {
		return true
	}
	switch format {
	case "FLAC", "ALAC", "WAV", "AIFF", "DSD":
		return true
	}
	if strings.Contains(text, "hi-res") || strings.Contains(text, "hires") || strings.Contains(text, "24/96") || strings.Contains(text, "24/192") {
		return !strings.Contains(text, "mp3")
	}
	return false
}

func firstQualityInt(pattern *regexp.Regexp, text string) int {
	match := pattern.FindStringSubmatch(text)
	if len(match) < 2 {
		return 0
	}
	value, _ := strconv.Atoi(match[1])
	return value
}

func firstQualityRate(text string) int {
	match := qualitySampleRatePattern.FindStringSubmatch(text)
	for index := 1; index < len(match); index++ {
		if match[index] == "" {
			continue
		}
		value, _ := strconv.ParseFloat(match[index], 64)
		return int(value * 1000)
	}
	return 0
}

func lossyBitrate(text string) int {
	if match := qualityBitratePattern.FindStringSubmatch(text); len(match) > 1 {
		value, _ := strconv.Atoi(match[1])
		return value * 1000
	}
	upper := strings.ToUpper(text)
	switch {
	case strings.Contains(upper, "V0") || strings.Contains(upper, "VBR V0"):
		return 245000
	case strings.Contains(upper, "V1"):
		return 225000
	case strings.Contains(upper, "V2"):
		return 190000
	case strings.Contains(upper, "INSANE"):
		return 320000
	case strings.Contains(upper, "EXTREME"):
		return 245000
	case strings.Contains(upper, "STANDARD"):
		return 190000
	}
	return 0
}

func candidateIsFree(flags map[string]any) bool {
	for _, key := range []string{"isPersonalFreeleech", "isFreeleech", "personal_freeleech", "freeleech"} {
		if mediaFlag(flags, key) {
			return true
		}
	}
	return false
}

func optionalMediaFlag(flags map[string]any, key string) (bool, bool) {
	if flags == nil {
		return false, false
	}
	value, found := flags[key]
	if !found {
		return false, false
	}
	switch item := value.(type) {
	case bool:
		return item, true
	case float64:
		return item != 0, true
	case int:
		return item != 0, true
	case int64:
		return item != 0, true
	case string:
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "1", "true", "yes":
			return true, true
		case "0", "false", "no":
			return false, true
		default:
			return false, false
		}
	default:
		// 非标量或未知类型视为未明确表态，避免误判为“明确不可用”。
		return false, false
	}
}

func mediaFlag(flags map[string]any, key string) bool {
	if flags == nil {
		return false
	}
	switch value := flags[key].(type) {
	case bool:
		return value
	case float64:
		return value != 0
	case int:
		return value != 0
	case string:
		value = strings.ToLower(strings.TrimSpace(value))
		return value == "1" || value == "true" || value == "yes"
	default:
		return false
	}
}

func siteOrder(site string) int {
	switch site {
	case "open.cd":
		return 0
	case "dicmusic":
		return 1
	case "orpheus":
		return 2
	case "redacted":
		return 3
	default:
		return 9
	}
}

func candidateQualityLabel(rank candidateQualityRank, candidate trackersearch.Candidate) string {
	format := strings.ToUpper(strings.TrimSpace(mediaText(candidate.Media, "format")))
	if rank.Lossless > 0 {
		label := format + " 无损"
		if rank.BitDepth > 0 {
			label += fmt.Sprintf(" %d-bit", rank.BitDepth)
		}
		if rank.SampleRate > 0 {
			label += fmt.Sprintf("/%g kHz", float64(rank.SampleRate)/1000)
		}
		return strings.TrimSpace(label)
	}
	if rank.BitRate > 0 {
		return fmt.Sprintf("%s %d kbps", format, (rank.BitRate+500)/1000)
	}
	if format != "" {
		return format
	}
	return mediaText(candidate.Media, "encoding")
}

// compareCandidateSoundQuality 只比较音频音质本身（档位、位深、采样率、码率、
// 编码），不包含免费/做种/站点/来源顺序等偏好，供“是否值得替换”判断使用。
func compareCandidateSoundQuality(a, b candidateQualityRank) int {
	av := []int{a.qualityTier(), a.Lossless, a.BitDepth, a.SampleRate, a.BitRate, a.Codec}
	bv := []int{b.qualityTier(), b.Lossless, b.BitDepth, b.SampleRate, b.BitRate, b.Codec}
	for i := range av {
		if av[i] != bv[i] {
			return av[i] - bv[i]
		}
	}
	return 0
}

func compareCandidateQuality(a, b candidateQualityRank) int {
	if diff := compareCandidateSoundQuality(a, b); diff != 0 {
		return diff
	}
	av := []int{a.Free, a.Seeders, -a.SiteOrder, a.SourceOrder}
	bv := []int{b.Free, b.Seeders, -b.SiteOrder, b.SourceOrder}
	for i := range av {
		if av[i] != bv[i] {
			return av[i] - bv[i]
		}
	}
	// 确定性平局裁决：归一化标题、再归一化候选标识按字典序靠前者优先。
	if a.Title != b.Title {
		if a.Title < b.Title {
			return 1
		}
		return -1
	}
	if a.ID != b.ID {
		if a.ID < b.ID {
			return 1
		}
		return -1
	}
	return 0
}
