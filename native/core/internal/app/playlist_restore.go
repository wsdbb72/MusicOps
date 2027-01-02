package app

// 流媒体歌单的未入库曲目在后台下载完成后需要回到歌单的原始位置。
// 这里维护一份持久化的待回填账本（playlist-placements.json）：入队、
// 订阅补全或下载开始时记录缺失曲目所属歌单、曲目身份与原始位置；发布
// 校验完成时按账本把曲目插入/移动到保存的 M3U 歌单的原始位置，并把结果
// 同步给已启用且已配置凭据的 Navidrome / Plex。账本文件按 App.Dir 持久化，
// 重启后重新加载；所有读写下修改都通过 lockKey 串行化。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/musicservers"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

const playlistPlacementLedgerFile = "playlist-placements.json"

// playlistPlacement 是一条待回填的歌单曲目位置绑定。
type playlistPlacement struct {
	ID             string        `json:"id"`
	PlaylistID     string        `json:"playlist_id,omitempty"`
	PlaylistJobID  string        `json:"playlist_job_id,omitempty"`
	PlaylistName   string        `json:"playlist_name,omitempty"`
	PlaylistSource string        `json:"playlist_source,omitempty"`
	Track          playlistTrack `json:"track"`
	TrackKey       string        `json:"track_key"`
	Position       int           `json:"position"`
	JobIDs         []string      `json:"job_ids,omitempty"`
	RequestIDs     []string      `json:"request_ids,omitempty"`
	CreatedNS      int64         `json:"created_ns,omitempty"`
}

func (a *App) playlistPlacementLedgerPath() string {
	return filepath.Join(a.Dir, playlistPlacementLedgerFile)
}

func playlistPlacementTrackKey(track playlistTrack) string {
	if track.NeteaseSongID > 0 {
		return "netease:" + strconv.FormatInt(track.NeteaseSongID, 10)
	}
	return strings.Join([]string{
		playlistMatchKey(track.Artist), playlistMatchKey(track.Album), playlistMatchKey(track.Title),
	}, "\x00")
}

func playlistPlacementID(playlistID, playlistJobID string, track playlistTrack) string {
	owner := "saved:" + normalizeSubscriptionPlaylistID(playlistID)
	if strings.TrimSpace(playlistID) == "" {
		owner = "job:" + strings.TrimSpace(playlistJobID)
	}
	sum := sha256.Sum256([]byte(owner + "\x00" + playlistPlacementTrackKey(track)))
	return "plp-" + hex.EncodeToString(sum[:12])
}

func playlistPlacementSource(track playlistTrack, playlistID string) string {
	if track.NeteaseSongID > 0 || track.NeteaseAlbumID > 0 {
		return "netease"
	}
	slug := normalizeSubscriptionPlaylistID(playlistID)
	for _, platform := range []string{"netease", "qqmusic", "kuwo", "kugou", "spotify", "youtube", "applemusic", "joox", "migu", "qianqian", "tidal", "deezer"} {
		if strings.HasPrefix(slug, platform+"-") {
			return platform
		}
	}
	if slug != "" {
		return "playlist"
	}
	return "playlist"
}

func playlistTrackFromPlan(plan SearchPlan) playlistTrack {
	duration := ""
	if plan.ExpectedDuration > 0 {
		duration = strconv.Itoa(plan.ExpectedDuration)
	}
	album := strings.TrimSpace(plan.ExpectedTitle)
	if album != "" {
		album = normalizePlaylistAlbumTitle(album)
	}
	return playlistTrack{
		Artist: strings.TrimSpace(plan.ExpectedArtist), Title: strings.TrimSpace(plan.PlaylistTrack),
		Album: album, Duration: duration, NeteaseSongID: plan.NeteaseSongID, NeteaseAlbumID: plan.NeteaseAlbumID,
	}
}

// playlistPlacementTracksMatch 按平台 ID 优先、其次按标题/艺人/专辑判断是否为同一曲目。
func playlistPlacementTracksMatch(candidate, track playlistTrack) bool {
	if candidate.NeteaseSongID > 0 && track.NeteaseSongID > 0 {
		return candidate.NeteaseSongID == track.NeteaseSongID
	}
	candidateTitle, trackTitle := strings.TrimSpace(candidate.Title), strings.TrimSpace(track.Title)
	if candidateTitle == "" || trackTitle == "" {
		return false
	}
	if normalizeKey(candidateTitle) != normalizeKey(trackTitle) &&
		playlistMatchKey(candidateTitle) != playlistMatchKey(trackTitle) &&
		!strings.EqualFold(candidateTitle, trackTitle) {
		return false
	}
	if strings.TrimSpace(candidate.Artist) != "" && strings.TrimSpace(track.Artist) != "" {
		if !playlistArtistsMatch(splitPlaylistArtists(candidate.Artist), splitPlaylistArtists(track.Artist)) &&
			playlistMatchKey(candidate.Artist) != playlistMatchKey(track.Artist) {
			return false
		}
	}
	if strings.TrimSpace(candidate.Album) != "" && strings.TrimSpace(track.Album) != "" {
		if normalizePlaylistAlbumTitle(candidate.Album) != normalizePlaylistAlbumTitle(track.Album) &&
			playlistMatchKey(candidate.Album) != playlistMatchKey(track.Album) {
			return false
		}
	}
	return true
}

// playlistPlacementTrackLooseMatch 用于下载回执绑定：回执只带路径/刮削后的
// 标题，艺人或专辑可能缺失；同一任务内标题一致且至少一项辅助信息一致即可。
func playlistPlacementTrackLooseMatch(entry, track playlistTrack) bool {
	if playlistPlacementTracksMatch(entry, track) {
		return true
	}
	if normalizeKey(entry.Title) == "" || normalizeKey(entry.Title) != normalizeKey(track.Title) {
		return false
	}
	if strings.TrimSpace(entry.Artist) != "" && strings.TrimSpace(track.Artist) != "" &&
		(playlistArtistsMatch(splitPlaylistArtists(entry.Artist), splitPlaylistArtists(track.Artist)) ||
			playlistMatchKey(entry.Artist) == playlistMatchKey(track.Artist)) {
		return true
	}
	if strings.TrimSpace(entry.Album) != "" && strings.TrimSpace(track.Album) != "" &&
		(normalizePlaylistAlbumTitle(entry.Album) == normalizePlaylistAlbumTitle(track.Album) ||
			playlistMatchKey(entry.Album) == playlistMatchKey(track.Album)) {
		return true
	}
	return false
}

// mergePlaylistTrack 保留已有条目的完整元数据，只用新值填补空字段。
func mergePlaylistTrack(existing, incoming playlistTrack) playlistTrack {
	out := existing
	if strings.TrimSpace(out.Artist) == "" {
		out.Artist = incoming.Artist
	}
	if strings.TrimSpace(out.Title) == "" {
		out.Title = incoming.Title
	}
	if strings.TrimSpace(out.Album) == "" {
		out.Album = incoming.Album
	}
	if strings.TrimSpace(out.AlbumID) == "" {
		out.AlbumID = incoming.AlbumID
	}
	if strings.TrimSpace(out.Year) == "" {
		out.Year = incoming.Year
	}
	if strings.TrimSpace(out.Duration) == "" || out.Duration == "0" {
		if strings.TrimSpace(incoming.Duration) != "" {
			out.Duration = incoming.Duration
		}
	}
	if out.NeteaseSongID <= 0 {
		out.NeteaseSongID = incoming.NeteaseSongID
	}
	if out.NeteaseAlbumID <= 0 {
		out.NeteaseAlbumID = incoming.NeteaseAlbumID
	}
	return out
}

func appendUniqueString(values []string, value string) ([]string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return values, false
	}
	for _, existing := range values {
		if existing == value {
			return values, false
		}
	}
	return append(values, value), true
}

func playlistPlacementEqualTrackKey(entry playlistPlacement) string {
	if entry.TrackKey != "" {
		return entry.TrackKey
	}
	return playlistPlacementTrackKey(entry.Track)
}

// normalizePlaylistPlacements 在读取时合并重复账本条目：保留最早的位置绑定，
// 合并任务与回执绑定，避免重启或重复回调产生重复插入。
func normalizePlaylistPlacements(rows []playlistPlacement) []playlistPlacement {
	out := make([]playlistPlacement, 0, len(rows))
	index := make(map[string]int, len(rows))
	for _, row := range rows {
		if strings.TrimSpace(row.Track.Title) == "" && row.Track.NeteaseSongID <= 0 {
			continue
		}
		row.TrackKey = playlistPlacementEqualTrackKey(row)
		if row.ID == "" {
			row.ID = playlistPlacementID(row.PlaylistID, row.PlaylistJobID, row.Track)
		}
		if existingIdx, dup := index[row.ID]; dup {
			existing := &out[existingIdx]
			if row.CreatedNS != 0 && (existing.CreatedNS == 0 || row.CreatedNS < existing.CreatedNS) {
				existing.CreatedNS = row.CreatedNS
				existing.Position = row.Position
			}
			existing.Track = mergePlaylistTrack(existing.Track, row.Track)
			if existing.PlaylistName == "" {
				existing.PlaylistName = row.PlaylistName
			}
			if existing.PlaylistSource == "" {
				existing.PlaylistSource = row.PlaylistSource
			}
			for _, id := range row.JobIDs {
				existing.JobIDs, _ = appendUniqueString(existing.JobIDs, id)
			}
			for _, id := range row.RequestIDs {
				existing.RequestIDs, _ = appendUniqueString(existing.RequestIDs, id)
			}
			continue
		}
		index[row.ID] = len(out)
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedNS == out[j].CreatedNS {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedNS < out[j].CreatedNS
	})
	return out
}

func (a *App) loadPlaylistPlacements() ([]playlistPlacement, error) {
	data, err := os.ReadFile(a.playlistPlacementLedgerPath())
	if err != nil {
		if os.IsNotExist(err) {
			return []playlistPlacement{}, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return []playlistPlacement{}, nil
	}
	var rows []playlistPlacement
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	return normalizePlaylistPlacements(rows), nil
}

func (a *App) savePlaylistPlacements(rows []playlistPlacement) error {
	rows = normalizePlaylistPlacements(rows)
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return replaceFileAtomically(a.playlistPlacementLedgerPath(), data, 0o600)
}

func (a *App) upsertPlaylistPlacement(entry playlistPlacement) error {
	if a == nil {
		return nil
	}
	entry.PlaylistID = normalizeSubscriptionPlaylistID(entry.PlaylistID)
	if entry.ID == "" {
		entry.ID = playlistPlacementID(entry.PlaylistID, entry.PlaylistJobID, entry.Track)
	}
	entry.TrackKey = playlistPlacementEqualTrackKey(entry)
	if entry.CreatedNS == 0 {
		entry.CreatedNS = a.now().UnixNano()
	}
	unlock := a.lockKey("playlist-placements")
	defer unlock()
	rows, err := a.loadPlaylistPlacements()
	if err != nil {
		return err
	}
	for i := range rows {
		if rows[i].ID != entry.ID {
			continue
		}
		existing := &rows[i]
		existing.Track = mergePlaylistTrack(existing.Track, entry.Track)
		if existing.PlaylistName == "" {
			existing.PlaylistName = entry.PlaylistName
		}
		if existing.PlaylistSource == "" {
			existing.PlaylistSource = entry.PlaylistSource
		}
		if existing.PlaylistJobID == "" {
			existing.PlaylistJobID = entry.PlaylistJobID
		}
		if entry.CreatedNS != 0 && (existing.CreatedNS == 0 || entry.CreatedNS < existing.CreatedNS) {
			existing.CreatedNS = entry.CreatedNS
			existing.Position = entry.Position
		}
		for _, id := range entry.JobIDs {
			existing.JobIDs, _ = appendUniqueString(existing.JobIDs, id)
		}
		for _, id := range entry.RequestIDs {
			existing.RequestIDs, _ = appendUniqueString(existing.RequestIDs, id)
		}
		return a.savePlaylistPlacements(rows)
	}
	rows = append(rows, entry)
	return a.savePlaylistPlacements(rows)
}

// savedPlaylistSlugCandidates 从任务/批次 ID 中恢复已保存歌单的 slug：
// pl-<slug>-<base36>、sub-<slug>-<hash>/<时间戳>、trk-<slug>-<hash> 等。
func (a *App) savedPlaylistSlugCandidates(jobIDs ...string) []string {
	seen := map[string]bool{}
	out := []string{}
	addCandidate := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || !playlistSlugPattern.MatchString(raw) || seen[raw] {
			return
		}
		if _, err := a.findSavedPlaylistFile(raw); err != nil {
			return
		}
		seen[raw] = true
		out = append(out, raw)
	}
	for _, raw := range jobIDs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		addCandidate(raw)
		addCandidate(normalizeSubscriptionPlaylistID(raw))
		if rest, ok := strings.CutPrefix(raw, "pl-"); ok {
			addCandidate(normalizeSubscriptionPlaylistID(rest))
			if i := strings.LastIndex(rest, "-"); i > 0 {
				addCandidate(normalizeSubscriptionPlaylistID(rest[:i]))
			}
		}
		if rest, ok := strings.CutPrefix(raw, "sub-"); ok {
			addCandidate(normalizeSubscriptionPlaylistID(rest))
			for i := len(rest) - 1; i > 0; i-- {
				if rest[i] != '-' {
					continue
				}
				addCandidate(normalizeSubscriptionPlaylistID(rest[:i]))
			}
		}
		if rest, ok := strings.CutPrefix(raw, "trk-"); ok {
			addCandidate(normalizeSubscriptionPlaylistID(rest))
			if i := strings.LastIndex(rest, "-"); i > 0 {
				addCandidate(normalizeSubscriptionPlaylistID(rest[:i]))
			}
		}
	}
	return out
}

type playlistRestoreTarget struct {
	PlaylistID    string
	PlaylistJobID string
	Name          string
	Source        string
}

// resolvePlaylistTargetForTrack 找出曲目所在的真实歌单存储与原位置。
// 优先按任务 ID 解析保存的 M3U 歌单；保存歌单被刷新丢失该行时再从任务
// 清单补齐位置；没有保存歌单时退回到任务自带的 M3U 清单。
func (a *App) resolvePlaylistTargetForTrack(job workflow.Job, plan SearchPlan, track playlistTrack) (playlistRestoreTarget, playlistTrack, int, bool) {
	if a == nil || strings.TrimSpace(track.Title) == "" {
		return playlistRestoreTarget{}, playlistTrack{}, 0, false
	}
	ids := make([]string, 0, 4)
	for _, id := range []string{job.BatchID, plan.RootJobID, job.RootID, job.ID} {
		if strings.TrimSpace(id) != "" {
			ids, _ = appendUniqueString(ids, id)
		}
	}
	for _, slug := range a.savedPlaylistSlugCandidates(ids...) {
		path, err := a.findSavedPlaylistFile(slug)
		if err != nil {
			continue
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			continue
		}
		rows, name, parseErr := parseM3U(data)
		if parseErr != nil {
			continue
		}
		target := playlistRestoreTarget{
			PlaylistID: slug, Name: firstNonEmpty(name, slug), Source: playlistPlacementSource(track, slug),
		}
		for i, row := range rows {
			if playlistPlacementTracksMatch(row, track) {
				return target, mergePlaylistTrack(row, track), i, true
			}
		}
		// 保存歌单暂时没有这一行：从任务清单里找回原始位置与完整曲目信息。
		for _, manifestID := range ids {
			manifestPath, found := a.playlistFile(manifestID)
			if !found {
				continue
			}
			manifestData, manifestErr := os.ReadFile(manifestPath)
			if manifestErr != nil {
				continue
			}
			manifestRows, manifestName, manifestParse := parseM3U(manifestData)
			if manifestParse != nil {
				continue
			}
			for i, row := range manifestRows {
				if playlistPlacementTracksMatch(row, track) {
					if manifestName != "" && (target.Name == slug || target.Name == "") {
						target.Name = manifestName
					}
					return target, mergePlaylistTrack(row, track), i, true
				}
			}
		}
		// 已明确解析到保存歌单，但该曲目不是歌单行（例如整专补全额外曲目）。
		return playlistRestoreTarget{}, playlistTrack{}, 0, false
	}
	for _, manifestID := range ids {
		path, found := a.playlistFile(manifestID)
		if !found {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		rows, name, err := parseM3U(data)
		if err != nil {
			continue
		}
		for i, row := range rows {
			if playlistPlacementTracksMatch(row, track) {
				target := playlistRestoreTarget{
					PlaylistJobID: manifestID, Name: firstNonEmpty(name, manifestID), Source: playlistPlacementSource(track, ""),
				}
				return target, mergePlaylistTrack(row, track), i, true
			}
		}
	}
	return playlistRestoreTarget{}, playlistTrack{}, 0, false
}

// recordPlaylistPlacementForManifest 在手动歌单入队时为未入库曲目写入持久化
// 位置绑定；rows 是任务清单（顺序与歌单原始顺序一致）。
func (a *App) recordPlaylistPlacementForManifest(playlistJobID string, rows []playlistTrack, index int, row playlistTrack, jobID string) {
	if a == nil || strings.TrimSpace(row.Title) == "" {
		return
	}
	playlistJobID = strings.TrimSpace(playlistJobID)
	target := playlistRestoreTarget{}
	position := index
	if slugs := a.savedPlaylistSlugCandidates(playlistJobID); len(slugs) > 0 {
		slug := slugs[0]
		target = playlistRestoreTarget{
			PlaylistID: slug, Name: slug, Source: playlistPlacementSource(row, slug),
		}
		if path, err := a.findSavedPlaylistFile(slug); err == nil {
			if data, readErr := os.ReadFile(path); readErr == nil {
				if savedRows, savedName, parseErr := parseM3U(data); parseErr == nil {
					if savedName != "" {
						target.Name = savedName
					}
					for i, saved := range savedRows {
						if playlistPlacementTracksMatch(saved, row) {
							row = mergePlaylistTrack(saved, row)
							position = i
							break
						}
					}
				}
			}
		}
	} else {
		name := playlistJobID
		if path, found := a.playlistFile(playlistJobID); found {
			if data, readErr := os.ReadFile(path); readErr == nil {
				if _, parsedName, parseErr := parseM3U(data); parseErr == nil && strings.TrimSpace(parsedName) != "" {
					name = parsedName
				}
			}
		}
		target = playlistRestoreTarget{
			PlaylistJobID: playlistJobID, Name: firstNonEmpty(name, playlistJobID), Source: playlistPlacementSource(row, ""),
		}
	}
	if index >= 0 && index < len(rows) && (strings.TrimSpace(target.PlaylistID) == "" || position == index) {
		row = mergePlaylistTrack(row, rows[index])
	}
	entry := playlistPlacement{
		PlaylistID: target.PlaylistID, PlaylistJobID: target.PlaylistJobID,
		PlaylistName: target.Name, PlaylistSource: target.Source,
		Track: row, Position: position, CreatedNS: a.now().UnixNano(),
	}
	entry.JobIDs, _ = appendUniqueString(entry.JobIDs, jobID)
	if err := a.upsertPlaylistPlacement(entry); err != nil {
		log.Printf("记录歌单待回填位置失败 playlist=%s err=%v", firstNonEmpty(target.PlaylistID, target.PlaylistJobID), err)
	}
}

func playlistPlacementJobIDs(job workflow.Job, plan SearchPlan) []string {
	ids := []string{}
	for _, id := range []string{job.RootID, plan.RootJobID, job.ID} {
		ids, _ = appendUniqueString(ids, id)
	}
	return ids
}

// ensurePlaylistPlacementForTrack 在开始入库一首歌单行时确保账本中存在该曲目的
// 原始位置绑定（幂等；重试时保留最早的位置与任务绑定）。
func (a *App) ensurePlaylistPlacementForTrack(job workflow.Job, plan SearchPlan, track playlistTrack) {
	if a == nil || strings.TrimSpace(track.Title) == "" {
		return
	}
	target, matched, position, ok := a.resolvePlaylistTargetForTrack(job, plan, track)
	if !ok {
		return
	}
	if strings.TrimSpace(matched.Title) != "" || matched.NeteaseSongID > 0 {
		track = mergePlaylistTrack(matched, track)
	}
	entry := playlistPlacement{
		PlaylistID: target.PlaylistID, PlaylistJobID: target.PlaylistJobID,
		PlaylistName: target.Name, PlaylistSource: target.Source,
		Track: track, Position: position, CreatedNS: a.now().UnixNano(),
	}
	entry.JobIDs = playlistPlacementJobIDs(job, plan)
	if err := a.upsertPlaylistPlacement(entry); err != nil {
		log.Printf("记录歌单待回填位置失败 playlist=%s track=%s err=%v", firstNonEmpty(target.PlaylistID, target.PlaylistJobID), track.Title, err)
	}
}

func (a *App) addRequestIDToPlaylistPlacement(jobIDs []string, track playlistTrack, requestID string) bool {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return false
	}
	unlock := a.lockKey("playlist-placements")
	defer unlock()
	rows, err := a.loadPlaylistPlacements()
	if err != nil {
		log.Printf("读取歌单待回填账本失败: %v", err)
		return false
	}
	jobSet := map[string]bool{}
	for _, id := range jobIDs {
		if strings.TrimSpace(id) != "" {
			jobSet[id] = true
		}
	}
	for i := range rows {
		entry := &rows[i]
		if !playlistPlacementTrackLooseMatch(entry.Track, track) {
			continue
		}
		matchedJob := false
		for _, id := range entry.JobIDs {
			if jobSet[id] {
				matchedJob = true
				break
			}
		}
		if !matchedJob {
			continue
		}
		var changed bool
		entry.RequestIDs, changed = appendUniqueString(entry.RequestIDs, requestID)
		merged := mergePlaylistTrack(entry.Track, track)
		if merged != entry.Track {
			entry.Track = merged
			changed = true
		}
		if changed {
			if err := a.savePlaylistPlacements(rows); err != nil {
				log.Printf("保存歌单待回填回执绑定失败: %v", err)
			}
		}
		return true
	}
	return false
}

// bindPlaylistPlacementRequest 把发布收据的 request_id 绑定到对应账本条目。
// 只有成功入库并拿到回执的曲目才会被绑定，部分入库时未取得的曲目保持待回填。
func (a *App) bindPlaylistPlacementRequest(job workflow.Job, plan SearchPlan, track playlistTrack, requestID string) {
	if a == nil || strings.TrimSpace(requestID) == "" || strings.TrimSpace(track.Title) == "" {
		return
	}
	jobIDs := playlistPlacementJobIDs(job, plan)
	if a.addRequestIDToPlaylistPlacement(jobIDs, track, requestID) {
		return
	}
	a.ensurePlaylistPlacementForTrack(job, plan, track)
	_ = a.addRequestIDToPlaylistPlacement(jobIDs, track, requestID)
}

// bindPlaylistPlacementReceipt 供下载入库路径使用：下载计划只保留根任务 ID。
func (a *App) bindPlaylistPlacementReceipt(rootJobID string, track playlistTrack, requestID string) {
	rootJobID = strings.TrimSpace(rootJobID)
	if a == nil || rootJobID == "" || strings.TrimSpace(requestID) == "" || strings.TrimSpace(track.Title) == "" {
		return
	}
	if a.addRequestIDToPlaylistPlacement([]string{rootJobID}, track, requestID) {
		return
	}
	fakeJob := workflow.Job{ID: rootJobID, RootID: rootJobID, BatchID: rootJobID}
	fakePlan := SearchPlan{RootJobID: rootJobID}
	a.ensurePlaylistPlacementForTrack(fakeJob, fakePlan, track)
	_ = a.addRequestIDToPlaylistPlacement([]string{rootJobID}, track, requestID)
}

// reconcilePlaylistPlacementRows 把曲目放到记录的原始位置（0 起始）：
// 已恰好在目标位置且无重复时不动；已存在其他位置时删除旧行后插回；缺失时插入。
func reconcilePlaylistPlacementRows(rows []playlistTrack, track playlistTrack, position int) ([]playlistTrack, bool) {
	if strings.TrimSpace(track.Title) == "" && track.NeteaseSongID <= 0 {
		return rows, false
	}
	matches := make([]int, 0, 2)
	for i, row := range rows {
		if playlistPlacementTracksMatch(row, track) {
			matches = append(matches, i)
		}
	}
	if len(matches) == 1 && position >= 0 && position < len(rows) && matches[0] == position {
		return rows, false
	}
	existing := playlistTrack{}
	found := len(matches) > 0
	if found {
		existing = rows[matches[0]]
	}
	matchSet := make(map[int]bool, len(matches))
	for _, index := range matches {
		matchSet[index] = true
	}
	out := make([]playlistTrack, 0, len(rows))
	for i, row := range rows {
		if matchSet[i] {
			continue
		}
		out = append(out, row)
	}
	entry := track
	if found {
		entry = mergePlaylistTrack(existing, track)
	} else if strings.TrimSpace(entry.Duration) == "" {
		entry.Duration = "0"
	}
	desired := position
	if desired < 0 {
		desired = 0
	}
	if desired > len(out) {
		desired = len(out)
	}
	out = append(out, playlistTrack{})
	copy(out[desired+1:], out[desired:])
	out[desired] = entry
	return out, true
}

type playlistRestoreResult struct {
	PlaylistID    string
	PlaylistJobID string
	Name          string
	Rows          []playlistTrack
	Changed       bool
}

func (a *App) restorePlaylistPlacementEntry(entry playlistPlacement) (playlistRestoreResult, error) {
	var path string
	var err error
	if strings.TrimSpace(entry.PlaylistID) != "" {
		path, err = a.findSavedPlaylistFile(entry.PlaylistID)
		if err != nil {
			return playlistRestoreResult{}, err
		}
	} else if strings.TrimSpace(entry.PlaylistJobID) != "" {
		found := false
		path, found = a.playlistFile(entry.PlaylistJobID)
		if !found {
			return playlistRestoreResult{}, errors.New("任务歌单文件不存在")
		}
	} else {
		return playlistRestoreResult{}, errors.New("歌单身份缺失")
	}
	// 与 writeSavedPlaylist 共用歌单文件锁，读改写期间不让订阅刷新并发覆盖。
	slugKey := normalizeSubscriptionPlaylistID(firstNonEmpty(entry.PlaylistID, entry.PlaylistJobID))
	unlock := a.lockKey("playlist-file:" + slugKey)
	defer unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return playlistRestoreResult{}, err
	}
	rows, name, err := parseM3U(data)
	if err != nil {
		return playlistRestoreResult{}, err
	}
	updated, changed := reconcilePlaylistPlacementRows(rows, entry.Track, entry.Position)
	outName := firstNonEmpty(name, entry.PlaylistName)
	if changed {
		if err := replaceFileAtomically(path, encodeM3U(outName, updated), 0); err != nil {
			return playlistRestoreResult{}, err
		}
		rows = updated
	}
	return playlistRestoreResult{
		PlaylistID: entry.PlaylistID, PlaylistJobID: entry.PlaylistJobID,
		Name: outName, Rows: rows, Changed: changed,
	}, nil
}

func publishPayloadRequestIDs(receipt publishPayload) []string {
	ids := []string{}
	for _, item := range receipt.Receipts {
		ids, _ = appendUniqueString(ids, item.RequestID)
	}
	if len(ids) == 0 {
		ids, _ = appendUniqueString(ids, receipt.RequestID)
	}
	return ids
}

// applyPlaylistPlacementsForPublish 是发布收据完成回调：按回执 request_id
// 找出成功入库的待回填曲目，插入/移动到歌单原始位置并同步已配置的服务器。
// 单条失败只记录日志并保留账本，便于下次重试；不影响发布完成。
func (a *App) applyPlaylistPlacementsForPublish(ctx context.Context, receipt publishPayload) {
	if a == nil {
		return
	}
	requestIDs := publishPayloadRequestIDs(receipt)
	if len(requestIDs) == 0 {
		return
	}
	requestSet := map[string]bool{}
	for _, id := range requestIDs {
		requestSet[id] = true
	}
	// 快速检查：没有账本或没有匹配项时不做磁盘写入。
	pending, err := a.loadPlaylistPlacements()
	if err != nil {
		log.Printf("读取歌单待回填账本失败: %v", err)
		return
	}
	if len(pending) == 0 {
		return
	}
	hasMatch := false
	for _, entry := range pending {
		for _, id := range entry.RequestIDs {
			if requestSet[id] {
				hasMatch = true
				break
			}
		}
		if hasMatch {
			break
		}
	}
	if !hasMatch {
		return
	}

	type playlistSyncItem struct {
		PlaylistID    string
		PlaylistJobID string
		Name          string
		Rows          []playlistTrack
	}
	syncItems := []playlistSyncItem{}
	restored := 0
	func() {
		unlock := a.lockKey("playlist-placements")
		defer unlock()
		rows, loadErr := a.loadPlaylistPlacements()
		if loadErr != nil {
			log.Printf("读取歌单待回填账本失败: %v", loadErr)
			return
		}
		kept := make([]playlistPlacement, 0, len(rows))
		removed := false
		queuedSync := map[string]int{}
		for _, entry := range rows {
			matched := false
			for _, id := range entry.RequestIDs {
				if requestSet[id] {
					matched = true
					break
				}
			}
			if !matched {
				kept = append(kept, entry)
				continue
			}
			result, restoreErr := a.restorePlaylistPlacementEntry(entry)
			if restoreErr != nil {
				log.Printf("恢复歌单位置失败 playlist=%s track=%s err=%v", firstNonEmpty(entry.PlaylistID, entry.PlaylistJobID), entry.Track.Title, restoreErr)
				kept = append(kept, entry)
				continue
			}
			removed = true
			restored++
			key := "saved:" + result.PlaylistID
			if result.PlaylistID == "" {
				key = "job:" + result.PlaylistJobID
			}
			item := playlistSyncItem{
				PlaylistID: result.PlaylistID, PlaylistJobID: result.PlaylistJobID,
				Name: result.Name, Rows: result.Rows,
			}
			if idx, ok := queuedSync[key]; ok {
				syncItems[idx] = item
			} else {
				queuedSync[key] = len(syncItems)
				syncItems = append(syncItems, item)
			}
		}
		if removed {
			if err := a.savePlaylistPlacements(kept); err != nil {
				log.Printf("保存歌单待回填账本失败: %v", err)
			}
		}
	}()
	if restored > 0 {
		log.Printf("歌单原始位置回填完成 count=%d", restored)
	}
	for _, item := range syncItems {
		a.syncPlaylistToMusicServers(ctx, item.PlaylistID, item.PlaylistJobID, item.Name, item.Rows)
	}
}

func (a *App) playlistServerSecret(kind, rawURL string) (string, bool) {
	if a == nil || a.vault == nil {
		return "", false
	}
	_, host, err := cleanURL(rawURL, false)
	if err != nil || host == "" {
		return "", false
	}
	value, found, err := a.vault.Get(vaultUserRef(kind, host), host)
	if err != nil || !found || strings.TrimSpace(value) == "" {
		return "", false
	}
	return value, true
}

var datePrefixInternalPlaylistPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-`)

func isDatePrefixInternalPlaylist(value string) bool {
	return datePrefixInternalPlaylistPattern.MatchString(value) &&
		(strings.Contains(value, "netease-") || strings.Contains(value, "apple"))
}

func isInternalPlaylistSyncID(raw string) bool {
	id := strings.ToLower(strings.TrimSpace(raw))
	if id == "" {
		return false
	}
	matches := func(candidate string) bool {
		if candidate == "" {
			return false
		}
		if candidate == appleMusicChartsJobNamespace {
			return true
		}
		for _, prefix := range []string{
			"sub-applemusic-charts-",
			"applemusic-charts-",
			"apple-music-",
			"tg-pl-",
			"fix-",
			"trjob-",
			"trbatch-",
		} {
			if strings.HasPrefix(candidate, prefix) {
				return true
			}
		}
		return isDatePrefixInternalPlaylist(candidate)
	}
	if matches(id) {
		return true
	}
	// 兼容由 pl-/sub-/trk- 包装的内部任务清单 ID（如 pl-apple-music-...、sub-tg-pl-...）。
	for _, wrapper := range []string{"pl-", "sub-", "trk-"} {
		if inner, ok := strings.CutPrefix(id, wrapper); ok && matches(inner) {
			return true
		}
	}
	return false
}

// shouldSkipMusicServerPlaylistSync 判断回填目标是否属于非用户真实歌单的内部入库批次
// （如 Apple Music 榜单补单、热榜缺失补单、Telegram/单曲点歌/修复批次等）。
// 仅跳过内部批次，保留真实用户歌单订阅（如 netease-590536461、applemusic-pl-*、qq-*、spotify-*）。
func shouldSkipMusicServerPlaylistSync(playlistID, playlistJobID, name string) bool {
	if isInternalPlaylistSyncID(playlistID) || isInternalPlaylistSyncID(playlistJobID) {
		return true
	}
	lowerName := strings.ToLower(strings.TrimSpace(name))
	if lowerName == "" {
		return false
	}
	if strings.Contains(lowerName, "缺失补单") ||
		strings.Contains(lowerName, "[applemus-") ||
		strings.Contains(lowerName, "[netease-") {
		return true
	}
	return isDatePrefixInternalPlaylist(lowerName)
}

// syncPlaylistToMusicServers 把回填后的歌单同步给已启用的 Navidrome / Plex。
// 非用户真实歌单的内部入库批次、未启用或未配置时静默跳过（不读取凭据）；失败只记录日志。
func (a *App) syncPlaylistToMusicServers(ctx context.Context, playlistID, playlistJobID, name string, rows []playlistTrack) {
	if a == nil {
		return
	}
	if shouldSkipMusicServerPlaylistSync(playlistID, playlistJobID, name) {
		return
	}
	settings, err := a.loadServerSettings()
	if err != nil {
		log.Printf("读取音乐服务器设置失败，跳过歌单同步: %v", err)
		return
	}
	if !settings.Navidrome.Enabled && !settings.Plex.Enabled {
		return
	}
	syncName := strings.TrimSpace(name)
	if syncName == "" {
		syncName = firstNonEmpty(playlistID, playlistJobID)
	}
	if syncName == "" {
		return
	}
	tracks := make([]musicservers.PlaylistTrack, 0, len(rows))
	for _, row := range rows {
		if strings.TrimSpace(row.Title) == "" {
			continue
		}
		tracks = append(tracks, musicservers.PlaylistTrack{Artist: row.Artist, Title: row.Title, Album: row.Album})
	}
	if settings.Navidrome.Enabled && settings.Navidrome.URL != "" && settings.Navidrome.Username != "" {
		if password, ok := a.playlistServerSecret("navidrome", settings.Navidrome.URL); ok {
			syncCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if err := musicservers.NavidromeSyncPlaylist(syncCtx, settings.Navidrome.URL, settings.Navidrome.Username, password, syncName, tracks); err != nil {
				log.Printf("歌单同步到 Navidrome 失败 playlist=%s err=%v", firstNonEmpty(playlistID, playlistJobID), err)
			}
			cancel()
		}
	}
	if settings.Plex.Enabled && settings.Plex.URL != "" {
		if token, ok := a.playlistServerSecret("plex", settings.Plex.URL); ok {
			syncCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if err := musicservers.PlexSyncPlaylist(syncCtx, settings.Plex.URL, token, syncName, tracks); err != nil {
				log.Printf("歌单同步到 Plex 失败 playlist=%s err=%v", firstNonEmpty(playlistID, playlistJobID), err)
			}
			cancel()
		}
	}
}
