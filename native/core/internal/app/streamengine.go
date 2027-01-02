package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net"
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
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/songversion"
	"github.com/wsdbb72/MusicOps/native/core/internal/textnorm"
)

// go-music-dl is AGPL-3.0. This MIT program does not vendor its source or
// ship its binary. 0.4.31 already talked to a copy the user ran locally.
// The client below speaks that HTTP contract and only treats a response as
// a download after the bytes pass a FLAC check. musicdl is Python and is
// not used.

func allowedEngineURL(raw string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return "", false
	}
	switch parsed.Scheme {
	case "http":
		if !loopbackURL(raw) {
			return "", false
		}
	case "https":
	default:
		return "", false
	}
	if metadataHost(parsed.Hostname()) {
		return "", false
	}
	return strings.TrimRight(parsed.String(), "/"), true
}

// metadataHost rejects link-local and cloud-metadata targets. A user-configured
// engine may be a public HTTPS host or a private LAN address; it must not be
// the cloud metadata address or another link-local target.
func metadataHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	switch host {
	case "metadata.google.internal", "metadata.google.com":
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

func streamServiceName(source string) (string, bool) {
	source = strings.ToLower(strings.TrimSpace(source))
	switch source {
	case "tidal":
		return "tidal", true
	case "applemusic":
		return "apple", true
	case "qqmusic":
		return "qq", true
	case "netease":
		return "netease", true
	case "kugou":
		return "kugou", true
	case "kuwo":
		return "kuwo", true
	case "migu":
		return "migu", true
	case "qianqian":
		return "qianqian", true
	case "joox":
		return "joox", true
	default:
		return "", false
	}
}

// tryConfiguredStream asks the user's engine for one source. With no engine
// the note stays the historical "未接入" text. A file is returned only after
// validStreamAudio accepts it.
func (a *App) tryConfiguredStream(ctx context.Context, source string, plan SearchPlan) (string, string, string) {
	return a.tryConfiguredStreamSong(ctx, source, plan, nil)
}

func (a *App) tryConfiguredStreamSong(ctx context.Context, source string, plan SearchPlan, knownSong *streamSong) (string, string, string) {
	service, ok := streamServiceName(source)
	if !ok {
		return "", source + " 未接入（无凭证与引擎）", downloadpolicy.ClassNoResult
	}
	settings, err := a.loadDownloadSettings()
	if err != nil {
		return "", source + " 未接入（无凭证与引擎）", downloadpolicy.ClassNoResult
	}
	_ = settings // the address field is retired; see streamingEngineOverride
	base := streamingEngineOverride()
	token := ""
	if base == "" {
		// The installer ships go-music-dl; start it instead of asking the
		// user to run a service by hand.
		managedBase, managedToken, startErr := a.ensureEngine(engineStreaming)
		if startErr != nil {
			return "", source + " 未接入（内置引擎未能启动）", downloadpolicy.ClassNoResult
		}
		base, token = managedBase, managedToken
		finish := a.beginEngineRequest(base)
		defer finish()
		if service == "netease" {
			if err := setManagedNeteaseCookie(ctx, base, token, a.neteaseCookie()); err != nil {
				return "", source + " 本机引擎凭证同步失败", downloadpolicy.ClassNetwork
			}
		}
	}

	var candidates []streamSong
	status := ""
	if knownSong != nil {
		candidate := *knownSong
		rawSource := strings.ToLower(strings.TrimSpace(candidate.Source))
		if rawSource == "" {
			candidate.Source = service
		} else if normalized, ok := streamServiceName(rawSource); ok {
			candidate.Source = normalized
		} else {
			candidate.Source = rawSource
		}
		if candidate.Source != service {
			return "", source + " 返回了其他音源的候选", downloadpolicy.ClassNoResult
		}
		if !streamKnownSongMatches(plan, candidate) {
			return "", source + " 已知候选身份未通过艺人、曲名、版本或时长校验", downloadpolicy.ClassNoResult
		}
		candidates = []streamSong{candidate}
	} else {
		candidates, status, err = a.streamSearchCandidates(ctx, base, service, plan, token)
	}
	if err != nil {
		if status == "" {
			status = downloadpolicy.ClassNoResult
		}
		if status == downloadpolicy.ClassAuth {
			return "", source + " 需要用户自己的账号，没有绕过访问控制", downloadpolicy.ClassAuth
		}
		return "", source + " 没有连上本机引擎", status
	}
	if len(candidates) == 0 {
		return "", source + " 未找到可通过校验的音频", downloadpolicy.ClassNoResult
	}
	const candidateAttemptLimit = 8
	if len(candidates) > candidateAttemptLimit {
		candidates = candidates[:candidateAttemptLimit]
	}

	notes := make([]string, 0, len(candidates))
	class := downloadpolicy.ClassNoResult
	bestPath, bestNote := "", ""
	bestRank := candidateQualityRank{}
	handedOff := false
	defer func() {
		if !handedOff && bestPath != "" {
			a.discardSupersededStreamStaging(bestPath)
		}
	}()
	for i := range candidates {
		if ctx.Err() != nil {
			return "", source + " 已取消", downloadpolicy.ClassNetwork
		}
		if bestPath != "" {
			// 仅在后续候选带有明确更高音质元数据时才继续探测，避免额外下载风暴；
			// 已取得的有效无损候选始终保留为回退。
			mayImprove := false
			for _, next := range candidates[i:] {
				if streamCandidateImproves(bestRank, streamSongQualityRank(next)) {
					mayImprove = true
					break
				}
			}
			if !mayImprove {
				break
			}
		}
		path, note, stepClass := a.stageConfiguredStreamSong(ctx, base, source, plan, candidates[i], token)
		if ctx.Err() != nil {
			if path != "" && path != bestPath {
				a.discardSupersededStreamStaging(path)
			}
			return "", source + " 已取消", downloadpolicy.ClassNetwork
		}
		if path != "" {
			rank := stagedAudioQualityRank(path)
			if bestPath == "" {
				bestPath, bestNote = path, note
			} else if streamCandidateImproves(bestRank, rank) {
				a.discardSupersededStreamStaging(bestPath)
				bestPath, bestNote = path, note
			} else {
				a.discardSupersededStreamStaging(path)
			}
			bestRank = stagedAudioQualityRank(bestPath)
			if bestRank.qualityTier() >= qualityTierHiRes {
				break
			}
			continue
		}
		class = preferStreamFailure(class, stepClass)
		if note != "" && len(notes) < 6 {
			notes = append(notes, note)
		}
		if streamFailureStopsCandidateWalk(stepClass) {
			if ctx.Err() != nil {
				return "", source + " 已取消", downloadpolicy.ClassNetwork
			}
			if bestPath != "" {
				break
			}
			return "", source + " 候选音频暂时不可取：" + strings.Join(notes, "；"), stepClass
		}
	}
	if ctx.Err() != nil {
		return "", source + " 已取消", downloadpolicy.ClassNetwork
	}
	if bestPath != "" {
		handedOff = true
		return bestPath, bestNote, downloadpolicy.ClassDownload
	}
	if len(notes) == 0 {
		notes = append(notes, source+" 的候选均未通过音频校验")
	}
	return "", source + " 未找到可通过校验的音频：" + strings.Join(notes, "；"), class
}

func streamFailureStopsCandidateWalk(class string) bool {
	switch class {
	case downloadpolicy.ClassAuth, downloadpolicy.ClassNetwork, downloadpolicy.ClassRateLimited:
		return true
	default:
		return false
	}
}

func (a *App) stageConfiguredStreamSong(ctx context.Context, base, source string, plan SearchPlan, song streamSong, token string) (string, string, string) {
	body, status, err := a.streamDownload(ctx, base, &song, token)
	if strings.EqualFold(source, "joox") && (err != nil || !isKnownAudio(body)) {
		engineErr := err
		if directBody, directClass, directErr := a.fetchJOOXAudio(ctx, song.ID); directErr == nil {
			body, status, err = directBody, "", nil
		} else {
			if engineErr != nil {
				err = engineErr
			} else {
				err = errors.New("engine returned invalid audio")
			}
			if status == "" {
				status = downloadpolicy.ClassNoResult
			}
			if directClass == downloadpolicy.ClassAuth || directClass == downloadpolicy.ClassRateLimited {
				// Account and rate-limit answers are authoritative even when
				// the engine's bridge failed first. Transient failures of the
				// optional direct path do not stop the remaining candidates.
				status = preferStreamFailure(status, directClass)
			}
		}
	}
	if err != nil {
		if status == downloadpolicy.ClassAuth {
			return "", source + " 需要用户自己的账号，没有绕过访问控制", downloadpolicy.ClassAuth
		}
		if status == "" {
			status = downloadpolicy.ClassNoResult
		}
		return "", source + " 没有取到音频（候选 " + song.ID + "）", status
	}
	// The bundled engine hands back mp3 for the lossy sources. The library is
	// FLAC-only, so a decodable lossy file is converted with the bundled
	// ffmpeg and kept as FLAC; the note says the source was lossy.
	lossySource := false
	if !isKnownAudio(body) {
		return "", source + " 返回的内容没有通过音频校验（候选 " + song.ID + "）", downloadpolicy.ClassNoResult
	}
	// 内置网易云引擎同样可能返回升频/AI 扩频的“Hi-Res”，与内置 API 路径共用同一套
	// 频谱校验，避免绕过质量门槛。
	if strings.EqualFold(source, "netease") && isFLACBytes(body) {
		if fake, reason, _, _ := classifyNeteaseFLACQuality(withManagedTempDir(ctx, a.managedTempDir()), body); fake {
			return "", source + " 音质校验未通过：" + reason + "（候选 " + song.ID + "）", downloadpolicy.ClassNoResult
		}
	}
	if !isFLACBytes(body) {
		// Playlist fallbacks may only offer a trusted lossy stream. The title,
		// artist and playlist duration have already been matched, the decoded
		// audio is verified below, and the FLAC carries a source-loss marker so
		// the background quality upgrade can replace it later.
		converted, convErr := a.transcodeEngineAudio(ctx, body, source, plan)
		if convErr != nil {
			return "", source + " 返回的是有损音频，转 FLAC 失败：" + convErr.Error(), downloadpolicy.ClassNetwork
		}
		body = converted
		lossySource = true
	}
	expectedSeconds := plan.ExpectedDuration
	if expectedSeconds <= 0 {
		expectedSeconds = song.Duration
	}
	if err := validStreamAudioContext(ctx, body, "", "", expectedSeconds); err != nil {
		return "", source + " 返回的内容没有通过音频校验（候选 " + song.ID + "）", downloadpolicy.ClassNoResult
	}
	// The same album job acquires several recordings. Account for both
	// identity and bytes so a retry cannot adopt an older scraped copy.
	name := fmt.Sprintf("stream-%s-%x-%s.flac", safeStreamID(plan.RootJobID), streamStagingDigest(body, plan.RootJobID, source, song.ID, song.Name, song.Artist, song.Album), source)
	if strings.Contains(name, string(filepath.Separator)) || strings.Contains(name, "..") {
		return "", source + " 校验通过但没有写入", downloadpolicy.ClassNoResult
	}
	if err := os.MkdirAll(a.workPath("incoming"), 0o700); err != nil {
		return "", source + " 校验通过但没有写入：" + err.Error(), downloadpolicy.ClassNetwork
	}
	dir, err := resolveInDir(a.workDir(), "incoming")
	if err != nil {
		return "", source + " 校验通过但没有写入：" + err.Error(), downloadpolicy.ClassNoResult
	}
	path := filepath.Join(dir, name)
	release, cacheErr := a.reserveAudioCacheContext(ctx, dir, 2*int64(len(body))+65536)
	if cacheErr != nil {
		return "", cacheErr.Error(), downloadpolicy.ClassNetwork
	}
	defer release()
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return "", source + " 校验通过但没有写入：" + err.Error(), downloadpolicy.ClassNetwork
	}
	// The identity the engine reported is written into the file: ffmpeg's own
	// output carries no tags, and the pipeline reads the album from them.
	artists := normalizedArtistValues([]string{song.Artist})
	if len(artists) == 0 && strings.TrimSpace(song.Artist) != "" {
		artists = []string{strings.TrimSpace(song.Artist)}
	}
	raw := readFLACRawTags(path)
	if lossySource {
		raw = mergedRawWithMusicOpsSource(path, "MusicOps source="+source+"-lossy")
	}
	albumArtist := primaryAlbumArtistValue(plan.AlbumArtist, song.Artist)
	albumArtist = sanitizeNonCompilationAlbumArtist(raw, albumArtist, song.Artist, plan.ExpectedArtist)
	if albumArtist == "" && len(artists) > 0 {
		albumArtist = artists[0]
	}
	syncArtistTagAliases(raw, artists, albumArtist)
	tags := flactags.Tags{
		Title: song.Name, Album: song.Album, AlbumArtist: albumArtist,
		Raw: raw,
	}
	if err := flactags.Write(path, tags); err != nil {
		_ = os.Remove(path)
		return "", source + " 校验通过但标签写入失败：" + err.Error(), downloadpolicy.ClassNetwork
	}
	note := source + " 音频已通过校验并保存，尚未入库"
	if lossySource {
		note = source + " 源为有损音频，已转成 FLAC 保存（不是无损来源），尚未入库"
	}
	return path, note, downloadpolicy.ClassDownload
}

// isKnownAudio recognises the containers the engine can hand back, so a
// garbage response is reported as invalid audio instead of being sent to
// ffmpeg.
func isKnownAudio(body []byte) bool {
	if len(body) < 12 {
		return false
	}
	switch {
	case string(body[:4]) == "fLaC", string(body[:4]) == "OggS", string(body[:4]) == "RIFF":
		return true
	case string(body[:3]) == "ID3":
		return true
	case body[0] == 0xff && body[1]&0xe0 == 0xe0:
		return true
	case string(body[4:8]) == "ftyp":
		return true
	}
	return false
}

// transcodeEngineAudio converts the engine's lossy download into FLAC with the
// bundled ffmpeg. The temporary input and output are reserved against the
// shared SSD cache limit before either file is created, and ffmpeg is bounded
// to the same maximum output size used by the rest of the download pipeline.
func (a *App) transcodeEngineAudio(ctx context.Context, body []byte, source string, plan SearchPlan) ([]byte, error) {
	ffmpeg, resolveErr := resolveStreamFFmpegPath()
	if resolveErr != nil || ffmpeg == "" {
		return nil, errors.New("没有可用的 ffmpeg")
	}
	incoming := a.workPath("incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		return nil, err
	}
	// Reserve the actual input plus the hard maximum for FLAC output before
	// creating either temporary. The reservation stays held until both files
	// are gone, so concurrent transcodes cannot each pass the old usage check.
	// ffmpeg may finish the current frame after reaching -fs. Keep room for
	// the muxer and stop above the accepted size so a capped FLAC is rejected.
	const stopAt = audiorelease.MaxStagedAudioBytes + (1 << 20)
	release, err := a.reserveAudioCacheContext(ctx, incoming, int64(len(body))+stopAt+(1<<20))
	if err != nil {
		return nil, err
	}
	defer release()
	dir := filepath.Join(incoming, "engine-transcode")
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	input, err := os.CreateTemp(dir, "engine-*.audio")
	if err != nil {
		return nil, err
	}
	defer os.Remove(input.Name())
	if _, err := input.Write(body); err != nil {
		input.Close()
		return nil, err
	}
	if err := input.Close(); err != nil {
		return nil, err
	}
	output := input.Name() + ".flac"
	defer os.Remove(output)
	// 有损源转码严禁升位深/封装成 24-bit FLAC（假 Hi-Res）：固定 16-bit S16，
	// 保持原始采样率，不升采样；输出后再校验 STREAMINFO 位深上限。
	cmd := exec.CommandContext(ctx, ffmpeg, "-y", "-v", "error", "-nostdin", "-i", input.Name(), "-map", "0:a:0", "-fs", strconv.Itoa(stopAt), "-c:a", "flac", "-sample_fmt", "s16", "-compression_level", "8", output)
	prepareSolverCommand(cmd)
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	info, err := os.Stat(output)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > audiorelease.MaxStagedAudioBytes {
		return nil, errors.New("转 FLAC 输出超过暂存上限")
	}
	converted, err := os.ReadFile(output)
	if err != nil {
		return nil, err
	}
	if err := validateLossySourceTranscodeFLAC(converted); err != nil {
		return nil, err
	}
	return converted, nil
}

// maxLossySourceFLACBitsPerSample 是流媒体有损源（*-lossy）转封装 FLAC
// 允许的最高位深。有损源本身不包含无损位深信息，禁止升位深或升采样包装成
// 24-bit FLAC 假 Hi-Res；统一限制为 16-bit，并保留原始采样率与正文。
const maxLossySourceFLACBitsPerSample = 16

// validateLossySourceTranscodeFLAC 校验有损源转码输出的 FLAC 位深不超过
// 16-bit，防止 ffmpeg 默认/配置变化产出 24-bit 假 Hi-Res。
func validateLossySourceTranscodeFLAC(body []byte) error {
	tags, err := flactags.ReadBytes(body)
	if err != nil {
		return fmt.Errorf("有损源转码输出 FLAC 无法解析：%w", err)
	}
	bits := tags.StreamInfo.BitsPerSample
	if bits <= 0 {
		return errors.New("有损源转码输出 FLAC 缺少有效位深")
	}
	if bits > maxLossySourceFLACBitsPerSample {
		return fmt.Errorf("有损源转码禁止封装为 %d-bit FLAC（最多 %d-bit，禁止假 Hi-Res）", bits, maxLossySourceFLACBitsPerSample)
	}
	return nil
}

type streamSong struct {
	ID         string
	Source     string
	Name       string
	Artist     string
	Album      string
	Duration   int
	Quality    string
	BitDepth   int
	SampleRate int
}

func engineIDField(raw any) string {
	switch value := raw.(type) {
	case string:
		return textField(value)
	case float64:
		// float64(math.MaxInt64) 会舍入到 2^63，严格小于 2^63 才能保证 int64 转换不溢出成负数。
		const maxExactInt64Float = float64(uint64(1) << 63)
		if !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && math.Trunc(value) == value && value < maxExactInt64Float {
			return strconv.FormatInt(int64(value), 10)
		}
	case json.Number:
		return value.String()
	}
	return ""
}
func (a *App) streamSearch(ctx context.Context, base, service string, plan SearchPlan, token string) (*streamSong, string, error) {
	candidates, status, err := a.streamSearchCandidates(ctx, base, service, plan, token)
	if err != nil || len(candidates) == 0 {
		return nil, status, err
	}
	return &candidates[0], status, nil
}

// streamSearchCandidates returns every safe match in best-first order. A
// direct fallback may reject the first download after inspecting its bytes, so
// callers need the remaining candidates instead of treating the first search
// hit as the only possible recording.
func streamSearchQuery(plan SearchPlan) string {
	track := strings.TrimSpace(neteasePlaylistTitle(plan))
	query := strings.TrimSpace(plan.Query)
	if track != "" {
		queryFold := normalizeKey(query)
		trackFold := normalizeKey(track)
		// Subscription plans may carry only the album name in Query. Prefer the
		// specific track query so the engine does not return other versions from
		// a compilation or an unrelated album with the same name.
		if queryFold == "" || (trackFold != "" && !strings.Contains(queryFold, trackFold)) {
			if artist := strings.TrimSpace(plan.ExpectedArtist); artist != "" {
				return artist + " " + track
			}
			return track
		}
		return query
	}
	if query != "" {
		return query
	}
	return strings.TrimSpace(plan.ExpectedArtist + " " + plan.ExpectedTitle)
}

// streamingSearchQueries 返回流媒体引擎的检索词变体：优先保留原查询，再补充
// NFKC 归一化（全角/半角假名、组合字符）以及干净艺人+曲名/纯曲名回退，提升
// 日文排行曲目在内置 go-music-dl 与网易云等来源的命中率。
func streamingSearchQueries(plan SearchPlan) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 6)
	add := func(raw string) {
		q := strings.Join(strings.Fields(raw), " ")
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
	primary := streamSearchQuery(plan)
	add(primary)
	normalizedPrimary := textnorm.Normalize(primary)
	// 非日文且无需 NFKC 归一的查询保持单次检索，避免英文/中文歌单产生额外
	// 引擎请求；日文假名或全角/半角兼容字符才追加归一化与裸曲名变体。
	if normalizedPrimary == primary && !containsJapaneseKana(primary) {
		return out
	}
	add(normalizedPrimary)
	artist := strings.TrimSpace(plan.ExpectedArtist)
	title := strings.TrimSpace(neteasePlaylistTitle(plan))
	if title == "" {
		title = strings.TrimSpace(plan.ExpectedTitle)
	}
	if artist != "" && title != "" {
		add(artist + " " + title)
		add(textnorm.Normalize(artist + " " + title))
	}
	if title != "" {
		add(title)
		add(textnorm.Normalize(title))
	}
	return out
}

func containsJapaneseKana(value string) bool {
	for _, r := range value {
		if unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			return true
		}
	}
	return false
}

func (a *App) streamSearchCandidates(ctx context.Context, base, service string, plan SearchPlan, token string) ([]streamSong, string, error) {
	queries := streamingSearchQueries(plan)
	if len(queries) == 0 {
		return nil, downloadpolicy.ClassNoResult, nil
	}
	endpoint, err := url.Parse(base + "/search")
	if err != nil {
		return nil, downloadpolicy.ClassNoResult, err
	}
	lastClass, lastErr := "", error(nil)
	for _, query := range queries {
		if err := ctx.Err(); err != nil {
			return nil, downloadpolicy.ClassNetwork, err
		}
		values := endpoint.Query()
		values.Set("q", query)
		values.Set("sources", service)
		values.Set("type", "song")
		requestURL := *endpoint
		requestURL.RawQuery = values.Encode()
		body, class, err := a.engineGET(ctx, base, requestURL.String(), token)
		if err != nil {
			lastClass, lastErr = class, err
			if class == downloadpolicy.ClassAuth || class == downloadpolicy.ClassRateLimited {
				return nil, class, err
			}
			continue
		}
		cards := parseStreamEngineSongs(body)
		if len(cards) == 0 {
			continue
		}
		// 引擎对当前检索词已返回候选（即使身份校验全部拒绝），保持既有语义：
		// 不再用其他变体重复请求，由调用方按 no_result/身份失败处理。
		return rankStreamCandidates(plan, service, cards), "", nil
	}
	if lastErr != nil {
		return nil, lastClass, lastErr
	}
	return nil, downloadpolicy.ClassNoResult, nil
}

// parseStreamEngineSongs accepts both contracts used by engine bridges: JSON
// song arrays and the rendered song-card page shipped by the bundled engine.
func parseStreamEngineSongs(body []byte) []streamSong {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var decoded struct {
			Songs []map[string]any `json:"songs"`
		}
		if json.Unmarshal(trimmed, &decoded) == nil {
			cards := make([]streamSong, 0, len(decoded.Songs))
			for _, row := range decoded.Songs {
				quality := textField(row["quality"])
				if quality == "" {
					quality = textField(row["format"])
				}
				bitDepth := intField(row["bit_depth"])
				if bitDepth == 0 {
					bitDepth = intField(row["bitDepth"])
				}
				sampleRate := intField(row["sample_rate"])
				if sampleRate == 0 {
					sampleRate = intField(row["sampleRate"])
				}
				cards = append(cards, streamSong{
					ID: engineIDField(row["id"]), Source: textField(row["source"]), Name: textField(row["name"]),
					Artist: textField(row["artist"]), Album: textField(row["album"]), Duration: intField(row["duration"]),
					Quality: quality, BitDepth: bitDepth, SampleRate: sampleRate,
				})
			}
			return cards
		}
		return nil
	}
	return parseEngineCards(body)
}

func rankStreamCandidates(plan SearchPlan, service string, cards []streamSong) []streamSong {
	type ranked struct {
		song  streamSong
		score int64
		order int
	}
	matches := make([]ranked, 0, len(cards))
	wantNeteaseID := ""
	if service == "netease" && plan.NeteaseSongID > 0 {
		wantNeteaseID = strconv.FormatInt(plan.NeteaseSongID, 10)
	}
	for _, card := range cards {
		cardSource := strings.TrimSpace(card.Source)
		if cardSource == "" {
			cardSource = service
		} else if normalized, ok := streamServiceName(cardSource); ok {
			cardSource = normalized
		}
		if !strings.EqualFold(cardSource, service) {
			continue
		}
		card.Source = service
		if wantNeteaseID != "" {
			// A durable NetEase recording id is stronger than a re-tagged album
			// or compilation label. Never accept a different id heuristically.
			if strings.TrimSpace(card.ID) != wantNeteaseID {
				continue
			}
			matches = append(matches, ranked{song: card, score: -(1 << 60), order: len(matches)})
			continue
		}
		score, ok := streamCandidateScore(plan, card)
		if !ok {
			continue
		}
		matches = append(matches, ranked{song: card, score: score, order: len(matches)})
	}
	sort.SliceStable(matches, func(i, j int) bool {
		left := streamSongQualityRank(matches[i].song)
		right := streamSongQualityRank(matches[j].song)
		if diff := compareCandidateSoundQuality(left, right); diff != 0 {
			return diff > 0
		}
		if matches[i].score != matches[j].score {
			return matches[i].score < matches[j].score
		}
		if diff := compareCandidateQuality(left, right); diff != 0 {
			return diff > 0
		}
		return matches[i].order < matches[j].order
	})
	out := make([]streamSong, 0, len(matches))
	for _, match := range matches {
		out = append(out, match.song)
	}
	return out
}

func streamKnownSongMatches(plan SearchPlan, song streamSong) bool {
	if song.ID == "" || song.Source == "" || strings.TrimSpace(song.Name) == "" {
		return false
	}
	if strings.TrimSpace(plan.ExpectedArtist) != "" &&
		(strings.TrimSpace(song.Artist) == "" || !streamArtistIdentityMatches(plan.ExpectedArtist, song.Artist)) {
		return false
	}
	if plan.ExpectedDuration > 0 && song.Duration > 0 && absInt(song.Duration-plan.ExpectedDuration) > 3 {
		return false
	}
	if streamSourceIsCoverRisk(song.Source) &&
		(plan.ExpectedDuration <= 0 || song.Duration <= 0 ||
			absInt(song.Duration-plan.ExpectedDuration) > 3) {
		return false
	}
	expectedTrack := strings.TrimSpace(firstNonEmpty(plan.PlaylistTrack, neteasePlaylistTitle(plan)))
	if expectedTrack != "" {
		if !neteaseAlternateTitleMatches(expectedTrack, song.Name) || streamVersionConflict(expectedTrack, song.Name) {
			return false
		}
		album := strings.TrimSpace(plan.ExpectedTitle)
		expectedText := expectedTrack
		if album != "" && normalizeKey(album) != normalizeKey(expectedTrack) {
			expectedText += " " + album
		}
		if streamAlbumVersionConflict(expectedText, song.Album) {
			return false
		}
		return true
	}
	album := strings.TrimSpace(plan.ExpectedTitle)
	// The album label itself may differ between providers (the known song is
	// usually the other catalogue's release), so only version qualifiers on
	// the album are a conflict, not a different release name.
	if streamAlbumVersionConflict(album, song.Album) {
		return false
	}
	return streamVersionConflict(album, song.Name) == false
}

func streamSourceIsCoverRisk(service string) bool {
	switch strings.ToLower(strings.TrimSpace(service)) {
	case "kugou", "kuwo", "migu", "qianqian", "joox":
		return true
	default:
		return false
	}
}

func streamCandidateScore(plan SearchPlan, song streamSong) (int64, bool) {
	expectedTitle := strings.TrimSpace(plan.ExpectedTitle)
	playlistTrack := strings.TrimSpace(neteasePlaylistTitle(plan))
	if playlistTrack != "" {
		if !streamPlaylistCardMatches(plan, song) {
			return 0, false
		}
	} else {
		if !streamTitleIdentityMatches(plan, song) {
			return 0, false
		}
		// A known artist on the request must be present on the candidate.
		// Treating an empty candidate artist as acceptable let unidentified
		// covers slip through when the engine omitted the credit.
		if strings.TrimSpace(plan.ExpectedArtist) != "" {
			if strings.TrimSpace(song.Artist) == "" || !streamArtistsMatchForCard(plan, song) {
				return 0, false
			}
		}
		if plan.ExpectedDuration > 0 && song.Duration > 0 && absInt(song.Duration-plan.ExpectedDuration) > 3 {
			return 0, false
		}
		if streamVersionConflict(expectedTitle, song.Name) {
			return 0, false
		}
	}
	if streamAlbumVersionConflict(streamExpectedVersionText(plan, playlistTrack), song.Album) {
		return 0, false
	}
	// Cover-heavy public sources lack durable recording IDs and frequently
	// omit duration. Do not auto-ingest from them without explicit duration
	// evidence; let the fallback continue or park the job for review instead.
	if streamSourceIsCoverRisk(song.Source) &&
		(plan.ExpectedDuration <= 0 || song.Duration <= 0 ||
			absInt(song.Duration-plan.ExpectedDuration) > 3) {
		return 0, false
	}

	score := int64(0)
	if playlistTrack == "" {
		playlistTrack = expectedTitle
	}
	if normalizeKey(playlistTrack) == normalizeKey(song.Name) {
		score -= 1_000_000
	} else if normalizeKey(stripNeteaseTitleQualifiers(playlistTrack)) == normalizeKey(stripNeteaseTitleQualifiers(song.Name)) {
		score -= 500_000
	}
	if strings.TrimSpace(song.Artist) == "" {
		score += 100_000
	} else if normalizeNeteaseArtist(plan.ExpectedArtist) == normalizeNeteaseArtist(song.Artist) {
		score -= 250_000
	}
	if plan.ExpectedDuration > 0 {
		if song.Duration > 0 {
			score += int64(absInt(song.Duration-plan.ExpectedDuration)) * 1_000
		} else {
			score += 50_000
		}
	}
	if normalizeKey(normalizePlaylistAlbumTitle(song.Album)) == normalizeKey(normalizePlaylistAlbumTitle(expectedTitle)) {
		score -= 10_000
	}
	return score, true
}

// engineCard matches one song card on the engine's result page.
var engineCard = regexp.MustCompile(`(?s)<li class="song-card"(.*?)>`)

// engineCardAttr reads one data- attribute out of a card's attribute block.
func engineCardAttr(block, name string) string {
	match := regexp.MustCompile(`data-` + name + `="([^"]*)"`).FindStringSubmatch(block)
	if match == nil {
		return ""
	}
	return html.UnescapeString(strings.TrimSpace(match[1]))
}

// parseEngineCards reads every result card. A page without cards means "no
// result", which is not an error.
func parseEngineCards(body []byte) []streamSong {
	matches := engineCard.FindAllStringSubmatch(string(body), -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]streamSong, 0, len(matches))
	for _, match := range matches {
		block := match[1]
		id := engineCardAttr(block, "id")
		name := engineCardAttr(block, "name")
		if id == "" || name == "" {
			continue
		}
		seconds := 0
		if value, err := strconv.Atoi(engineCardAttr(block, "duration")); err == nil {
			seconds = value
		}
		out = append(out, streamSong{
			ID: id, Source: engineCardAttr(block, "source"), Name: name,
			Artist: engineCardAttr(block, "artist"), Album: engineCardAttr(block, "album"), Duration: seconds,
		})
	}
	return out
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func compactIdentityText(value string) string {
	var builder strings.Builder
	for _, r := range foldPlaylistMatchText(value) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

// streamArtistOnlyQualifier counts qualifier words that are meaningful for a
// performer credit but are intentionally not a universal song-title token.
// Plain "DJ" would also turn every legitimate DJ stage name into a conflict,
// so the count is only compared between the expected and observed credit.
var streamArtistQualifierPatterns = []struct {
	token string
	re    *regexp.Regexp
}{
	{"cover", regexp.MustCompile(`(?i)(^|[^a-z0-9])(?:covers?|covered|covering|cover(?:ed)?\s+by|翻唱|翻自)([^a-z0-9]|$)`)},
	{"tribute", regexp.MustCompile(`(?i)(^|[^a-z0-9])tribut(?:e|es|ing|to)([^a-z0-9]|$)`)},
	{"dj", regexp.MustCompile(`(?i)(^|[^a-z0-9])dj([^a-z0-9]|$)`)},
	{"karaoke", regexp.MustCompile(`(?i)(^|[^a-z0-9])(?:karaoke|卡拉\s*ok|卡拉OK)([^a-z0-9]|$)`)},
	{"instrumental", regexp.MustCompile(`(?i)(^|[^a-z0-9])(?:instrumental|off\s*vocal|伴奏|无人声|無人聲)([^a-z0-9]|$)`)},
	{"spedup", regexp.MustCompile(`(?i)(^|[^a-z0-9])(?:sped\s*up|speed\s*up|加速)([^a-z0-9]|$)`)},
	{"slowed", regexp.MustCompile(`(?i)(^|[^a-z0-9])(?:slowed|降速|慢速|减速|減速)([^a-z0-9]|$)`)},
	{"reverb", regexp.MustCompile(`(?i)(^|[^a-z0-9])(?:slowed\s*(?:\+\s*reverb|&\s*reverb|reverb)|reverb)([^a-z0-9]|$)`)},
	{"nightcore", regexp.MustCompile(`(?i)(^|[^a-z0-9])nightcore([^a-z0-9]|$)`)},
	{"malevocal", regexp.MustCompile(`男声|男嗓`)},
	{"femalevocal", regexp.MustCompile(`女声|女嗓`)},
	{"smokyvocal", regexp.MustCompile(`烟嗓|煙嗓`)},
}

func streamArtistQualifierConflict(expected, actual string) bool {
	if songversion.Conflict(foldPlaylistMatchText(expected), foldPlaylistMatchText(actual)) {
		return true
	}
	want := streamArtistQualifierCounts(expected)
	got := streamArtistQualifierCounts(actual)
	for token, count := range got {
		if count > want[token] {
			return true
		}
	}
	return false
}

func streamArtistQualifierCounts(value string) map[string]int {
	folded := foldPlaylistMatchText(value)
	out := map[string]int{}
	for _, item := range streamArtistQualifierPatterns {
		out[item.token] = len(item.re.FindAllStringIndex(folded, -1))
	}
	return out
}

// streamBilingualArtistAliasMatch accepts the Han or Latin half of a bilingual
// artist credit only when the other side is empty: "MC HotDog 热狗" may be
// credited as "MC HotDog" or "热狗", but "翻唱自MC HotDog" or
// "MC HotDog (Cover by X)" still carries extra identity and is rejected.
func streamBilingualArtistAliasMatch(expected, actual string) bool {
	expectedParts := streamCreditArtists(expected)
	actualParts := streamCreditArtists(actual)
	for _, expectedArtist := range expectedParts {
		halves := streamBilingualArtistHalves(expectedArtist)
		if len(halves) < 2 {
			continue
		}
		for _, actualArtist := range actualParts {
			key := artistnorm.Key(actualArtist)
			if key == "" {
				continue
			}
			for _, half := range halves {
				if half == key {
					return true
				}
			}
		}
	}
	return false
}

func streamBilingualArtistHalves(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" || !containsHanRune(value) || !containsLatinLetterRune(value) {
		return nil
	}
	var han, latin strings.Builder
	for _, r := range value {
		switch {
		case unicode.Is(unicode.Han, r):
			han.WriteRune(r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			latin.WriteRune(r)
		}
	}
	hanKey := artistnorm.Key(han.String())
	latinKey := artistnorm.Key(latin.String())
	if hanKey == "" || latinKey == "" {
		return nil
	}
	return []string{hanKey, latinKey}
}

func containsHanRune(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

func containsLatinLetterRune(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsLetter(r) && unicode.Is(unicode.Latin, r)
	})
}

var (
	streamCommaSuffixExpr        = regexp.MustCompile(`(?i)^\s*(?:jr\.?|sr\.?|ii|iii|iv|inc\.?|ltd\.?|co\.?)\b`)
	streamTitleFeatBracketExpr   = regexp.MustCompile(`(?i)[\(\[（【]\s*(?:(?:feat|ft)\.\s*|(?:feat|ft|featuring)\s+)([^\(\)\[\]（）【】]+)[\)\]）】]`)
	streamTitleFeatUnbracketExpr = regexp.MustCompile(`(?i)(?:^|\s)(?:(?:feat|ft)\.\s*|featuring\s+)([^\(\)\[\]（）【】]+)`)
)

func splitSafeCommaArtists(value string) string {
	if !strings.Contains(value, ", ") {
		return value
	}
	parts := strings.Split(value, ", ")
	if len(parts) < 2 {
		return value
	}
	var out []string
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		if len(out) > 0 && streamCommaSuffixExpr.MatchString(trimmed) {
			out[len(out)-1] = out[len(out)-1] + ", " + trimmed
			continue
		}
		out = append(out, trimmed)
	}
	return strings.Join(out, "\n")
}

func streamCreditArtists(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	// "&" is a common catalog separator for collaborations. Keep unspaced "&"
	// and ASCII "/" intact because they can belong to a single act's name.
	value = strings.ReplaceAll(value, " & ", "\n")
	value = strings.ReplaceAll(value, " ＆ ", "\n")
	value = strings.ReplaceAll(value, "＆", "\n")
	value = splitSafeCommaArtists(value)
	return flattenPlaylistArtists(splitPlaylistArtists(value))
}

func extractFeatArtistsFromTitle(title string) string {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return ""
	}
	parts := make([]string, 0, 2)
	for _, m := range streamTitleFeatBracketExpr.FindAllStringSubmatch(trimmed, -1) {
		if len(m) >= 2 && strings.TrimSpace(m[1]) != "" {
			parts = append(parts, strings.TrimSpace(m[1]))
		}
	}
	outside := streamTitleFeatBracketExpr.ReplaceAllString(trimmed, " ")
	for _, m := range streamTitleFeatUnbracketExpr.FindAllStringSubmatch(outside, -1) {
		if len(m) >= 2 && strings.TrimSpace(m[1]) != "" {
			parts = append(parts, strings.TrimSpace(m[1]))
		}
	}
	return strings.Join(parts, " / ")
}

func expectedTrackTitleForArtistFeat(plan SearchPlan) string {
	if title := strings.TrimSpace(neteasePlaylistTitle(plan)); title != "" {
		return title
	}
	return strings.TrimSpace(plan.ExpectedTitle)
}

func mergeArtistWithTitleFeat(artist, title string) string {
	artist = strings.TrimSpace(artist)
	feat := extractFeatArtistsFromTitle(title)
	if feat == "" {
		return artist
	}
	if artist == "" {
		return feat
	}
	existing := streamCreditArtists(artist)
	extras := make([]string, 0, 2)
	for _, candidate := range streamCreditArtists(feat) {
		dup := false
		for _, have := range existing {
			if streamSingleArtistMatches(have, candidate) {
				dup = true
				break
			}
		}
		if !dup {
			extras = append(extras, candidate)
			existing = append(existing, candidate)
		}
	}
	if len(extras) == 0 {
		return artist
	}
	return artist + " / " + strings.Join(extras, " / ")
}

// streamArtistsMatchForCard 在严格双射之外，为 Qobuz/Apple Music 等正规版权目录
// 兼容两类真实元数据差异：
//  1. 合作歌手被写在请求侧或候选侧曲名中（如 Title="Song (feat. B)"、Artist="A" vs Artist="A / B"），
//     双向对称提取参与艺人集合严格双射比对；
//  2. 网易云漏标或多标次要合作者，仅当主歌手命中、无翻唱/DJ 修饰词、版本一致且具备有效时长证据（<=3s）时放行。
func streamArtistsMatchForCard(plan SearchPlan, song streamSong) bool {
	expectedArtist := strings.TrimSpace(plan.ExpectedArtist)
	actualArtist := strings.TrimSpace(song.Artist)
	expectedWithFeat := mergeArtistWithTitleFeat(expectedArtist, expectedTrackTitleForArtistFeat(plan))
	actualWithFeat := mergeArtistWithTitleFeat(actualArtist, song.Name)

	if streamArtistIdentityMatches(expectedWithFeat, actualWithFeat) {
		return true
	}
	if streamSourceIsCoverRisk(song.Source) {
		return false
	}
	if streamArtistQualifierConflict(expectedWithFeat, actualWithFeat) {
		return false
	}
	// 无有效时长证据时严禁放行超集/子集歌手（避免预期“周杰伦”在无时长时误放行“周杰伦 / 无关合作者”）。
	if plan.ExpectedDuration <= 0 || song.Duration <= 0 || absInt(song.Duration-plan.ExpectedDuration) > 3 {
		return false
	}
	// 正向：网易云仅标主歌手、版权目录补全了合作歌手，仅当版本不冲突且时长吻合时放行。
	if streamCatalogArtistsMatch(expectedWithFeat, actualWithFeat) {
		return true
	}
	// 反向：请求侧标了多位合作歌手（含标题 feat.），版权目录只标了主歌手，
	// 必须显式校验主歌手 want[0] 命中且所有候选艺人均属于请求集合、并有时长证据吻合。
	want := streamCreditArtists(expectedWithFeat)
	got := streamCreditArtists(actualWithFeat)
	if len(want) > 1 && len(got) >= 1 && len(got) < len(want) {
		primaryMatched := false
		allGotInWant := true
		for _, g := range got {
			if streamSingleArtistMatches(want[0], g) {
				primaryMatched = true
			}
			matched := false
			for _, w := range want {
				if streamSingleArtistMatches(w, g) {
					matched = true
					break
				}
			}
			if !matched {
				allGotInWant = false
				break
			}
		}
		if primaryMatched && allGotInWant {
			return true
		}
	}
	return false
}

func streamArtistIdentityMatches(expected, actual string) bool {
	got := streamCreditArtists(actual)
	if len(got) == 0 {
		return false
	}
	wantSeen := map[string]bool{}
	var want []string
	for _, expectedArtist := range streamCreditArtists(expected) {
		key := artistnorm.Key(expectedArtist)
		if key == "" || wantSeen[key] {
			continue
		}
		wantSeen[key] = true
		want = append(want, expectedArtist)
	}
	if len(want) == 0 {
		return false
	}
	if streamArtistQualifierConflict(strings.Join(want, " / "), strings.Join(got, " / ")) {
		return false
	}
	used := make(map[int]bool, len(got))
	for _, expectedArtist := range want {
		found := false
		for i, actualArtist := range got {
			if used[i] || !streamSingleArtistMatches(expectedArtist, actualArtist) {
				continue
			}
			used[i], found = true, true
			break
		}
		if !found {
			return false
		}
	}
	for i := range got {
		if !used[i] {
			return false
		}
	}
	return true
}

// streamCatalogArtistsMatch matches the built-in NetEase catalogue, whose rows
// carry the canonical credit list. Playlist rows frequently omit a featured
// credit ("kobasolo / 春茶" listed as "kobasolo"), so every expected artist
// must still be credited but extra credits are tolerated — unless the extra
// credit carries a cover/tribute/DJ/version qualifier, which still rejects the
// row. Durable catalog IDs plus title, album-version and duration checks keep
// this path from admitting covers.
func streamCatalogArtistsMatch(expected, actual string) bool {
	got := streamCreditArtists(actual)
	if len(got) == 0 {
		return false
	}
	wantSeen := map[string]bool{}
	var want []string
	for _, expectedArtist := range streamCreditArtists(expected) {
		key := artistnorm.Key(expectedArtist)
		if key == "" || wantSeen[key] {
			continue
		}
		wantSeen[key] = true
		want = append(want, expectedArtist)
	}
	if len(want) == 0 {
		return false
	}
	if streamArtistQualifierConflict(strings.Join(want, " / "), strings.Join(got, " / ")) {
		return false
	}
	for _, expectedArtist := range want {
		found := false
		for _, actualArtist := range got {
			if streamSingleArtistMatches(expectedArtist, actualArtist) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func streamSingleArtistMatches(expected, actual string) bool {
	if artistnorm.Same(expected, actual) || compactIdentityText(expected) == compactIdentityText(actual) {
		return true
	}
	return streamChineseDJAliasMatches(expected, actual) || streamBilingualArtistAliasMatch(expected, actual)
}

func streamChineseDJAliasMatches(expected, actual string) bool {
	want := splitPlaylistArtists(expected)
	got := splitPlaylistArtists(actual)
	strip := func(value string) string {
		value = strings.TrimSpace(value)
		runes := []rune(value)
		if len(runes) > 2 && strings.EqualFold(string(runes[:2]), "dj") && unicode.Is(unicode.Han, runes[2]) {
			return compactIdentityText(string(runes[2:]))
		}
		return ""
	}
	for _, expectedArtist := range flattenPlaylistArtists(want) {
		expectedKey := compactIdentityText(expectedArtist)
		expectedPlain := strip(expectedArtist)
		for _, actualArtist := range flattenPlaylistArtists(got) {
			actualKey := compactIdentityText(actualArtist)
			actualPlain := strip(actualArtist)
			if expectedPlain != "" && expectedPlain == actualKey || actualPlain != "" && actualPlain == expectedKey {
				return true
			}
		}
	}
	return false
}
func streamVersionConflict(expected, candidate string) bool {
	return songversion.ConflictForStreaming(foldPlaylistMatchText(expected), foldPlaylistMatchText(candidate))
}

// streamExpectedVersionText combines the requested track title and album title
// so a legitimate version qualifier already present on the request (for example
// "NIGHT DANCER (粤语版)") remains accepted while a qualifier only on a cover
// album is rejected.
func streamExpectedVersionText(plan SearchPlan, playlistTrack string) string {
	title := strings.TrimSpace(playlistTrack)
	if title == "" {
		title = strings.TrimSpace(plan.ExpectedTitle)
	}
	album := strings.TrimSpace(plan.ExpectedTitle)
	if title != "" && album != "" && normalizeKey(title) != normalizeKey(album) {
		return title + " " + album
	}
	if title != "" {
		return title
	}
	return album
}

func streamAlbumVersionConflict(expected, candidateAlbum string) bool {
	return songversion.AlbumConflict(foldPlaylistMatchText(expected), foldPlaylistMatchText(candidateAlbum))
}

func streamPlaylistCardMatches(plan SearchPlan, song streamSong) bool {
	if !streamArtistsMatchForCard(plan, song) || !streamTitleIdentityMatches(plan, song) {
		return false
	}
	trackTitle := strings.TrimSpace(plan.PlaylistTrack)
	if trackTitle == "" {
		trackTitle = strings.TrimSpace(neteasePlaylistTitle(plan))
	}
	if trackTitle != "" && !streamGelatoRemixAlias(plan, song) && !streamGelatoBilingualAlias(plan, song) && streamVersionConflict(trackTitle, song.Name) {
		return false
	}
	if streamAlbumVersionConflict(streamExpectedVersionText(plan, trackTitle), song.Album) {
		return false
	}
	return plan.ExpectedDuration <= 0 || song.Duration <= 0 || absInt(song.Duration-plan.ExpectedDuration) <= 3
}
func streamTitleIdentityMatches(plan SearchPlan, song streamSong) bool {
	expected := strings.TrimSpace(neteasePlaylistTitle(plan))
	if expected == "" {
		expected = strings.TrimSpace(plan.ExpectedTitle)
	}
	if neteaseAlternateTitleMatches(expected, song.Name) {
		return true
	}
	cleanExpected := songversion.StripPromoAnnotations(expected)
	cleanCandidate := songversion.StripPromoAnnotations(song.Name)
	if (cleanExpected != expected || cleanCandidate != song.Name) && neteaseAlternateTitleMatches(cleanExpected, cleanCandidate) {
		return true
	}
	if streamGelatoRemixAlias(plan, song) || streamGelatoBilingualAlias(plan, song) {
		return true
	}
	if plan.ExpectedDuration > 0 && song.Duration > 0 && absInt(song.Duration-plan.ExpectedDuration) <= 3 &&
		!streamVersionConflict(expected, song.Name) {
		base := compactIdentityText(stripNeteaseTitleQualifiers(cleanExpected))
		candidateBase := compactIdentityText(stripNeteaseTitleQualifiers(cleanCandidate))
		// Compare the complete base title rather than a substring: a short
		// request title like "Hello" must not admit an unrelated longer track
		// such as "Hello World" merely because the durations are close.
		if base != "" && base == candidateBase {
			return true
		}
	}
	return false
}
func streamGelatoRemixAlias(plan SearchPlan, song streamSong) bool {
	return compactIdentityText(strings.TrimSpace(plan.PlaylistTrack)) == "兔子舞" &&
		strings.Contains(compactIdentityText(strings.TrimSpace(plan.ExpectedArtist)), "gelato") &&
		strings.Contains(compactIdentityText(strings.TrimSpace(song.Name)), "兔子舞") &&
		normalizeKey(plan.ExpectedTitle) == normalizeKey(song.Album) &&
		plan.ExpectedDuration > 0 && song.Duration > 0 && absInt(song.Duration-plan.ExpectedDuration) <= 3
}

// streamGelatoBilingualAlias 只放行同一首 Gelato 录音的已知英文发行名
// （Penguin's Game / Penguin's Game (Extended Version)）：要求艺人、专辑同名
// 且时长一致，避免把任意同长度曲目当作兔子舞。
func streamGelatoBilingualAlias(plan SearchPlan, song streamSong) bool {
	if compactIdentityText(strings.TrimSpace(plan.PlaylistTrack)) != "兔子舞" {
		return false
	}
	if !strings.Contains(compactIdentityText(strings.TrimSpace(plan.ExpectedArtist)), "gelato") {
		return false
	}
	if !strings.Contains(compactIdentityText(strings.TrimSpace(song.Artist)), "gelato") {
		return false
	}
	if compactIdentityText(stripNeteaseTitleQualifiers(song.Name)) != "penguinsgame" {
		return false
	}
	if normalizeKey(song.Album) != normalizeKey(song.Name) {
		return false
	}
	return plan.ExpectedDuration > 0 && song.Duration > 0 && absInt(song.Duration-plan.ExpectedDuration) <= 3
}
func (a *App) streamDownload(ctx context.Context, base string, song *streamSong, token string) ([]byte, string, error) {
	endpoint, err := url.Parse(base + "/download")
	if err != nil {
		return nil, downloadpolicy.ClassNoResult, err
	}
	values := endpoint.Query()
	values.Set("id", song.ID)
	values.Set("source", song.Source)
	values.Set("name", song.Name)
	values.Set("artist", song.Artist)
	values.Set("album", song.Album)
	endpoint.RawQuery = values.Encode()
	return a.engineGET(ctx, base, endpoint.String(), token)
}

func setManagedNeteaseCookie(ctx context.Context, base, token, cookie string) error {
	target, err := url.Parse(base)
	if err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" || token == "" {
		return errors.New("invalid managed engine endpoint")
	}
	body, err := json.Marshal(map[string]string{"netease": cookie})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/cookies", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(engineTokenHeader, token)
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("managed engine refused credentials")
	}
	return nil
}

func (a *App) engineGET(ctx context.Context, base, endpoint, token string) ([]byte, string, error) {
	finish := a.beginEngineRequest(base)
	defer finish()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, downloadpolicy.ClassNoResult, err
	}
	request.Header.Set("Accept", "application/json, audio/flac")
	request.Header.Set("User-Agent", "MusicOps")
	if token != "" {
		// The bundled go-music-dl refuses requests without this header.
		request.Header.Set(engineTokenHeader, token)
	}
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Do(request)
	if err != nil {
		return nil, downloadpolicy.ClassNetwork, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return nil, downloadpolicy.ClassAuth, errors.New("auth")
	}
	if response.StatusCode == http.StatusTooManyRequests {
		return nil, downloadpolicy.ClassRateLimited, errors.New("rate limited")
	}
	if response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusTooEarly || response.StatusCode >= 500 {
		return nil, downloadpolicy.ClassNetwork, errors.New("temporary upstream failure")
	}
	if response.StatusCode != http.StatusOK {
		return nil, downloadpolicy.ClassNoResult, errors.New("status")
	}
	maxBytes := int64(audiorelease.MaxStagedAudioBytes)
	if response.ContentLength > maxBytes {
		return nil, downloadpolicy.ClassNoResult, errors.New("audio response exceeds maximum size")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		return nil, downloadpolicy.ClassNetwork, err
	}
	if int64(len(body)) > maxBytes {
		return nil, downloadpolicy.ClassNoResult, errors.New("audio response truncated at maximum size")
	}
	if response.ContentLength > 0 && int64(len(body)) != response.ContentLength {
		return nil, downloadpolicy.ClassNetwork, errors.New("audio response size mismatch")
	}
	return body, "", nil
}

// streamAudioDecoder 允许单测注入解码校验器，默认使用本机/内置 ffmpeg 全帧解码。
var streamAudioDecoder func(data []byte) error

// streamAudioFFmpegLookPath 允许测试注入 ffmpeg 查找失败场景；生产路径找不到
// 解码器时必须 fail-closed，不能把“没有校验工具”当成校验通过。
var streamAudioFFmpegLookPath = exec.LookPath

// resolveStreamFFmpegPath 优先使用安装包内置 tools 目录的 ffmpeg，再回退 PATH；
// 校验与转码共用同一解析逻辑，避免 Windows 安装目录未进 PATH 时误报缺 ffmpeg。
func resolveStreamFFmpegPath() (string, error) {
	toolsDir := ""
	if override := strings.TrimSpace(os.Getenv("MUSICOPS_SERVICES_DIR")); override != "" {
		toolsDir = filepath.Dir(filepath.Clean(override))
	} else if exe, err := os.Executable(); err == nil {
		toolsDir = filepath.Join(filepath.Dir(exe), "tools")
	}
	if toolsDir != "" {
		names := []string{"ffmpeg", "ffmpeg.exe"}
		if filepath.Separator == '\\' {
			names = []string{"ffmpeg.exe", "ffmpeg"}
		}
		for _, name := range names {
			candidate := filepath.Join(toolsDir, name)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, nil
			}
		}
	}
	return streamAudioFFmpegLookPath("ffmpeg")
}

func validStreamAudio(data []byte, artist, title string, wantSeconds int) error {
	return validStreamAudioContext(context.Background(), data, artist, title, wantSeconds)
}

func validStreamAudioContext(ctx context.Context, data []byte, artist, title string, wantSeconds int) error {
	if len(data) < 1024 || !isFLACBytes(data) {
		return errors.New("不是可校验的 FLAC")
	}
	tags, err := flactags.ReadBytes(data)
	if err != nil {
		return err
	}
	if tags.StreamInfo.SampleRate == 0 || tags.StreamInfo.TotalSamples == 0 {
		return errors.New("没有时长")
	}
	if err := verifyFLACAudioFramesPresent(data); err != nil {
		return err
	}
	if streamAudioDecoder != nil {
		if err := streamAudioDecoder(data); err != nil {
			return fmt.Errorf("FLAC 音频帧解码校验失败: %w", err)
		}
	} else if err := verifyFLACFramesWithFFmpeg(ctx, data); err != nil {
		return fmt.Errorf("FLAC 音频帧解码校验失败: %w", err)
	}
	if artist != "" && !strings.EqualFold(strings.TrimSpace(tags.Artist), artist) {
		return errors.New("艺人与文件标签不一致")
	}
	if title != "" && !strings.EqualFold(strings.TrimSpace(tags.Title), title) {
		return errors.New("曲名与文件标签不一致")
	}
	if wantSeconds > 0 {
		got := float64(tags.StreamInfo.TotalSamples) / float64(tags.StreamInfo.SampleRate)
		if math.Abs(got-float64(wantSeconds)) > 2 {
			return errors.New("时长超出 2 秒")
		}
	}
	return nil
}

// verifyFLACAudioFramesPresent 解析元数据块边界并确认后续确实存在合法的 FLAC 音频帧同步码，
// 防止仅含 STREAMINFO 头而无音频帧或帧头损坏的伪造/截断文件通过基础校验。
func verifyFLACAudioFramesPresent(data []byte) error {
	offset := 4
	for {
		if offset+4 > len(data) {
			return errors.New("FLAC 元数据块截断")
		}
		header := data[offset]
		isLast := (header & 0x80) != 0
		blockLen := int(data[offset+1])<<16 | int(data[offset+2])<<8 | int(data[offset+3])
		offset += 4
		if offset+blockLen > len(data) {
			return errors.New("FLAC 元数据块越界")
		}
		offset += blockLen
		if isLast {
			break
		}
	}
	if offset+2 > len(data) {
		return errors.New("FLAC 缺少音频帧数据")
	}
	// FLAC 音频帧以 14-bit 同步码 0x3FFE 开头，即首字节 0xFF、次字节高 6 位为 111110（0xF8 或 0xF9）。
	if data[offset] != 0xFF || (data[offset+1]&0xFE) != 0xF8 {
		return errors.New("FLAC 音频帧同步码无效")
	}
	return nil
}

func verifyFLACFramesWithFFmpeg(parent context.Context, data []byte) error {
	ffmpegPath, err := resolveStreamFFmpegPath()
	if err != nil {
		return errors.New("找不到 ffmpeg，无法执行 FLAC 全帧解码校验，拒绝在未校验的情况下入库")
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	// 通过 stdin 管道直传 FLAC 字节流，不写系统 /tmp，避免大文件并发校验打满容器临时分区。
	cmd := exec.CommandContext(ctx, ffmpegPath, "-v", "error", "-xerror", "-err_detect", "explode", "-threads", "1", "-f", "flac", "-i", "pipe:0", "-map", "0:a:0", "-f", "null", "-")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return err
		}
		return errors.New(msg)
	}
	return nil
}

func streamStagingDigest(body []byte, fields ...string) []byte {
	digest := sha256.New()
	for _, field := range fields {
		fmt.Fprintf(digest, "%q ", field)
	}
	_, _ = digest.Write(body)
	return digest.Sum(nil)[:16]
}

func safeStreamID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "track"
	}
	if b.Len() > 40 {
		return b.String()[:40]
	}
	return b.String()
}
