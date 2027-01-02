package app

// Apple Music source through gamdl. gamdl does the authenticated Apple Music
// download; this file only searches the public iTunes catalogue, runs gamdl,
// proves the result is lossless FLAC/ALAC, stages it and hands it to the
// existing publish pipeline (scrape, no track-number prefix, lyrics credit).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/gamdl"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

const appleMusicMaxCandidates = 4

// appleMusicITunesHTTPClient 复用共享连接池与合理超时，避免每次 iTunes 检索循环新建 Client 泄露空闲连接。
var appleMusicITunesHTTPClient = &http.Client{
	Timeout: 20 * time.Second,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	},
}

var errAppleMusicRateLimited = errors.New("iTunes 检索触发限流")

func isAppleMusicSearchRateLimited(statusCode int, body []byte) bool {
	if statusCode == http.StatusTooManyRequests {
		return true
	}
	if statusCode == http.StatusForbidden {
		lower := strings.ToLower(string(body))
		return strings.Contains(lower, "rate limit") ||
			strings.Contains(lower, "too many requests") ||
			strings.Contains(lower, "throttl")
	}
	return false
}

func classifyAppleMusicError(err error) string {
	if err == nil {
		return downloadpolicy.ClassNoResult
	}
	if errors.Is(err, errAppleMusicRateLimited) {
		return downloadpolicy.ClassRateLimited
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "http 429") ||
		strings.Contains(lower, "status 429") ||
		strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "限流") {
		return downloadpolicy.ClassRateLimited
	}
	return downloadpolicy.ClassNetwork
}

type appleMusicCandidate struct {
	song    streamSong
	url     string
	artwork string
}

// shouldTryGamdlPriority reports whether a search job should try Apple Music
// (gamdl) ahead of the private trackers, mirroring the Qobuz priority seam.
func (a *App) shouldTryGamdlPriority(job workflow.Job, plan SearchPlan) bool {
	if plan.Synthetic || plan.NeteaseOnly || !plan.Identity.IdentityConfirmed {
		return false
	}
	if !a.appleMusicGamdlReady() {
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

type appleMusicITunesResponse struct {
	Results []struct {
		TrackID        int64  `json:"trackId"`
		TrackName      string `json:"trackName"`
		ArtistName     string `json:"artistName"`
		CollectionName string `json:"collectionName"`
		TrackTimeMS    int64  `json:"trackTimeMillis"`
		TrackViewURL   string `json:"trackViewUrl"`
		ArtworkURL     string `json:"artworkUrl100"`
	} `json:"results"`
}

// appleMusicSearchCandidates queries the public iTunes search endpoint and
// ranks the results with the same identity/version/duration rules as every
// other streaming source.
func (a *App) appleMusicSearchCandidates(ctx context.Context, plan SearchPlan) ([]appleMusicCandidate, error) {
	base := a.appleMusicOrigin("itunes", "https://itunes.apple.com")
	storefront := a.appleMusicStorefront()
	queries := qobuzSearchQueries(plan)
	if len(queries) == 0 {
		return nil, nil
	}
	var lastErr error
	for _, query := range queries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		params := url.Values{}
		params.Set("term", query)
		params.Set("country", storefront)
		params.Set("media", "music")
		params.Set("entity", "song")
		params.Set("limit", "15")
		requestURL := strings.TrimRight(base, "/") + "/search?" + params.Encode()
		requestCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, requestURL, nil)
		if err != nil {
			cancel()
			return nil, err
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("User-Agent", "MusicOps/1.1 (+https://github.com/wsdbb72/MusicOps)")
		response, err := appleMusicITunesHTTPClient.Do(request)
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		response.Body.Close()
		cancel()
		if readErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = readErr
			continue
		}
		if isAppleMusicSearchRateLimited(response.StatusCode, body) {
			retryAfter := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(response.Header.Get("Retry-After")))
			if retryAfter != "" {
				return nil, fmt.Errorf("%w（HTTP %d，Retry-After=%s）", errAppleMusicRateLimited, response.StatusCode, retryAfter)
			}
			return nil, fmt.Errorf("%w（HTTP %d）", errAppleMusicRateLimited, response.StatusCode)
		}
		if response.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("iTunes 检索返回 HTTP %d", response.StatusCode)
			continue
		}
		var decoded appleMusicITunesResponse
		if err := json.Unmarshal(body, &decoded); err != nil {
			lastErr = err
			continue
		}
		songs := make([]streamSong, 0, len(decoded.Results))
		byID := map[string]appleMusicCandidate{}
		for _, item := range decoded.Results {
			if item.TrackID == 0 || strings.TrimSpace(item.TrackViewURL) == "" {
				continue
			}
			if err := gamdl.ValidateOutputURL(item.TrackViewURL); err != nil {
				continue
			}
			id := strconv.FormatInt(item.TrackID, 10)
			duration := 0
			if item.TrackTimeMS > 0 {
				duration = int((item.TrackTimeMS + 500) / 1000)
			}
			song := streamSong{
				ID: id, Name: item.TrackName,
				Artist: item.ArtistName, Album: item.CollectionName, Duration: duration,
			}
			songs = append(songs, song)
			if _, exists := byID[id]; !exists {
				byID[id] = appleMusicCandidate{song: song, url: item.TrackViewURL, artwork: item.ArtworkURL}
			}
		}
		ranked := rankStreamCandidates(plan, "applemusic", songs)
		out := make([]appleMusicCandidate, 0, len(ranked))
		for _, song := range ranked {
			if candidate, ok := byID[song.ID]; ok {
				out = append(out, candidate)
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return nil, lastErr
}

// tryGamdlStream is the built-in Apple Music step. handled is false when the
// source is not configured, so callers keep the historical engine path.
func (a *App) tryGamdlStream(ctx context.Context, plan SearchPlan) (path, note, class string, handled bool) {
	if !a.appleMusicGamdlReady() {
		return "", "", downloadpolicy.ClassNoResult, false
	}
	settings, err := a.loadAppleMusicSettings()
	if err != nil {
		return "", "applemusic 设置读取失败", downloadpolicy.ClassNetwork, true
	}
	codecPriority := a.appleMusicCodecPriority()
	if strings.TrimSpace(os.Getenv("MUSICOPS_GAMDL_CODEC_PRIORITY")) == "" {
		codecPriority = settings.CodecPriority
	}
	wrapper := a.observeAppleMusicWrapper(ctx)
	wrapperURL, wrapperAccountURL, wrapperNote := "", "", ""
	wrapperV2Auth := false
	if wrapper.Configured {
		wrapperReady := wrapper.Healthy && wrapper.ALACReady && (!wrapper.AccountConfigured || wrapper.LoggedIn)
		if wrapperReady {
			wrapperURL = a.appleMusicWrapperURL()
			wrapperAccountURL = a.appleMusicWrapperAccountURL()
			wrapperV2Auth = wrapper.Protocol == gamdl.WrapperProtocolV2
		} else {
			wrapperNote = "wrapper 不可用或账号未就绪，已降级直连 gamdl"
		}
	}
	bin := a.appleMusicGamdlBin()
	cookiePath, secrets, cleanup := "", []string(nil), func() {}
	if !wrapperV2Auth {
		var err error
		cookiePath, secrets, cleanup, err = a.appleMusicGamdlCookieFile()
		if err != nil {
			if errors.Is(err, gamdl.ErrAuthExpired) {
				a.recordAppleMusicCookieInvalid(gamdl.CodeCookieExpired, "Cookie 缺少 media-user-token 或已失效")
				return "", "applemusic 登录态失效：" + err.Error(), downloadpolicy.ClassAuth, true
			}
			return "", "applemusic 未准备 Cookie：" + err.Error(), downloadpolicy.ClassAuth, true
		}
		defer cleanup()
	}

	candidates, searchErr := a.appleMusicSearchCandidates(ctx, plan)
	if searchErr != nil {
		return "", "applemusic 检索失败：" + searchErr.Error(), classifyAppleMusicError(searchErr), true
	}
	if len(candidates) == 0 {
		return "", "applemusic 未找到标题与艺人同时对得上的曲目", downloadpolicy.ClassNoResult, true
	}
	if len(candidates) > appleMusicMaxCandidates {
		candidates = candidates[:appleMusicMaxCandidates]
	}

	notes := make([]string, 0, len(candidates)+1)
	if wrapperNote != "" {
		notes = append(notes, wrapperNote)
	}
	bestClass := downloadpolicy.ClassNoResult
	if err := os.MkdirAll(a.workPath("incoming"), 0o700); err != nil {
		return "", "applemusic 暂存目录创建失败：" + err.Error(), downloadpolicy.ClassNetwork, true
	}
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return "", "applemusic 已取消", downloadpolicy.ClassNetwork, true
		}
		dir, mkErr := os.MkdirTemp(a.workPath("incoming"), "gamdl-")
		if mkErr != nil {
			return "", "applemusic 暂存目录创建失败：" + mkErr.Error(), downloadpolicy.ClassNetwork, true
		}
		cfg := gamdl.Config{
			Bin: bin, CookiePath: cookiePath, OutputDir: dir, TempDir: dir,
			CodecPriority: codecPriority, Storefront: a.appleMusicStorefront(),
			WrapperURL: wrapperURL, WrapperV2: wrapperV2Auth, WrapperAccountURL: wrapperAccountURL,
		}
		result, runErr := gamdl.Run(ctx, cfg, candidate.url, secrets)
		if runErr != nil && !errors.Is(runErr, gamdl.ErrAuthExpired) && isTransientGamdlBusyError(runErr) && ctx.Err() == nil {
			// wrapper 短暂回收/503 worker_busy 时退避 2 秒重试一次，避免无谓跌落四站/流媒体。
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
				_ = os.RemoveAll(dir)
				if retryDir, retryMkErr := os.MkdirTemp(a.workPath("incoming"), "gamdl-"); retryMkErr == nil {
					dir = retryDir
					cfg.OutputDir, cfg.TempDir = dir, dir
					result, runErr = gamdl.Run(ctx, cfg, candidate.url, secrets)
				}
			}
		}
		if runErr != nil {
			_ = os.RemoveAll(dir)
			if errors.Is(runErr, gamdl.ErrAuthExpired) {
				a.recordAppleMusicCookieInvalid(gamdl.CodeCookieExpired, "gamdl 返回登录失效")
				return "", "applemusic 登录态失效：" + runErr.Error(), downloadpolicy.ClassAuth, true
			}
			if classifyAppleMusicError(runErr) == downloadpolicy.ClassRateLimited {
				return "", "applemusic 触发限流：" + runErr.Error(), downloadpolicy.ClassRateLimited, true
			}
			bestClass = preferStreamFailure(bestClass, downloadpolicy.ClassNetwork)
			notes = append(notes, fmt.Sprintf("候选 %s 下载失败（%s）", candidate.song.ID, runErr.Error()))
			continue
		}
		staged, stageErr := a.stageGamdlAudio(ctx, plan, candidate, result.Files, dir)
		_ = os.RemoveAll(dir)
		if stageErr != nil {
			if errors.Is(stageErr, errGamdlNotLossless) || errors.Is(stageErr, errGamdlUpgradeNotAdmitted) {
				bestClass = preferStreamFailure(bestClass, downloadpolicy.ClassNoResult)
			} else {
				bestClass = preferStreamFailure(bestClass, downloadpolicy.ClassNetwork)
			}
			notes = append(notes, fmt.Sprintf("候选 %s 未通过无损校验（%s）", candidate.song.ID, stageErr.Error()))
			continue
		}
		a.recordAppleMusicCookieValid()
		rank := stagedAudioQualityRank(staged)
		quality := "无损"
		if rank.qualityTier() >= qualityTierHiRes {
			quality = "Hi-Res 无损"
		}
		wrapperSuffix := ""
		if wrapperURL != "" {
			wrapperSuffix = "，经 wrapper"
		}
		return staged, fmt.Sprintf("applemusic gamdl 已取得%s FLAC（%d-bit / %.1f kHz，候选 %s%s）",
			quality, rank.BitDepth, float64(rank.SampleRate)/1000, candidate.song.ID, wrapperSuffix), downloadpolicy.ClassDownload, true
	}
	return "", "applemusic 未能取得可入库无损音频：" + strings.Join(notes, "；"), bestClass, true
}

var (
	errGamdlNotLossless        = errors.New("不是 ALAC 无损")
	errGamdlUpgradeNotAdmitted = errors.New("音质不高于本地文件，升级条件不满足")
)

// stageGamdlAudio converts an ALAC m4a to FLAC when needed, validates it and
// stages it in incoming/ with the MusicOps source tag.
func (a *App) stageGamdlAudio(ctx context.Context, plan SearchPlan, candidate appleMusicCandidate, files []string, workDir string) (string, error) {
	if len(files) == 0 {
		return "", errors.New("gamdl 没有产出音频")
	}
	input := files[0]
	ext := strings.ToLower(filepath.Ext(input))
	if ext != ".flac" {
		codec, probeErr := gamdlProbeAudioCodec(ctx, input)
		if probeErr != nil || !strings.EqualFold(codec, "alac") {
			return "", fmt.Errorf("%w（%s）", errGamdlNotLossless, firstNonEmpty(codec, "未知编码"))
		}
		converted, convErr := transcodeGamdlToFLAC(ctx, input, workDir)
		if convErr != nil {
			return "", convErr
		}
		input = converted
	}
	info, err := os.Stat(input)
	if err != nil {
		return "", err
	}
	limit := a.incomingLimitOverride
	if limit <= 0 {
		limit = 256 << 20
	}
	if info.Size() <= 0 || info.Size() > limit {
		return "", errors.New("音频大小不在允许范围")
	}
	body, err := os.ReadFile(input)
	if err != nil {
		return "", err
	}
	if err := validStreamAudioContext(ctx, body, "", "", plan.ExpectedDuration); err != nil {
		return "", err
	}
	tags, err := flactags.ReadBytes(body)
	if err != nil || tags.StreamInfo.SampleRate == 0 || tags.StreamInfo.TotalSamples == 0 {
		return "", errors.New("FLAC 没有可用时长")
	}
	rank := candidateQualityRank{Lossless: 1, BitDepth: int(tags.StreamInfo.BitsPerSample), SampleRate: int(tags.StreamInfo.SampleRate)}
	if rank.BitDepth >= 24 || rank.SampleRate > 44100 {
		rank.HiRes = 1
	}
	if !a.gamdlUpgradeAdmits(plan, rank) {
		return "", errGamdlUpgradeNotAdmitted
	}

	name := fmt.Sprintf("stream-%s-%x-applemusic.flac",
		safeStreamID(plan.RootJobID),
		streamStagingDigest(body, plan.RootJobID, "applemusic", candidate.song.ID, candidate.song.Name, candidate.song.Artist, candidate.song.Album),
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
	raw := mergedRawWithMusicOpsSource(path, "MusicOps source=applemusic codec=alac")
	artists := normalizedArtistValues([]string{candidate.song.Artist})
	albumArtist := primaryAlbumArtistValue(candidate.song.Artist)
	if albumArtist == "" && len(artists) > 0 {
		albumArtist = artists[0]
	}
	albumArtist = sanitizeNonCompilationAlbumArtist(raw, albumArtist, candidate.song.Artist, plan.ExpectedArtist)
	syncArtistTagAliases(raw, artists, albumArtist)
	title := strings.TrimSpace(candidate.song.Name)
	if title == "" {
		title = stripLeadingTrackNumberFromTitle(strings.TrimSpace(firstNonEmpty(plan.PlaylistTrack, plan.ExpectedTitle)))
	}
	if err := flactags.Write(path, flactags.Tags{
		Title: title, Album: candidate.song.Album, AlbumArtist: albumArtist, Raw: raw,
	}); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// gamdlUpgradeAdmits applies the library-upgrade rule to a downloaded
// candidate: lossy files may be replaced by any lossless file, while a
// lossless file is replaced only when it is below Hi-Res, the 16-bit Hi-Res
// upgrade switch is on and the candidate is strictly better.
func (a *App) gamdlUpgradeAdmits(plan SearchPlan, rank candidateQualityRank) bool {
	if plan.Scene != "upgrade" || len(plan.LibraryTracks) == 0 {
		return true
	}
	hiRes := plan.UpgradeHiRes == nil || *plan.UpgradeHiRes
	for _, local := range plan.LibraryTracks {
		localRank := localWorkflowQualityRank(local)
		if isLossyUpgradeSource(local.Codec) {
			if compareCandidateSoundQuality(rank, localRank) > 0 {
				return true
			}
			continue
		}
		if hiRes && localTrackNeedsHiResUpgrade(local) && rank.qualityTier() == qualityTierHiRes &&
			compareCandidateSoundQuality(rank, localRank) > 0 {
			return true
		}
	}
	return false
}

func isTransientGamdlBusyError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "worker_busy") || strings.Contains(lower, "503") || strings.Contains(lower, "temporarily unavailable")
}

func gamdlProbeAudioCodec(ctx context.Context, path string) (string, error) {
	probe, err := gamdlFFprobePath()
	if err != nil {
		return "", err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	output, err := hideChildWindow(exec.CommandContext(probeCtx, probe, "-v", "error",
		"-select_streams", "a:0", "-show_entries", "stream=codec_name", "-of", "default=nw=1:nk=1", path)).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

func gamdlFFprobePath() (string, error) {
	if ffmpeg, err := resolveStreamFFmpegPath(); err == nil && ffmpeg != "" {
		candidate := filepath.Join(filepath.Dir(ffmpeg), "ffprobe")
		if filepath.Separator == '\\' {
			candidate += ".exe"
		}
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	for _, name := range []string{"ffprobe", "ffprobe.exe"} {
		if resolved, err := exec.LookPath(name); err == nil {
			return resolved, nil
		}
	}
	return "", errors.New("找不到 ffprobe，无法验证 ALAC 无损")
}

func transcodeGamdlToFLAC(ctx context.Context, input, workDir string) (string, error) {
	ffmpeg, err := resolveStreamFFmpegPath()
	if err != nil || ffmpeg == "" {
		return "", errors.New("没有可用的 ffmpeg")
	}
	out := filepath.Join(workDir, "gamdl-converted.flac")
	transcodeCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	args := []string{
		"-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-i", input, "-map", "0:a:0", "-c:a", "flac", "-compression_level", "8",
		"-f", "flac", "-fs", strconv.FormatInt(audiorelease.MaxStagedAudioBytes, 10), out,
	}
	output, err := hideChildWindow(exec.CommandContext(transcodeCtx, ffmpeg, args...)).CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(output))
		if len(message) > 300 {
			message = message[:300]
		}
		return "", fmt.Errorf("ALAC 转 FLAC 失败：%s", firstNonEmpty(message, err.Error()))
	}
	return out, nil
}
