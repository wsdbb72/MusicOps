package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/scheduler"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

// Streaming fallback for fallback-stage process jobs.
//
// 0.4.31 reached TIDAL, Apple Music, QQ Music and NetEase through external
// go-music-dl and musicdl processes. Those programs are not part of this
// core. A missing engine stays "未接入" and is never reported as a download.
//
// The walk follows downloadpolicy order (tidal, qobuz, applemusic, qqmusic,
// netease, playlist). The four platform sources have no credentials or
// engine in this core, so each attempt is honestly recorded as no_result
// with the reason in the job message, never as a download. The playlist
// step imports track metadata from a user-placed M3U file, following the
// Python playlist_files contract: EXTINF rows only, the URI line is
// metadata-only and is never opened or fetched. Nothing here downloads
// audio from a streaming service.

// playlistTrack is one M3U entry: artist and title from EXTINF, nothing
// else. The URI line is discarded, exactly like the Python importer.
type playlistTrack struct {
	Artist         string `json:"artist"`
	Title          string `json:"title"`
	Album          string `json:"album,omitempty"`
	AlbumID        string `json:"album_id,omitempty"`
	Year           string `json:"year,omitempty"`
	Duration       string `json:"duration"`
	NeteaseSongID  int64  `json:"netease_song_id,omitempty"`
	NeteaseAlbumID int64  `json:"netease_album_id,omitempty"`
}

const maxPlaylistTracks = 50000

var extinfPattern = regexp.MustCompile(`^#EXTINF:([+-]?[\d.]+)(?:\s+[^,]*)?,(.*)$`)

// parseM3U parses an M3U/M3U8 playlist the way Python's _m3u_rows does:
// only entries with an EXTINF line count, the URI line is metadata-only,
// a dangling EXTINF or a bare URI without EXTINF is an error.
func parseM3U(data []byte) ([]playlistTrack, string, error) {
	var rows []playlistTrack
	var name string
	var album string
	var explicitArtist, explicitTitle string
	var hasExplicitArtist, hasExplicitTitle bool
	var neteaseSong, neteaseAlbum int64
	var pending *playlistTrack
	for _, raw := range strings.Split(string(data), "\n") {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		if strings.HasPrefix(value, "#PLAYLIST:") {
			name = strings.TrimSpace(strings.TrimPrefix(value, "#PLAYLIST:"))
			continue
		}
		if strings.HasPrefix(value, "#MUSICOPS-ALBUM:") {
			album = strings.TrimSpace(strings.TrimPrefix(value, "#MUSICOPS-ALBUM:"))
			continue
		}
		if strings.HasPrefix(value, "#MUSICOPS-ARTIST:") {
			explicitArtist = strings.TrimSpace(strings.TrimPrefix(value, "#MUSICOPS-ARTIST:"))
			hasExplicitArtist = true
			continue
		}
		if strings.HasPrefix(value, "#MUSICOPS-TITLE:") {
			explicitTitle = strings.TrimSpace(strings.TrimPrefix(value, "#MUSICOPS-TITLE:"))
			hasExplicitTitle = true
			continue
		}
		if strings.HasPrefix(value, "#MUSICOPS-NETEASE:") {
			song, albumID, ok := strings.Cut(strings.TrimPrefix(value, "#MUSICOPS-NETEASE:"), ":")
			if ok {
				neteaseSong, _ = strconv.ParseInt(song, 10, 64)
				neteaseAlbum, _ = strconv.ParseInt(albumID, 10, 64)
			}
			continue
		}
		if strings.HasPrefix(value, "#EXTINF:") {
			if pending != nil {
				return nil, "", errors.New("M3U 的 EXTINF 缺少对应条目行")
			}
			match := extinfPattern.FindStringSubmatch(value)
			if match == nil {
				return nil, "", errors.New("M3U EXTINF 格式无效")
			}
			description := match[2]
			parts := strings.SplitN(description, " - ", 2)
			track := playlistTrack{Duration: match[1], Title: parts[len(parts)-1]}
			if len(parts) == 2 {
				track.Artist = parts[0]
			}
			if hasExplicitArtist {
				track.Artist = explicitArtist
			}
			if hasExplicitTitle {
				track.Title = explicitTitle
			}
			track.Album = album
			if neteaseSong > 0 {
				track.NeteaseSongID = neteaseSong
				if neteaseAlbum > 0 {
					track.NeteaseAlbumID = neteaseAlbum
				}
			}
			neteaseSong, neteaseAlbum = 0, 0
			album = ""
			explicitArtist, explicitTitle = "", ""
			hasExplicitArtist, hasExplicitTitle = false, false
			pending = &track
			continue
		}
		if strings.HasPrefix(value, "#") {
			continue
		}
		if pending == nil {
			return nil, "", errors.New("M3U 仅支持带 EXTINF 歌名元数据的条目，不从音源路径猜歌名")
		}
		rows = append(rows, *pending)
		pending = nil
		if len(rows) > maxPlaylistTracks {
			return nil, "", errors.New("单个文件最多导入 50000 首")
		}
	}
	if pending != nil {
		return nil, "", errors.New("M3U 的最后一项缺少条目行")
	}
	return rows, name, nil
}

// streamSourceStatus is one source's wiring state for the settings view.
// Configured means an engine for it exists in this core; the four platform
// sources have none, so they report why instead of pretending to work.
type streamSourceStatus struct {
	Name       string `json:"name"`
	Tier       int    `json:"tier"`
	Quality    string `json:"quality"`
	Enabled    bool   `json:"enabled"`
	Configured bool   `json:"configured"`
	Reason     string `json:"reason"`
}

// streamingSourceStatus reports every default source's wiring state, in
// the saved fallback order. Configured means an engine for it exists in
// this core; the four platform sources have none, so they report why
// instead of pretending to work.
func (a *App) streamingSourceStatus() []streamSourceStatus {
	ordered, err := downloadpolicy.OrderedSources(a.streamingOrder())
	if err != nil {
		ordered = downloadpolicy.DefaultSources()
	}
	out := make([]streamSourceStatus, 0, len(ordered))
	for _, source := range ordered {
		status := streamSourceStatus{Name: source.Name, Tier: source.Tier, Quality: source.Quality, Enabled: source.Enabled}
		switch source.Name {
		case "playlist":
			status.Configured = true
			status.Reason = "歌单文件导入已接入（仅元数据，不下载音频）"
		case "qobuz":
			if a.qobuzEnabledAndSaved() {
				status.Enabled = true
				status.Configured = true
				status.Reason = "最高优先级直连下载（优先于四站与流媒体回退），仅取无损/Hi-Res FLAC"
			} else if a.qobuzSaved() {
				status.Configured = true
				status.Reason = "已保存 Qobuz 凭据，当前未启用"
			} else {
				status.Reason = "未配置 Qobuz 凭据（配置后将自动成为最高优先级来源）"
			}
		case "deezer":
			status.Reason = "未启用"
		case "netease":
			// The netease source is built in: no engine, but it needs an
			// account cookie before it can resolve a lossless URL.
			if a.neteaseSaved() {
				status.Configured = true
				status.Reason = "内置网易云：已保存账号 Cookie，只取无损 FLAC"
			} else {
				status.Reason = "内置网易云需要账号 Cookie（尚未保存）"
			}
		case "applemusic":
			if a.appleMusicGamdlReady() {
				status.Enabled = true
				status.Configured = true
				status.Reason = "gamdl 已接入：优先 ALAC 无损/Hi-Res，输出 FLAC 并统一刮削入库"
				break
			}
			if settings, err := a.loadDownloadSettings(); err == nil {
				if _, ok := allowedEngineURL(settings.EngineURL); ok {
					status.Configured = true
					status.Reason = "已配置本机流媒体引擎。音频须通过校验才算下载。"
					break
				}
			}
			if streamingEngineOverride() != "" {
				status.Configured = true
				status.Reason = "已配置外部流媒体引擎。音频须通过校验才算下载。"
				break
			}
			if _, bundled := a.engineBinary(engineStreaming); bundled {
				status.Configured = true
				status.Reason = "安装包内置 go-music-dl；轮到该源时自动启动。"
				break
			}
			if a.appleMusicCookieSource() != "" && a.appleMusicGamdlBin() != "" {
				status.Configured = true
				status.Reason = "已配置 gamdl 与 Cookie，当前未启用"
			} else if a.appleMusicGamdlBin() == "" {
				status.Reason = "未找到 gamdl（设置 MUSICOPS_GAMDL_BIN 或安装到 PATH 后自动启用）"
			} else {
				status.Reason = "未保存 Apple Music Cookie（保存后自动启用 gamdl 高音质下载）"
			}
		case "tidal", "qqmusic", "migu", "qianqian", "joox":
			if settings, err := a.loadDownloadSettings(); err == nil {
				if _, ok := allowedEngineURL(settings.EngineURL); ok {
					status.Configured = true
					status.Reason = "已配置本机流媒体引擎。音频须通过校验才算下载。"
					break
				}
			}
			if streamingEngineOverride() != "" {
				status.Configured = true
				status.Reason = "已配置外部流媒体引擎。音频须通过校验才算下载。"
				break
			}
			if _, bundled := a.engineBinary(engineStreaming); bundled {
				status.Configured = true
				status.Reason = "安装包内置 go-music-dl；轮到该源时自动启动。"
				break
			}
			status.Reason = "无凭证与引擎，未接入"
		default:
			status.Reason = "无凭证与引擎，未接入"
		}
		out = append(out, status)
	}
	return out
}

// playlistFile finds the user-placed playlist file for a root job, if any.
// The file lives under incoming/ and is named after the root job so one
// playlist cannot leak into another job.
func (a *App) playlistFile(rootJobID string) (string, bool) {
	// New jobs write the manifest to the configured staging directory. Keep
	// the state directory as a compatibility fallback for jobs created before
	// a dedicated work directory was configured.
	roots := []string{a.workDir()}
	if a.Dir != roots[0] {
		roots = append(roots, a.Dir)
	}
	for _, root := range roots {
		for _, suffix := range []string{".m3u", ".m3u8"} {
			candidate, err := resolveInDir(root, filepath.Join("incoming", "playlist-"+rootJobID+suffix))
			if err != nil {
				continue
			}
			if _, err := os.Stat(candidate); err == nil {
				return candidate, true
			}
		}
	}
	return "", false
}

// acquireFallback runs the streaming walk for a fallback-stage process job.
// It replaces the old "尚未接入" punt: the walk really runs, each source's
// outcome is recorded, and the job ends in needs_review with the walk as
// evidence instead of an empty placeholder message.
// Batch IDs come from the saved playlist slug. A NetEase-origin playlist
// always falls back to NetEase: its durable song/album ids, per-track artist
// and cover belong to that platform. Other providers are attempted only by
// the four-site acquisition stage, before fallback.
func isNeteasePlaylistFallback(batchID string, plan SearchPlan) bool {
	return isNeteasePlaylistBatch(batchID) || strings.HasPrefix(batchID, "trk-netease-") ||
		plan.NeteaseOnly || plan.NeteaseTrackOnly || plan.NeteaseSongID > 0 || plan.NeteaseAlbumID > 0
}

func isNeteasePlaylistBatch(batchID string) bool {
	return strings.HasPrefix(batchID, "pl-netease-") || strings.HasPrefix(batchID, "sub-netease-")
}

// neteasePlaylistTitle recovers the source row title for jobs created before
// the durable PlaylistTrack field was added. The playlist identity payload is
// secret-free catalogue data written at enqueue time.
func neteasePlaylistTitle(plan SearchPlan) string {
	if title := strings.TrimSpace(plan.PlaylistTrack); title != "" {
		return title
	}
	var identity struct {
		Title string `json:"title"`
	}
	if json.Unmarshal([]byte(plan.Identity.Payload), &identity) == nil {
		return strings.TrimSpace(identity.Title)
	}
	return ""
}

func playlistFallbackSteps(order []string, neteaseFirst, exclusiveNetease bool) ([]downloadpolicy.Step, error) {
	steps, err := downloadpolicy.PlanOrdered(downloadpolicy.DefaultSources(), order, downloadpolicy.Track{SourceKnown: exclusiveNetease})
	if err != nil {
		return nil, err
	}
	neteaseIndex := -1
	for i, step := range steps {
		if step.Name == "netease" {
			neteaseIndex = i
			break
		}
	}
	if neteaseIndex < 0 {
		return nil, errors.New("网易云回退源未启用")
	}
	neteaseStep := steps[neteaseIndex]
	if exclusiveNetease {
		return []downloadpolicy.Step{neteaseStep}, nil
	}
	if neteaseFirst && neteaseIndex > 0 {
		steps = append([]downloadpolicy.Step{neteaseStep}, append(steps[:neteaseIndex], steps[neteaseIndex+1:]...)...)
	}
	return steps, nil
}

func neteaseFallbackRouting(batchID string, plan SearchPlan) (albumPath, exclusive bool) {
	albumPath = isNeteasePlaylistFallback(batchID, plan)
	return albumPath, albumPath && plan.NeteaseOnly
}

// Single local tracks often belong to partial albums. The ordinary streaming
// fallback searches only plan.PlaylistTrack, so it can only retry that already
// present track; it cannot discover the album's missing tracks. Let the next
// tracker pass expand the release instead of replacing the local file in a
// guaranteed library_conflict loop. NetEase playlist albums keep their
// dedicated album-level path and are excluded here.
func singleTrackAlbumStreamingCannotComplete(plan SearchPlan, neteaseAlbum bool) bool {
	return !neteaseAlbum && plan.Scene == "expand" && len(plan.LibraryTracks) > 0
}

// stagedAudioQualityRank 读取已暂存 FLAC 的真实位深/采样率与 MusicOps 来源标记。
// COMMENT 中带 -lossy 的来源（网易云/引擎有损转码）即使容器是 FLAC 也按有损处理。
func stagedAudioQualityRank(path string) candidateQualityRank {
	rank := candidateQualityRank{}
	if strings.TrimSpace(path) == "" {
		return rank
	}
	tags, err := readFLACTagsPrefix(path)
	if err != nil || tags == nil {
		return rank
	}
	rank.Lossless = 1
	rank.BitDepth = int(tags.StreamInfo.BitsPerSample)
	rank.SampleRate = int(tags.StreamInfo.SampleRate)
	if rank.BitDepth == 0 {
		rank.BitDepth = 16
	}
	if rank.SampleRate == 0 {
		rank.SampleRate = 44100
	}
	if isLossyFLACProvenance(firstTagValue(tags.Raw, "COMMENT")) || localFLACMarkedLossy(path) {
		return candidateQualityRank{LossySource: 1}
	}
	if rank.BitDepth >= 24 || rank.SampleRate > 44100 {
		rank.HiRes = 1
	}
	return rank
}

// streamSourceHiResCapable 标记后续仍有能力提供 Hi-Res/无损音源的来源。
// 只有这些来源值得在已取得有损/普通无损候选后继续探测。
func streamSourceHiResCapable(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "tidal", "qobuz", "applemusic", "deezer", "qqmusic", "netease":
		return true
	default:
		return false
	}
}

// streamStepCanProbeHiRes 在当前环境里判断某个来源是否真的可以继续探测。
func (a *App) streamStepCanProbeHiRes(name string) bool {
	if !streamSourceHiResCapable(name) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "qobuz":
		// Qobuz 原生直连在检索阶段最高优先级执行，回退循环里没有该引擎步骤。
		return false
	case "applemusic":
		// gamdl 直接请求 ALAC，值得在已有普通无损后继续探测 Hi-Res。
		if a != nil && a.appleMusicGamdlReady() {
			return true
		}
	case "netease":
		if a != nil && a.neteaseCookie() != "" {
			return true
		}
		if a == nil {
			return streamingEngineOverride() != ""
		}
	}
	if streamingEngineOverride() != "" {
		return true
	}
	if a == nil {
		return false
	}
	_, ok := a.engineBinary(engineStreaming)
	return ok
}

func (a *App) laterStreamStepMayOfferHiRes(steps []downloadpolicy.Step, from int) bool {
	return a.laterStreamStepMayOfferHiResAllowed(steps, from, a.streamStepCanProbeHiRes)
}

// laterStreamStepMayOfferHiResAllowed 在允许的 Hi-Res 探测来源范围内检查后续步骤。
// 网易云歌单回退在已取得网易云候选后不再越界探测其他平台，避免破坏来源约束。
func (a *App) laterStreamStepMayOfferHiResAllowed(steps []downloadpolicy.Step, from int, allowed func(string) bool) bool {
	for index := from; index < len(steps); index++ {
		if allowed(steps[index].Name) {
			return true
		}
	}
	return false
}

// streamCandidateImproves 只接受严格更高的音质，不因后续探测丢弃已取得的有效无损回退。
func streamCandidateImproves(current, next candidateQualityRank) bool {
	return compareCandidateSoundQuality(next, current) > 0
}

// discardSupersededStreamStaging 仅删除本应用 incoming 目录下被更高质量候选替换的暂存文件。
func (a *App) discardSupersededStreamStaging(path string) {
	if a == nil || strings.TrimSpace(path) == "" {
		return
	}
	incoming, err := resolveInDir(a.workDir(), "incoming")
	if err != nil {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return
	}
	if resolvedDir, dirErr := filepath.EvalSymlinks(filepath.Dir(abs)); dirErr == nil {
		abs = filepath.Join(resolvedDir, filepath.Base(abs))
	}
	rel, err := filepath.Rel(incoming, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	_ = os.Remove(abs)
}

func (a *App) acquireFallback(ctx context.Context, execution *scheduler.Execution, held taskrepo.Token, job workflow.Job, plan SearchPlan) (scheduler.Outcome, error) {
	checkCancel := func(phase, note string) error {
		if execution != nil {
			return execution.Checkpoint(ctx, phase, 0, note)
		}
		return ctx.Err()
	}
	if err := checkCancel("streaming_fallback", "准备流媒体回退"); err != nil {
		a.discardSupersededStreamStaging(plan.QobuzStagedPath)
		a.discardSupersededStreamStaging(plan.GamdlStagedPath)
		return scheduler.Outcome{}, err
	}
	if staged := strings.TrimSpace(plan.QobuzStagedPath); staged != "" {
		if info, statErr := os.Stat(staged); statErr == nil && info.Mode().IsRegular() && info.Size() > 0 {
			if strings.TrimSpace(plan.PlaylistTrack) == "" {
				plan.PlaylistTrack = strings.TrimSpace(plan.ExpectedTitle)
			}
			if err := checkCancel("streaming_publish", "准备入库暂存流媒体"); err != nil {
				a.discardSupersededStreamStaging(staged)
				return scheduler.Outcome{}, err
			}
			return a.publishPlaylistStream(ctx, held, job, plan, staged)
		}
	}
	if staged := strings.TrimSpace(plan.GamdlStagedPath); staged != "" {
		if info, statErr := os.Stat(staged); statErr == nil && info.Mode().IsRegular() && info.Size() > 0 {
			if strings.TrimSpace(plan.PlaylistTrack) == "" {
				plan.PlaylistTrack = strings.TrimSpace(plan.ExpectedTitle)
			}
			if err := checkCancel("streaming_publish", "准备入库暂存流媒体"); err != nil {
				a.discardSupersededStreamStaging(staged)
				return scheduler.Outcome{}, err
			}
			return a.publishPlaylistStream(ctx, held, job, plan, staged)
		}
	}
	neteaseAlbum, exclusiveNetease := neteaseFallbackRouting(job.BatchID, plan)
	if singleTrackAlbumStreamingCannotComplete(plan, neteaseAlbum) {
		message := "四站没有取得可发布的完整发行；单曲流媒体回退不能补全专辑，未替换本地曲目。已自动结束，下一轮库维护会重新尝试整专检索。"
		payload, err := json.Marshal(map[string]any{
			"source": "streaming", "class": "album_completion_requires_tracks",
			"library_tracks": len(plan.LibraryTracks), "message": message,
		})
		if err != nil {
			return scheduler.Outcome{}, err
		}
		complete := workflow.Complete{
			Edge: workflow.EdgeTerminal, NextStage: "skipped", TaskState: "completed", Message: message, NowNS: a.now().UnixNano(),
			Evidence: []workflow.EvidenceInput{{ID: evidenceID(held.ID, held.Fence, "streaming"), Kind: "api", Source: "streaming", SubjectID: job.RootID, Payload: payload}},
		}
		if _, err := a.flows.Complete(intentID("streaming", held.ID, held.Fence), held, complete); err != nil {
			return scheduler.Outcome{}, err
		}
		a.forget(job.RootID)
		return scheduler.Outcome{State: "completed", Message: message}, nil
	}
	steps, err := playlistFallbackSteps(a.streamingOrder(), neteaseAlbum, exclusiveNetease)
	if err != nil {
		return scheduler.Outcome{}, err
	}
	outcomes := make([]downloadpolicy.Outcome, 0, len(steps))
	notes := make([]string, 0, len(steps))
	var imported []playlistTrack
	var importedName string
	validated := ""
	validatedRank := candidateQualityRank{}
	handedOff := false
	defer func() {
		if !handedOff && validated != "" {
			a.discardSupersededStreamStaging(validated)
		}
	}()
	const maxHiResProbeSteps = 2
	hiResProbeBudget := maxHiResProbeSteps
	// 网易云歌单回退保持来源约束：一旦由网易云路径取得候选，Hi-Res 探测也
	// 只能在允许的来源范围内继续，绝不查询 tidal/applemusic 等其他平台。
	allowedHiResProbe := func(name string) bool {
		if neteaseAlbum && !strings.EqualFold(strings.TrimSpace(name), "netease") {
			return false
		}
		return a.streamStepCanProbeHiRes(name)
	}
	for index, step := range steps {
		if err := checkCancel("streaming_"+step.Name, "流媒体回退："+step.Name); err != nil {
			return scheduler.Outcome{}, err
		}
		// 已取得候选但还不是 Hi-Res 时：跳过不可能提升的来源（保持 outcomes 与
		// steps 严格对齐），只对后续仍可能提供 Hi-Res/无损的来源做有限次探测。
		if validated != "" && validatedRank.qualityTier() < qualityTierHiRes {
			if !allowedHiResProbe(step.Name) {
				outcomes = append(outcomes, downloadpolicy.Outcome{Source: step.Name, Class: downloadpolicy.ClassNoResult})
				continue
			}
			if hiResProbeBudget <= 0 {
				break
			}
			hiResProbeBudget--
		}
		stepValidated := ""
		switch step.Name {
		case "playlist":
			path, found := a.playlistFile(plan.RootJobID)
			if !found {
				outcomes = append(outcomes, downloadpolicy.Outcome{Source: "playlist", Class: downloadpolicy.ClassNoResult})
				notes = append(notes, "playlist 未找到歌单文件 incoming/playlist-"+plan.RootJobID+".m3u")
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil {
				outcomes = append(outcomes, downloadpolicy.Outcome{Source: "playlist", Class: downloadpolicy.ClassNoResult})
				notes = append(notes, "playlist 歌单文件无法读取")
				continue
			}
			rows, name, err := parseM3U(data)
			if err != nil {
				outcomes = append(outcomes, downloadpolicy.Outcome{Source: "playlist", Class: downloadpolicy.ClassNoResult})
				notes = append(notes, "playlist 歌单文件无法解析："+err.Error())
				continue
			}
			imported, importedName = rows, name
			outcomes = append(outcomes, downloadpolicy.Outcome{Source: "playlist", Class: downloadpolicy.ClassImport})
			notes = append(notes, fmt.Sprintf("playlist 已读取 %d 首歌单曲目", len(rows)))
		default:
			// A NetEase playlist carries durable song and album ids. Once the
			// configured providers ahead of NetEase have failed, use that
			// source-specific album path so missing tracks, artists and covers
			// remain tied to the original release. Explicit netease_only mode
			// reaches this branch immediately through playlistFallbackSteps.
			if step.Name == "netease" && neteaseAlbum && a.neteaseCookie() != "" {
				outcome, err := a.acquireNeteaseAlbum(ctx, execution, held, job, plan)
				if err != nil {
					var keepGoing *neteaseAlbumContinue
					if errors.As(err, &keepGoing) {
						outcomes = append(outcomes, downloadpolicy.Outcome{Source: step.Name, Class: keepGoing.class})
						notes = append(notes, keepGoing.message)
						continue
					}
					return scheduler.Outcome{}, err
				}
				if err := ctx.Err(); err != nil {
					return scheduler.Outcome{}, err
				}
				return outcome, nil
			}
			neteaseHandled := false
			// Without a built-in NetEase session, a configured engine may still
			// provide this source.
			if step.Name == "netease" {
				if path, note, class, handled := a.tryNeteaseStream(ctx, plan); handled {
					neteaseHandled = true
					outcomes = append(outcomes, downloadpolicy.Outcome{Source: step.Name, Class: class})
					notes = append(notes, note)
					if path != "" {
						stepValidated = path
					}
				}
			}
			if neteaseHandled {
				break
			}
			if step.Name == "qobuz" {
				if plan.QobuzTried && strings.TrimSpace(plan.QobuzStagedPath) == "" {
					outcomes = append(outcomes, downloadpolicy.Outcome{Source: step.Name, Class: firstNonEmpty(plan.QobuzClass, downloadpolicy.ClassNoResult)})
					notes = append(notes, firstNonEmpty(plan.QobuzNote, "qobuz 已在优先检索阶段尝试且未命中，跳过重复请求"))
					break
				}
				if path, note, class, handled := a.tryQobuzStream(ctx, plan); handled {
					outcomes = append(outcomes, downloadpolicy.Outcome{Source: step.Name, Class: class})
					notes = append(notes, note)
					if path != "" {
						stepValidated = path
					}
					break
				}
			}
			applemusicHandled := false
			if step.Name == "applemusic" {
				if plan.GamdlTried && strings.TrimSpace(plan.GamdlStagedPath) == "" {
					outcomes = append(outcomes, downloadpolicy.Outcome{Source: step.Name, Class: firstNonEmpty(plan.GamdlClass, downloadpolicy.ClassNoResult)})
					notes = append(notes, firstNonEmpty(plan.GamdlNote, "applemusic 已在优先检索阶段尝试且未命中，跳过重复请求"))
					break
				}
				if path, note, class, handled := a.tryGamdlStream(ctx, plan); handled {
					applemusicHandled = true
					outcomes = append(outcomes, downloadpolicy.Outcome{Source: step.Name, Class: class})
					notes = append(notes, note)
					if path != "" {
						stepValidated = path
					}
				}
			}
			if applemusicHandled {
				break
			}
			if exclusiveNetease {
				path, note, class := a.tryConfiguredStream(ctx, step.Name, plan)
				outcomes = append(outcomes, downloadpolicy.Outcome{Source: step.Name, Class: class})
				notes = append(notes, note)
				if path != "" {
					stepValidated = path
				}
				break
			}
			// Without a configured engine the note stays "未接入". A saved
			// file is a download only after the FLAC check inside
			// tryConfiguredStream.
			path, note, class := a.tryConfiguredStream(ctx, step.Name, plan)
			outcomes = append(outcomes, downloadpolicy.Outcome{Source: step.Name, Class: class})
			notes = append(notes, note)
			if path != "" {
				stepValidated = path
			}
		}
		if err := checkCancel("streaming_"+step.Name, "流媒体回退完成："+step.Name); err != nil {
			if stepValidated != "" && stepValidated != validated {
				a.discardSupersededStreamStaging(stepValidated)
			}
			return scheduler.Outcome{}, err
		}
		if stepValidated != "" {
			if validated == "" {
				validated, validatedRank = stepValidated, stagedAudioQualityRank(stepValidated)
			} else if stepValidated != validated {
				nextRank := stagedAudioQualityRank(stepValidated)
				if streamCandidateImproves(validatedRank, nextRank) {
					a.discardSupersededStreamStaging(validated)
					validated, validatedRank = stepValidated, nextRank
				} else {
					a.discardSupersededStreamStaging(stepValidated)
				}
			}
		}
		if validated != "" {
			if validatedRank.qualityTier() >= qualityTierHiRes || hiResProbeBudget <= 0 || !a.laterStreamStepMayOfferHiResAllowed(steps, index+1, allowedHiResProbe) {
				break
			}
		}
	}
	if err := checkCancel("streaming_done", "流媒体回退汇总"); err != nil {
		return scheduler.Outcome{}, err
	}
	walk, err := downloadpolicy.Apply(steps, outcomes, int(job.SearchRetryCount))
	if err != nil {
		return scheduler.Outcome{}, err
	}
	walkPayload, err := json.Marshal(walk)
	if err != nil {
		return scheduler.Outcome{}, err
	}
	// With no validated audio, no imported tracklist and no retry left, every
	// source has reached a terminal outcome for this pass. There is no human
	// decision that can unlock a later source, so retain the evidence and let
	// the next maintenance pass retry instead of leaving a permanent review.
	if validated == "" && len(imported) == 0 && !walk.Recoverable {
		message := streamWalkMessage(notes, "") + "；已自动结束，下一轮库维护会重新尝试"
		complete := workflow.Complete{
			Edge: workflow.EdgeTerminal, NextStage: "skipped", TaskState: "completed", Message: message, NowNS: a.now().UnixNano(),
			Evidence: []workflow.EvidenceInput{{ID: evidenceID(held.ID, held.Fence, "streaming"), Kind: "api", Source: "streaming", SubjectID: job.RootID, Payload: walkPayload}},
		}
		if _, err := a.flows.Complete(intentID("streaming", held.ID, held.Fence), held, complete); err != nil {
			return scheduler.Outcome{}, err
		}
		a.forget(job.RootID)
		return scheduler.Outcome{State: "completed", Message: message}, nil
	}
	complete := workflow.Complete{
		Edge: workflow.EdgeTerminal, NextStage: "needs_review", ReviewKind: "candidate", TaskState: "blocked",
		Message: streamWalkMessage(notes, validated), NowNS: a.now().UnixNano(),
	}
	if walk.ReviewRequired && len(imported) > 0 {
		complete.Message = fmt.Sprintf("歌单已读取 %d 首曲目%s，待核对；尚未下载、尚未入库", len(imported), playlistSuffix(importedName))
	}
	if walk.Recoverable {
		complete.Message += fmt.Sprintf("（%d 秒后可重试）", walk.RetryAfterSec)
	}
	if shouldPublishPlaylistStream(plan, validated) {
		if err := checkCancel("streaming_publish", "准备入库流媒体音频"); err != nil {
			return scheduler.Outcome{}, err
		}
		handedOff = true
		return a.publishPlaylistStream(ctx, held, job, plan, validated)
	}
	complete.Evidence = []workflow.EvidenceInput{{
		ID: evidenceID(held.ID, held.Fence, "streaming"), Kind: "api", Source: "streaming",
		SubjectID: job.RootID, Payload: walkPayload,
	}}
	if len(imported) > 0 {
		rows, err := json.Marshal(imported)
		if err != nil {
			return scheduler.Outcome{}, err
		}
		complete.Evidence = append(complete.Evidence, workflow.EvidenceInput{
			ID: evidenceID(held.ID, held.Fence, "playlist"), Kind: "catalog", Source: "playlist",
			SubjectID: job.RootID, TracklistVerified: false, Payload: rows,
		})
	}
	if _, err := a.flows.Complete(intentID("streaming", held.ID, held.Fence), held, complete); err != nil {
		return scheduler.Outcome{}, err
	}
	handedOff = true
	return scheduler.Outcome{State: "blocked", Message: complete.Message}, nil
}

func streamWalkMessage(notes []string, validated string) string {
	message := "流媒体回退已走完：" + strings.Join(notes, "、")
	if validated == "" {
		return message + "；尚未下载、尚未入库"
	}
	return message + "；音频已通过校验并保存（" + validated + "），算作下载，尚未入库"
}

func playlistSuffix(name string) string {
	if name == "" {
		return ""
	}
	return "（" + name + "）"
}
