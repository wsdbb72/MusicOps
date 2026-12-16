package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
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

func qobuzSearchQueries(plan SearchPlan) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 3)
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
	primaryArtist := strings.TrimSpace(strings.SplitN(strings.TrimSpace(plan.ExpectedArtist), " / ", 2)[0])
	if primaryArtist != "" && trackTitle != "" {
		add(primaryArtist + " " + trackTitle)
	}
	add(plan.Query)
	if trackTitle != "" && trackTitle != plan.Query {
		add(trackTitle)
	}
	return out
}

// qobuzTrackArtistIdentity 合并曲目艺人与专辑艺人参与匹配：Qobuz 常以本名登记
// performer（如 Tim Bergling），而专辑艺人使用广为人知的艺名（Avicii）。
// 任一侧命中用户给定的艺人即可，展示与文件名仍使用曲目自身的艺人字段。
func qobuzTrackArtistIdentity(tr qobuz.Track) string {
	artist := strings.TrimSpace(tr.Artist)
	albumArtist := strings.TrimSpace(tr.AlbumArtist)
	if albumArtist == "" || strings.EqualFold(albumArtist, artist) {
		return artist
	}
	if artist == "" {
		return albumArtist
	}
	return artist + " / " + albumArtist
}

func rankQobuzTracks(plan SearchPlan, tracks []qobuz.Track) []qobuz.Track {
	type scored struct {
		track qobuz.Track
		score int64
		order int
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
			Artist:   qobuzTrackArtistIdentity(tr),
			Album:    tr.Album,
			Duration: tr.Duration,
		}
		score, ok := streamCandidateScore(plan, card)
		if !ok {
			continue
		}
		// Prefer Hi-Res 24-bit tracks among equally matched candidates.
		if tr.HiresStreamable || tr.MaxBitDepth >= 24 {
			score -= 5_000
		}
		matches = append(matches, scored{track: tr, score: score, order: i})
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score < matches[j].score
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
	codec := strings.ToLower(strings.TrimSpace(local.Codec))
	if codec == "" {
		codec = strings.ToLower(strings.TrimPrefix(filepath.Ext(local.Path), "."))
	}
	if codec != "flac" {
		// Any lossless FLAC from Qobuz upgrades a lossy local file (mp3/m4a/etc.).
		return true
	}
	// If the local file is already FLAC, upgrade only when it was transcoded
	// from a lossy source (marked in COMMENT) or when Qobuz delivers strictly
	// higher bit depth (e.g. 24-bit Hi-Res over a 16-bit local FLAC).
	if local.Path != "" && localFLACMarkedLossy(local.Path) {
		return true
	}
	localBits := 0
	if local.Path != "" {
		if tags, err := readFLACTagsPrefix(local.Path); err == nil && tags != nil {
			localBits = int(tags.StreamInfo.BitsPerSample)
		}
	}
	if localBits > 0 {
		return fileRes.BitDepth > localBits
	}
	return fileRes.BitDepth >= 24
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

func (a *App) qobuzUpgradeAdmitsWithSettings(plan SearchPlan, fileRes qobuz.FileURLResult) bool {
	if !qobuzUpgradeAdmits(plan, fileRes) {
		return false
	}
	if plan.Scene != "upgrade" || len(plan.LibraryTracks) == 0 {
		return true
	}
	settings, settingsErr := a.loadLibraryAutomationSettings()
	hiResEnabled := settingsErr != nil || settings.upgradeHiResEnabled()
	for _, local := range plan.LibraryTracks {
		codec := strings.ToLower(strings.TrimSpace(local.Codec))
		if codec == "" {
			codec = strings.ToLower(strings.TrimPrefix(filepath.Ext(local.Path), "."))
		}
		if codec != "flac" || localFLACMarkedLossy(local.Path) {
			continue
		}
		if !hiResEnabled {
			// User configured "lossy/fake-lossless only": skip 16-bit -> 24-bit upgrade.
			return false
		}
	}
	return true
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
	maxFormat := qobuz.NormalizeMaxFormatID(creds.MaxFormatID)
	notes := make([]string, 0, len(ranked))
	bestClass := downloadpolicy.ClassNoResult
	for _, track := range ranked {
		if ctx.Err() != nil {
			return "", "qobuz 已取消", downloadpolicy.ClassNetwork, true
		}
		fileRes, err := client.GetBestLosslessFileURL(ctx, token, track.ID, maxFormat)
		if err != nil {
			c := classifyQobuzError(err)
			bestClass = preferStreamFailure(bestClass, c)
			notes = append(notes, fmt.Sprintf("候选 %s 无可用无损流（%s）", track.ID, err.Error()))
			if streamFailureStopsCandidateWalk(c) {
				return "", "qobuz 暂时不可用：" + strings.Join(notes, "；"), c, true
			}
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
			c := classifyQobuzError(err)
			bestClass = preferStreamFailure(bestClass, c)
			notes = append(notes, fmt.Sprintf("候选 %s 下载失败（%s）", track.ID, err.Error()))
			if streamFailureStopsCandidateWalk(c) {
				return "", "qobuz 下载受阻：" + strings.Join(notes, "；"), c, true
			}
			continue
		}
		expectedSeconds := plan.ExpectedDuration
		if expectedSeconds <= 0 {
			expectedSeconds = track.Duration
		}
		if err := validStreamAudio(body, "", "", expectedSeconds); err != nil {
			notes = append(notes, fmt.Sprintf("候选 %s 未通过音频校验", track.ID))
			continue
		}
		stagedPath, stageErr := a.stageQobuzAudio(ctx, plan, track, fileRes, body)
		if stageErr != nil {
			return "", "qobuz 音频校验通过但暂存失败：" + stageErr.Error(), downloadpolicy.ClassNetwork, true
		}
		note := fmt.Sprintf("qobuz 最高优先级无损 FLAC 已校验并暂存（%d-bit / %.1f kHz，候选 %s）", fileRes.BitDepth, fileRes.SamplingRate, track.ID)
		return stagedPath, note, downloadpolicy.ClassDownload, true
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
	release, cacheErr := a.reserveAudioCache(dir, 2*int64(len(body))+65536)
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
