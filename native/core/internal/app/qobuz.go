package app

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
	"github.com/wsdbb72/MusicOps/native/core/internal/songversion"
	"github.com/wsdbb72/MusicOps/native/core/internal/textnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func (a *App) qobuzClientFor() *qobuz.Client {
	a.qobuzClientMu.Lock()
	defer a.qobuzClientMu.Unlock()
	if a.qobuzClient == nil {
		// Use http.DefaultTransport (wrapped by netproxy.Install) so Qobuz
		// always honors dynamic outbound proxy settings, while decoupling
		// metadata API timeout from large Hi-Res FLAC stream downloads.
		a.qobuzClient = qobuz.NewClient(qobuz.Config{
			HTTPClient:         &http.Client{Timeout: 35 * time.Second},
			DownloadHTTPClient: &http.Client{Timeout: 10 * time.Minute},
			Now:                a.now,
		})
	}
	return a.qobuzClient
}

// shouldTryQobuzPriority reports whether a search job should try Qobuz first,
// ahead of both the four private trackers and any other streaming fallback.
func (a *App) shouldTryQobuzPriority(job workflow.Job, plan SearchPlan) bool {
	if plan.Synthetic || plan.NeteaseOnly || !plan.Identity.IdentityConfirmed {
		return false
	}
	if !a.qobuzEnabledAndSaved() {
		return false
	}
	if strings.TrimSpace(plan.PlaylistTrack) != "" {
		return true
	}
	switch job.Scene {
	case "playlist", "fill", "upgrade", "expand":
		return true
	default:
		return false
	}
}

var streamingFeatBracketExpr = regexp.MustCompile(`(?i)\s*[\(\[（【]\s*(?:feat\.?|ft\.?|featuring)\s+[^\(\)\[\]（）【】]+[\)\]）】]`)

func cleanStreamingSearchTitle(raw string) string {
	cleaned := songversion.StripPromoAnnotations(strings.TrimSpace(raw))
	cleaned = streamingFeatBracketExpr.ReplaceAllString(cleaned, "")
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		return strings.TrimSpace(raw)
	}
	return cleaned
}

func qobuzSearchQueries(plan SearchPlan) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 5)
	add := func(raw string) {
		q := strings.TrimSpace(raw)
		if q == "" {
			return
		}
		key := strings.ToLower(q)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, q)
	}
	trackTitle := strings.TrimSpace(neteasePlaylistTitle(plan))
	if trackTitle == "" {
		trackTitle = strings.TrimSpace(plan.ExpectedTitle)
	}
	cleanTitle := cleanStreamingSearchTitle(trackTitle)
	primaryArtist := ""
	if credits := streamCreditArtists(plan.ExpectedArtist); len(credits) > 0 {
		primaryArtist = strings.TrimSpace(credits[0])
	}
	if primaryArtist == "" {
		primaryArtist = strings.TrimSpace(strings.SplitN(strings.TrimSpace(plan.ExpectedArtist), " / ", 2)[0])
	}
	latinArtist := artistnorm.LatinAlias(primaryArtist)
	if primaryArtist != "" && cleanTitle != "" {
		add(primaryArtist + " " + cleanTitle)
	}
	// 日文曲名/艺人常见全角英文、半角片假名、组合浊音等兼容字符；Qobuz
	// 索引用 NFKC 归一后的写法命中率更高，保留原文后再追加归一化变体。
	if normalizedArtist := textnorm.Normalize(primaryArtist); normalizedArtist != "" {
		if normalizedTitle := textnorm.Normalize(cleanTitle); normalizedTitle != "" {
			add(normalizedArtist + " " + normalizedTitle)
		}
	}
	if primaryArtist != "" && trackTitle != "" && trackTitle != cleanTitle {
		add(primaryArtist + " " + trackTitle)
	}
	if latinArtist != "" && !strings.EqualFold(latinArtist, primaryArtist) && cleanTitle != "" {
		add(latinArtist + " " + cleanTitle)
	}
	if primaryArtist != "" && cleanTitle != "" {
		if normalizedArtist := textnorm.Normalize(primaryArtist); normalizedArtist != "" {
			if normalizedTitle := textnorm.Normalize(cleanTitle); normalizedTitle != "" {
				add(normalizedTitle + " " + normalizedArtist)
			}
		}
	}
	if cleanTitle != "" {
		add(cleanTitle)
		add(textnorm.Normalize(cleanTitle))
	}
	if trackTitle != "" && trackTitle != cleanTitle {
		add(trackTitle)
	}
	add(plan.Query)
	return out
}

func isGenericAlbumArtist(artist string) bool {
	folded := strings.ToLower(strings.TrimSpace(artist))
	switch folded {
	case "", "various artists", "various", "va", "v.a.", "群星", "合辑", "合集", "电影原声", "原声带":
		return true
	default:
		return false
	}
}

// qobuzTrackQualityRank 将 Qobuz 曲目元数据换算成统一音质排序键，
// 高于 44.1kHz 或 24bit 的曲目严格归入 Hi-Res 档。
func qobuzTrackQualityRank(track qobuz.Track) candidateQualityRank {
	bits := track.MaxBitDepth
	rate := int(math.Round(track.MaxSamplingRate * 1000))
	rank := candidateQualityRank{Lossless: 1, BitDepth: bits, SampleRate: rate}
	if track.HiresStreamable || bits >= 24 || rate > 44100 {
		rank.HiRes = 1
	}
	if rank.BitDepth == 0 {
		rank.BitDepth = 16
	}
	if rank.SampleRate == 0 {
		rank.SampleRate = 44100
	}
	rank.Title = normalizeQualityTieText(track.FullTitle())
	rank.ID = normalizeQualityTieText(track.ID)
	rank.SourceOrder = streamSourcePriority("qobuz")
	return rank
}

// qobuzFileQualityRank 根据 getFileUrl 返回的格式/位深/采样率得到实际音质。
// 服务端偶尔只返回 format_id 而省略 bit_depth/sampling_rate，此时按格式回退推断。
func qobuzFileQualityRank(res qobuz.FileURLResult) candidateQualityRank {
	bits := res.BitDepth
	rate := int(math.Round(res.SamplingRate * 1000))
	switch res.FormatID {
	case qobuz.FormatFLAC24_192:
		if bits < 24 {
			bits = 24
		}
		if rate <= 44100 {
			rate = 192000
		}
	case qobuz.FormatFLAC24_96:
		if bits < 24 {
			bits = 24
		}
		if rate <= 44100 {
			rate = 96000
		}
	case qobuz.FormatFLAC16:
		if bits == 0 {
			bits = 16
		}
		if rate == 0 {
			rate = 44100
		}
	}
	if bits == 0 && rate == 0 {
		bits, rate = 16, 44100
	}
	rank := candidateQualityRank{Lossless: 1, BitDepth: bits, SampleRate: rate}
	if bits >= 24 || rate > 44100 || res.FormatID == qobuz.FormatFLAC24_96 || res.FormatID == qobuz.FormatFLAC24_192 {
		rank.HiRes = 1
	}
	return rank
}

// localAudioStreamProbe 允许单测注入本地音频流编解码器探测实现；默认先用纯 Go 解析
// MP4/M4A 的 stsd/alac box，必要时回退 ffprobe。
var localAudioStreamProbe = probeLocalAudioStream

func probeLocalAudioStream(path string) (codec string, bitDepth int, sampleRate int, ok bool) {
	if strings.TrimSpace(path) == "" {
		return "", 0, 0, false
	}
	if c, bits, rate, found := probeMP4AudioStream(path); found {
		return c, bits, rate, true
	}
	probe, err := gamdlFFprobePath()
	if err != nil {
		return "", 0, 0, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := hideChildWindow(exec.CommandContext(ctx, probe,
		"-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=codec_name,sample_rate,bits_per_raw_sample,bits_per_sample",
		"-of", "json", path)).Output()
	if err != nil {
		return "", 0, 0, false
	}
	var decoded struct {
		Streams []struct {
			CodecName        string `json:"codec_name"`
			SampleRate       string `json:"sample_rate"`
			BitsPerRawSample string `json:"bits_per_raw_sample"`
			BitsPerSample    int    `json:"bits_per_sample"`
		} `json:"streams"`
	}
	if json.Unmarshal(out, &decoded) != nil || len(decoded.Streams) == 0 {
		return "", 0, 0, false
	}
	st := decoded.Streams[0]
	c := strings.ToLower(strings.TrimSpace(st.CodecName))
	if c == "" {
		return "", 0, 0, false
	}
	rate, _ := strconv.Atoi(strings.TrimSpace(st.SampleRate))
	bits, _ := strconv.Atoi(strings.TrimSpace(st.BitsPerRawSample))
	if bits <= 0 {
		bits = st.BitsPerSample
	}
	return c, bits, rate, true
}

// probeMP4AudioStream 纯 Go 扫描 MP4/M4A 顶层 moov -> stsd，零外部依赖精确区分
// ALAC（含位深/采样率）与有损 AAC，避免无 ffprobe 时误判 24/192 ALAC。
func probeMP4AudioStream(path string) (codec string, bitDepth int, sampleRate int, ok bool) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, 0, false
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() < 16 {
		return "", 0, 0, false
	}
	fileSize := stat.Size()
	var offset int64
	const maxMoovBytes = 16 << 20
	for offset+8 <= fileSize {
		var hdr [8]byte
		if _, err := file.ReadAt(hdr[:], offset); err != nil {
			break
		}
		boxSize := int64(binary.BigEndian.Uint32(hdr[0:4]))
		boxType := string(hdr[4:8])
		headerSize := int64(8)
		if boxSize == 1 {
			if offset+16 > fileSize {
				break
			}
			var ext [8]byte
			if _, err := file.ReadAt(ext[:], offset+8); err != nil {
				break
			}
			boxSize = int64(binary.BigEndian.Uint64(ext[:]))
			headerSize = 16
		} else if boxSize == 0 {
			boxSize = fileSize - offset
		}
		if boxSize < headerSize || offset+boxSize > fileSize {
			break
		}
		if boxType == "moov" {
			payloadSize := boxSize - headerSize
			if payloadSize <= 0 || payloadSize > maxMoovBytes {
				return "", 0, 0, false
			}
			buf := make([]byte, payloadSize)
			if _, err := file.ReadAt(buf, offset+headerSize); err != nil {
				return "", 0, 0, false
			}
			return parseMP4ContainerAudio(buf, 0)
		}
		offset += boxSize
	}
	return "", 0, 0, false
}

func parseMP4ContainerAudio(data []byte, depth int) (string, int, int, bool) {
	if depth > 8 {
		return "", 0, 0, false
	}
	fallbackCodec := ""
	offset := 0
	for offset+8 <= len(data) {
		boxSize := int(binary.BigEndian.Uint32(data[offset : offset+4]))
		boxType := string(data[offset+4 : offset+8])
		headerSize := 8
		if boxSize == 1 {
			if offset+16 > len(data) {
				break
			}
			size64 := binary.BigEndian.Uint64(data[offset+8 : offset+16])
			if size64 > uint64(len(data)-offset) {
				break
			}
			boxSize = int(size64)
			headerSize = 16
		} else if boxSize == 0 {
			boxSize = len(data) - offset
		}
		if boxSize < headerSize || offset+boxSize > len(data) {
			break
		}
		payload := data[offset+headerSize : offset+boxSize]
		switch boxType {
		case "trak", "mdia", "minf", "stbl":
			if c, bits, rate, found := parseMP4ContainerAudio(payload, depth+1); found {
				if c == "alac" || c == "flac" {
					return c, bits, rate, true
				}
				if fallbackCodec == "" {
					fallbackCodec = c
				}
			}
		case "stsd":
			if c, bits, rate, found := parseMP4StsdAudio(payload); found {
				if c == "alac" || c == "flac" {
					return c, bits, rate, true
				}
				if fallbackCodec == "" {
					fallbackCodec = c
				}
			}
		}
		offset += boxSize
	}
	if fallbackCodec != "" {
		return fallbackCodec, 0, 0, true
	}
	return "", 0, 0, false
}

func parseMP4StsdAudio(payload []byte) (string, int, int, bool) {
	if len(payload) < 8 {
		return "", 0, 0, false
	}
	entryCount := int(binary.BigEndian.Uint32(payload[4:8]))
	if entryCount <= 0 {
		return "", 0, 0, false
	}
	if entryCount > 16 {
		entryCount = 16
	}
	offset := 8
	fallbackCodec := ""
	for i := 0; i < entryCount && offset+8 <= len(payload); i++ {
		entrySize := int(binary.BigEndian.Uint32(payload[offset : offset+4]))
		entryType := string(payload[offset+4 : offset+8])
		if entrySize < 8 || offset+entrySize > len(payload) {
			break
		}
		entry := payload[offset : offset+entrySize]
		switch entryType {
		case "alac":
			bits, rate := parseMP4ALACConfig(entry)
			return "alac", bits, rate, true
		case "fLaC":
			return "flac", 0, 0, true
		case "mp4a":
			if fallbackCodec == "" {
				fallbackCodec = "aac"
			}
		case "Opus":
			if fallbackCodec == "" {
				fallbackCodec = "opus"
			}
		case "ac-3":
			if fallbackCodec == "" {
				fallbackCodec = "ac3"
			}
		case "ec-3":
			if fallbackCodec == "" {
				fallbackCodec = "eac3"
			}
		}
		offset += entrySize
	}
	if fallbackCodec != "" {
		return fallbackCodec, 0, 0, true
	}
	return "", 0, 0, false
}

func parseMP4ALACConfig(entry []byte) (bitDepth int, sampleRate int) {
	// AudioSampleEntry 固定头为 36 字节（含 8 字节 size/type）；offset 32..33 为 16.16 采样率整数部分。
	if len(entry) >= 36 {
		sampleRate = int(binary.BigEndian.Uint16(entry[32:34]))
		bitDepth = int(binary.BigEndian.Uint16(entry[26:28]))
	}
	offset := 36
	for offset+8 <= len(entry) {
		boxSize := int(binary.BigEndian.Uint32(entry[offset : offset+4]))
		boxType := string(entry[offset+4 : offset+8])
		if boxSize < 8 || offset+boxSize > len(entry) {
			break
		}
		if boxType == "alac" && boxSize >= 36 {
			// FullBox: 8 bytes header + 4 bytes version/flags + 24 bytes ALACSpecificConfig
			cfg := entry[offset+12 : offset+36]
			if cfg[5] > 0 {
				bitDepth = int(cfg[5])
			}
			if sr := int(binary.BigEndian.Uint32(cfg[20:24])); sr > 0 {
				sampleRate = sr
			}
			return bitDepth, sampleRate
		}
		offset += boxSize
	}
	return bitDepth, sampleRate
}

// localWorkflowQualityRank 读取本地曲目真实音质；无无损来源（含 flac-lossy 标记）
// 归为有损档，方便无损来源判断是否构成升级。对于空 codec / .m4a / .mp4 等多编码容器，
// 先探测真实音频流编解码器与位深/采样率，无法探测时保守视为标准无损而非有损，
// 防止 24/192 ALAC 被 16-bit FLAC 降级覆盖。
func localWorkflowQualityRank(local localWorkflowTrack) candidateQualityRank {
	codec := strings.ToLower(strings.TrimSpace(local.Codec))
	if codec == "" {
		codec = strings.ToLower(strings.TrimPrefix(filepath.Ext(local.Path), "."))
	}
	if codec == "" || codec == "m4a" || codec == "mp4" || codec == "alac" {
		if local.Path != "" {
			if probedCodec, bits, rate, ok := localAudioStreamProbe(local.Path); ok {
				if isLossyUpgradeSource(probedCodec) {
					return candidateQualityRank{LossySource: 1}
				}
				switch probedCodec {
				case "dsd", "dsf", "dff", "dsd_lsbf", "dsd_msbf", "dsd_lsbf_planar", "dsd_msbf_planar":
					return candidateQualityRank{HiRes: 1, Lossless: 1, BitDepth: 32, SampleRate: 2822400}
				case "flac":
					codec = "flac"
				default:
					if bits <= 0 {
						bits = 16
					}
					if rate <= 0 {
						rate = 44100
					}
					rank := candidateQualityRank{Lossless: 1, BitDepth: bits, SampleRate: rate}
					if rank.BitDepth >= 24 || rank.SampleRate > 44100 {
						rank.HiRes = 1
					}
					return rank
				}
			}
		}
		if codec != "flac" {
			// 未能证明为有损流：保守按标准无损处理，绝不判成有损防止 16-bit FLAC 误降级 ALAC。
			return candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100}
		}
	}
	if codec != "flac" {
		if isLossyUpgradeSource(codec) || codec == "oga" {
			return candidateQualityRank{LossySource: 1}
		}
		switch codec {
		case "dsd", "dsf", "dff", "dsd_lsbf", "dsd_msbf", "dsd_lsbf_planar", "dsd_msbf_planar":
			// DSD 排在所有 PCM Hi-Res 之上，绝不允许被升级任务用 PCM 降级替换。
			return candidateQualityRank{HiRes: 1, Lossless: 1, BitDepth: 32, SampleRate: 2822400}
		case "wav", "aiff", "aif", "ape", "wv", "wavpack":
			rank := candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100}
			if local.Path != "" {
				if rate, _, bits, err := streamInfoFor(local.Path, codec); err == nil {
					if bits > 0 {
						rank.BitDepth = bits
					}
					if rate > 0 {
						rank.SampleRate = int(rate)
					}
				}
			}
			if rank.BitDepth >= 24 || rank.SampleRate > 44100 {
				rank.HiRes = 1
			}
			return rank
		default:
			return candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100}
		}
	}
	if local.Path != "" && localFLACMarkedLossy(local.Path) {
		return candidateQualityRank{LossySource: 1}
	}
	rank := candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100}
	if local.Path != "" {
		if tags, err := readFLACTagsPrefix(local.Path); err == nil && tags != nil {
			if bits := int(tags.StreamInfo.BitsPerSample); bits > 0 {
				rank.BitDepth = bits
			}
			if rate := int(tags.StreamInfo.SampleRate); rate > 0 {
				rank.SampleRate = rate
			}
		}
	}
	if rank.BitDepth >= 24 || rank.SampleRate > 44100 {
		rank.HiRes = 1
	}
	return rank
}

func rankQobuzTracks(plan SearchPlan, tracks []qobuz.Track) []qobuz.Track {
	type scored struct {
		track qobuz.Track
		score int64
		order int
		rank  candidateQualityRank
	}
	matches := make([]scored, 0, len(tracks))
	for i, tr := range tracks {
		if tr.ID == "" || !tr.Streamable {
			continue
		}
		card := streamSong{
			ID:       tr.ID,
			Source:   "qobuz",
			Name:     tr.FullTitle(),
			Artist:   strings.TrimSpace(tr.Artist),
			Album:    tr.Album,
			Duration: tr.Duration,
		}
		score, ok := streamCandidateScore(plan, card)
		// Qobuz 常以本名登记 performer（如 Tim Bergling），而专辑艺人使用广为人知的艺名（Avicii）。
		// 分别校验避免拼接后触发双射误杀；仍对原始曲目艺人执行防翻唱/DJ 护栏并拒绝合辑通配名。
		if !ok {
			albumArtist := strings.TrimSpace(tr.AlbumArtist)
			if albumArtist != "" && !strings.EqualFold(albumArtist, card.Artist) &&
				!isGenericAlbumArtist(albumArtist) &&
				!streamArtistQualifierConflict(plan.ExpectedArtist, card.Artist) {
				altCard := card
				altCard.Artist = albumArtist
				if altScore, altOK := streamCandidateScore(plan, altCard); altOK {
					score, ok = altScore+5_000, true
				}
			}
		}
		if !ok {
			continue
		}
		matches = append(matches, scored{track: tr, score: score, order: i, rank: qobuzTrackQualityRank(tr)})
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if diff := compareCandidateSoundQuality(matches[i].rank, matches[j].rank); diff != 0 {
			return diff > 0
		}
		if matches[i].score != matches[j].score {
			return matches[i].score < matches[j].score
		}
		if diff := compareCandidateQuality(matches[i].rank, matches[j].rank); diff != 0 {
			return diff > 0
		}
		return matches[i].order < matches[j].order
	})
	out := make([]qobuz.Track, 0, len(matches))
	for _, m := range matches {
		out = append(out, m.track)
	}
	return out
}

func localFLACMarkedLossy(path string) bool {
	if path == "" {
		return false
	}
	tags, err := flactags.ReadMetadata(path)
	if err != nil || tags == nil {
		return false
	}
	for _, c := range tags.Raw["COMMENT"] {
		if strings.Contains(strings.ToLower(c), "lossy") {
			return true
		}
	}
	return false
}

func qobuzTrackUpgradeAdmits(local localWorkflowTrack, fileRes qobuz.FileURLResult) bool {
	localRank := localWorkflowQualityRank(local)
	if localRank.qualityTier() == qualityTierLossy {
		// Any lossless FLAC from Qobuz upgrades a lossy local file (mp3/m4a/etc.),
		// including transcoded FLAC containers carrying the lossy provenance marker.
		return true
	}
	fileRank := qobuzFileQualityRank(fileRes)
	if fileRank.qualityTier() < qualityTierLossless {
		return false
	}
	// 已有无损本地文件只在 Qobuz 实际音质严格更高时替换（如 24-bit Hi-Res 覆盖
	// 16-bit CD FLAC，或更高采样率），同规格/低规格一律拒绝。
	return compareCandidateSoundQuality(fileRank, localRank) > 0
}

func qobuzUpgradeAdmits(plan SearchPlan, fileRes qobuz.FileURLResult) bool {
	if plan.Scene != "upgrade" || len(plan.LibraryTracks) == 0 {
		return true
	}
	// 专辑升级要求每首本地曲目都满足升级条件，避免用同规格/低规格整专替换。
	for _, local := range plan.LibraryTracks {
		if !qobuzTrackUpgradeAdmits(local, fileRes) {
			return false
		}
	}
	return true
}

// qobuzUpgradeAdmitsWithRule 在已取得 upgrade_hires 设置时执行纯函数判定，
// 便于测试并保证“关闭追升 Hi-Res 时跳过 16-bit -> 24-bit，但有损转无损仍放行”。
func qobuzUpgradeAdmitsWithRule(plan SearchPlan, fileRes qobuz.FileURLResult, hiResEnabled bool) bool {
	if !qobuzUpgradeAdmits(plan, fileRes) {
		return false
	}
	if plan.Scene != "upgrade" || len(plan.LibraryTracks) == 0 {
		return true
	}
	for _, local := range plan.LibraryTracks {
		if localWorkflowQualityRank(local).qualityTier() == qualityTierLossy {
			continue
		}
		if !hiResEnabled {
			// User configured "lossy/fake-lossless only": skip 16-bit -> 24-bit upgrade.
			return false
		}
	}
	return true
}

func (a *App) qobuzUpgradeAdmitsWithSettings(plan SearchPlan, fileRes qobuz.FileURLResult) bool {
	settings, settingsErr := a.loadLibraryAutomationSettings()
	hiResEnabled := settingsErr != nil || settings.upgradeHiResEnabled()
	return qobuzUpgradeAdmitsWithRule(plan, fileRes, hiResEnabled)
}

// tryQobuzStream searches Qobuz, downloads the best lossless/Hi-Res FLAC,
// validates the audio bytes, and stages it into incoming/ with tags.
func (a *App) tryQobuzStream(ctx context.Context, plan SearchPlan) (path string, note string, class string, handled bool) {
	if !a.qobuzEnabledAndSaved() {
		return "", "", downloadpolicy.ClassNoResult, false
	}
	creds, ok := a.loadQobuzCredentials()
	if !ok {
		return "", "qobuz 未配置凭据", downloadpolicy.ClassAuth, false
	}
	client := a.qobuzClientFor()
	token, _, err := client.ResolveToken(ctx, creds)
	if err != nil {
		return "", "qobuz 认证失败：" + err.Error(), classifyQobuzError(err), true
	}

	queries := qobuzSearchQueries(plan)
	var ranked []qobuz.Track
	var lastSearchErr error
	for _, q := range queries {
		tracks, err := client.SearchTracks(ctx, token, q, 15)
		if err != nil {
			lastSearchErr = err
			if errors.Is(err, qobuz.ErrAuthRequired) || errors.Is(err, qobuz.ErrRateLimited) {
				return "", "qobuz 检索失败：" + err.Error(), classifyQobuzError(err), true
			}
			continue
		}
		ranked = rankQobuzTracks(plan, tracks)
		if len(ranked) > 0 {
			break
		}
	}
	if len(ranked) == 0 {
		if lastSearchErr != nil {
			return "", "qobuz 检索失败：" + lastSearchErr.Error(), classifyQobuzError(lastSearchErr), true
		}
		return "", "qobuz 未找到匹配的无损候选", downloadpolicy.ClassNoResult, true
	}

	if len(ranked) > 6 {
		ranked = ranked[:6]
	}
	// MaxFormatID 默认由 NormalizeMaxFormatID 归一化为 27（Hi-Res FLAC），
	// GetBestLosslessFileURL 会从最高格式逐级探测；若首候选只返回 16-bit，
	// 下面仍会继续探测其余候选以寻找可用的 24-bit/高采样率音源。
	maxFormat := qobuz.NormalizeMaxFormatID(creds.MaxFormatID)
	notes := make([]string, 0, len(ranked))
	bestClass := downloadpolicy.ClassNoResult
	bestPath := ""
	bestNote := ""
	bestRank := candidateQualityRank{}
	handedOff := false
	defer func() {
		if !handedOff && bestPath != "" {
			a.discardSupersededStreamStaging(bestPath)
		}
	}()
	for _, track := range ranked {
		if ctx.Err() != nil {
			return "", "qobuz 已取消", downloadpolicy.ClassNetwork, true
		}
		// 元数据剪枝：已有暂存无损时，若该候选标称最高音质都不高于已取得的 bestRank，跳过不发 getFileUrl。
		if bestPath != "" && !streamCandidateImproves(bestRank, qobuzTrackQualityRank(track)) {
			continue
		}
		fileRes, err := client.GetBestLosslessFileURL(ctx, token, track.ID, maxFormat)
		if err != nil {
			if ctx.Err() != nil {
				return "", "qobuz 已取消", downloadpolicy.ClassNetwork, true
			}
			c := classifyQobuzError(err)
			bestClass = preferStreamFailure(bestClass, c)
			notes = append(notes, fmt.Sprintf("候选 %s 无可用无损流（%s）", track.ID, err.Error()))
			if streamFailureStopsCandidateWalk(c) {
				if bestPath != "" {
					handedOff = true
					return bestPath, bestNote, downloadpolicy.ClassDownload, true
				}
				return "", "qobuz 暂时不可用：" + strings.Join(notes, "；"), c, true
			}
			continue
		}
		// 下载前剪枝：getFileUrl 返回的实际音质不高于已取得的 bestRank，跳过避免白下几十 MB FLAC。
		if bestPath != "" && !streamCandidateImproves(bestRank, qobuzFileQualityRank(fileRes)) {
			notes = append(notes, fmt.Sprintf("候选 %s 实际规格（%d-bit/%.1fkHz）不高于已取得候选，跳过下载", track.ID, fileRes.BitDepth, fileRes.SamplingRate))
			continue
		}
		if !a.qobuzUpgradeAdmitsWithSettings(plan, fileRes) {
			notes = append(notes, fmt.Sprintf("候选 %s 规格（%d-bit/%.1fkHz）不高于本地无损", track.ID, fileRes.BitDepth, fileRes.SamplingRate))
			continue
		}
		maxBytes := a.incomingLimitOverride
		if maxBytes <= 0 {
			maxBytes = 256 << 20
		}
		body, err := client.DownloadAudio(ctx, fileRes.URL, maxBytes)
		if err != nil {
			if ctx.Err() != nil {
				return "", "qobuz 已取消", downloadpolicy.ClassNetwork, true
			}
			c := classifyQobuzError(err)
			bestClass = preferStreamFailure(bestClass, c)
			notes = append(notes, fmt.Sprintf("候选 %s 下载失败（%s）", track.ID, err.Error()))
			if streamFailureStopsCandidateWalk(c) {
				if bestPath != "" {
					handedOff = true
					return bestPath, bestNote, downloadpolicy.ClassDownload, true
				}
				return "", "qobuz 下载受阻：" + strings.Join(notes, "；"), c, true
			}
			continue
		}
		if ctx.Err() != nil {
			return "", "qobuz 已取消", downloadpolicy.ClassNetwork, true
		}
		expectedSeconds := plan.ExpectedDuration
		if expectedSeconds <= 0 {
			expectedSeconds = track.Duration
		}
		if err := validStreamAudioContext(ctx, body, "", "", expectedSeconds); err != nil {
			notes = append(notes, fmt.Sprintf("候选 %s 未通过音频校验", track.ID))
			continue
		}
		stagedPath, stageErr := a.stageQobuzAudio(ctx, plan, track, fileRes, body)
		if stageErr != nil {
			if ctx.Err() != nil {
				return "", "qobuz 已取消", downloadpolicy.ClassNetwork, true
			}
			if bestPath != "" {
				handedOff = true
				return bestPath, bestNote, downloadpolicy.ClassDownload, true
			}
			return "", "qobuz 音频校验通过但暂存失败：" + stageErr.Error(), downloadpolicy.ClassNetwork, true
		}
		if ctx.Err() != nil {
			if stagedPath != "" && stagedPath != bestPath {
				a.discardSupersededStreamStaging(stagedPath)
			}
			return "", "qobuz 已取消", downloadpolicy.ClassNetwork, true
		}
		rank := qobuzFileQualityRank(fileRes)
		bits, rate := rank.BitDepth, rank.SampleRate
		if bits <= 0 {
			bits = fileRes.BitDepth
		}
		if rate <= 0 {
			rate = int(math.Round(fileRes.SamplingRate * 1000))
		}
		note := fmt.Sprintf("qobuz 最高优先级无损 FLAC 已校验并暂存（%d-bit / %.1f kHz，候选 %s）", bits, float64(rate)/1000, track.ID)
		if bestPath == "" {
			bestPath, bestNote, bestRank = stagedPath, note, rank
		} else if streamCandidateImproves(bestRank, rank) {
			a.discardSupersededStreamStaging(bestPath)
			bestPath, bestNote, bestRank = stagedPath, note, rank
		} else {
			a.discardSupersededStreamStaging(stagedPath)
			notes = append(notes, fmt.Sprintf("候选 %s 音质不高于已取得的无损候选", track.ID))
		}
		// 仅在达到最高规格 24-bit/192kHz 时立即结束；若为 24/96 则依赖上方元数据剪枝，
		// 只有在后续候选标称 24/192 时才继续探测，既不浪费请求也不错失更高规格。
		if bestRank.BitDepth >= 24 && bestRank.SampleRate >= 192000 {
			break
		}
	}
	if ctx.Err() != nil {
		return "", "qobuz 已取消", downloadpolicy.ClassNetwork, true
	}
	if bestPath != "" {
		handedOff = true
		return bestPath, bestNote, downloadpolicy.ClassDownload, true
	}
	return "", "qobuz 未能取得可入库无损音频：" + strings.Join(notes, "；"), bestClass, true
}

func (a *App) stageQobuzAudio(ctx context.Context, plan SearchPlan, track qobuz.Track, fileRes qobuz.FileURLResult, body []byte) (string, error) {
	if cover := flactags.FrontCover(body); !imageBytes(cover) {
		if len(cover) > 0 {
			if cleaned, err := flactags.RemoveFrontCover(body); err == nil {
				body = cleaned
			}
		}
		if fetched, err := downloadQobuzCover(ctx, track.CoverURL); err == nil && imageBytes(fetched) {
			if embedded, embedErr := flactags.EmbedFrontCover(body, fetched); embedErr == nil {
				body = embedded
			}
		}
	}
	name := fmt.Sprintf("stream-%s-%x-qobuz.flac",
		safeStreamID(plan.RootJobID),
		streamStagingDigest(body, plan.RootJobID, "qobuz", track.ID, track.FullTitle(), track.Artist, track.Album),
	)
	if strings.Contains(name, string(filepath.Separator)) || strings.Contains(name, "..") {
		return "", errors.New("暂存文件名无效")
	}
	if err := os.MkdirAll(a.workPath("incoming"), 0o700); err != nil {
		return "", err
	}
	dir, err := resolveInDir(a.workDir(), "incoming")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	release, cacheErr := a.reserveAudioCacheContext(ctx, dir, 2*int64(len(body))+65536)
	if cacheErr != nil {
		return "", cacheErr
	}
	defer release()
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return "", err
	}
	artists := normalizedArtistValues([]string{track.Artist})
	if len(artists) == 0 && strings.TrimSpace(track.Artist) != "" {
		artists = []string{strings.TrimSpace(track.Artist)}
	}
	albumArtist := primaryAlbumArtistValue(track.AlbumArtist, track.Artist)
	if albumArtist == "" && len(artists) > 0 {
		albumArtist = artists[0]
	}
	raw := mergedRawWithMusicOpsSource(path, fmt.Sprintf("MusicOps source=qobuz format=%d", fileRes.FormatID))
	albumArtist = sanitizeNonCompilationAlbumArtist(raw, albumArtist, track.Artist, plan.ExpectedArtist)
	if track.TrackNumber > 0 {
		setRawTagIfMissing(raw, "TRACKNUMBER", strconv.Itoa(track.TrackNumber))
	}
	if track.DiscNumber > 0 {
		setRawTagIfMissing(raw, "DISCNUMBER", strconv.Itoa(track.DiscNumber))
	}
	setRawTagIfMissing(raw, "DATE", track.ReleaseDate)
	setRawTagIfMissing(raw, "GENRE", track.Genre)
	setRawTagIfMissing(raw, "ISRC", track.ISRC)
	syncArtistTagAliases(raw, artists, albumArtist)
	tags := flactags.Tags{
		Title:       track.FullTitle(),
		Album:       track.Album,
		AlbumArtist: albumArtist,
		Raw:         raw,
	}
	if err := flactags.Write(path, tags); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func qobuzCoverURLAllowed(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return false
	}
	if parsed.Scheme == "http" {
		return loopbackURL(raw)
	}
	if parsed.Scheme != "https" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "qobuz.com" || strings.HasSuffix(host, ".qobuz.com")
}

func downloadQobuzCover(ctx context.Context, rawURL string) ([]byte, error) {
	if !qobuzCoverURLAllowed(rawURL) {
		return nil, errors.New("qobuz 封面地址为空或不在允许域名下")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimSpace(rawURL), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "MusicOps/0.4 (+https://github.com/wsdbb72/MusicOps)")
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || req == nil || req.URL == nil || !qobuzCoverURLAllowed(req.URL.String()) {
				return errors.New("qobuz 封面重定向目标不安全")
			}
			return nil
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("qobuz 封面返回 HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (10<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > 10<<20 || !imageBytes(body) {
		return nil, errors.New("qobuz 封面不完整")
	}
	return body, nil
}

func classifyQobuzError(err error) string {
	switch {
	case err == nil:
		return downloadpolicy.ClassNoResult
	case errors.Is(err, qobuz.ErrAuthRequired):
		return downloadpolicy.ClassAuth
	case errors.Is(err, qobuz.ErrRateLimited):
		return downloadpolicy.ClassRateLimited
	case errors.Is(err, qobuz.ErrNoLossless), errors.Is(err, qobuz.ErrInvalidAudio), errors.Is(err, qobuz.ErrTooLarge):
		return downloadpolicy.ClassNoResult
	default:
		return downloadpolicy.ClassNetwork
	}
}
