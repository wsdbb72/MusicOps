package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/textnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

const (
	playlistSubscriptionMissingCooldown = 6 * time.Hour
	playlistSubscriptionIncompleteRetry = 30 * time.Minute
	artistSubscriptionBaseline          = "baseline"
)

// Playlist subscriptions re-read a saved local playlist. A row that records a
// public streaming-platform id refreshes that playlist first. New tracks and
// previously seen tracks that are still absent from the verified library are
// queued as playlist-scene jobs; a cooldown prevents an immediate duplicate
// batch. The first check can record current tracks without queueing them.
// Nothing here downloads audio.

type playlistSubscription struct {
	PlaylistID      string            `json:"playlist_id"`
	ArtistID        string            `json:"artist_id,omitempty"`
	Name            string            `json:"name"`
	IntervalHours   int               `json:"interval_hours"`
	IncludeExisting bool              `json:"include_existing"`
	Paused          bool              `json:"paused"`
	Seen            []string          `json:"seen"`
	RetryMissing    map[string]string `json:"retry_missing,omitempty"`
	AlbumRetry      map[string]string `json:"album_completion_retry,omitempty"`
	Platform        string            `json:"platform,omitempty"`
	RemoteID        string            `json:"remote_id,omitempty"`
	Storefront      string            `json:"storefront,omitempty"`
	// ChartPeriod 仅用于 Apple Music 排行榜订阅（weekly / monthly）；与
	// Platform=applemusic-charts 一起把排行榜行与普通歌单/歌手订阅区分开。
	ChartPeriod string `json:"chart_period,omitempty"`
	// Enabled 是排行榜订阅的显式启用标记；普通歌单订阅继续只使用 Paused。
	// 两者在排行榜行上保持同步，兼容现有暂停/恢复接口。
	Enabled     *bool  `json:"enabled,omitempty"`
	LastChecked string `json:"last_checked,omitempty"`
	NextCheck   string `json:"next_check,omitempty"`
	LastResult  string `json:"last_result,omitempty"`
}

// subscriptionEnabled 统一读取启用状态：排行榜行优先看 Enabled，
// 其它订阅沿用 Paused 的旧语义。
func subscriptionEnabled(row playlistSubscription) bool {
	if row.Enabled != nil {
		return *row.Enabled
	}
	return !row.Paused
}

func (a *App) subscriptionPath() string {
	return filepath.Join(a.Dir, "subscriptions.json")
}

// normalizeSubscriptionPlaylistID 把旧版遗留的歌单 ID（例如含大写的
// youtube-PL...）规范化为可安全写入 .m3u 的小写 slug；已是合法 slug 的 ID
// 原样返回。
func normalizeSubscriptionPlaylistID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || playlistSlugPattern.MatchString(id) {
		return id
	}
	slug := playlistSlug(id)
	if slug != "" && playlistSlugPattern.MatchString(slug) {
		return slug
	}
	return id
}

func (a *App) loadSubscriptions() ([]playlistSubscription, error) {
	data, err := os.ReadFile(a.subscriptionPath())
	if err != nil {
		if os.IsNotExist(err) {
			return []playlistSubscription{}, nil
		}
		return nil, err
	}
	var rows []playlistSubscription
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []playlistSubscription{}
	}
	// 读取时兼容旧版未 slug 化的订阅 ID，并对规范化后重复的条目去重。
	normalized := make([]playlistSubscription, 0, len(rows))
	seen := make(map[string]int, len(rows))
	for _, row := range rows {
		row.PlaylistID = normalizeSubscriptionPlaylistID(row.PlaylistID)
		if idx, dup := seen[row.PlaylistID]; dup && row.PlaylistID != "" {
			if len(row.Seen) > len(normalized[idx].Seen) || row.LastChecked > normalized[idx].LastChecked {
				normalized[idx] = row
			}
			continue
		}
		seen[row.PlaylistID] = len(normalized)
		normalized = append(normalized, row)
	}
	return normalized, nil
}

func (a *App) storeSubscriptions(rows []playlistSubscription) error {
	encoded, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	return replaceFileAtomically(a.subscriptionPath(), encoded, 0o644)
}

func (a *App) listSubscriptions(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	rows, err := a.loadSubscriptions()
	a.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "subscriptions": rows, "count": len(rows)})
}

func (a *App) saveSubscription(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PlaylistID      string `json:"playlist_id"`
		Artist          string `json:"artist"`
		IntervalHours   int    `json:"interval_hours"`
		IncludeExisting bool   `json:"include_existing"`
		Platform        string `json:"platform"`
		RemoteID        string `json:"remote_id"`
		Storefront      string `json:"storefront"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if body.Artist == "" {
		body.PlaylistID = normalizeSubscriptionPlaylistID(body.PlaylistID)
	}
	if (body.Artist == "" && !playlistSlugPattern.MatchString(body.PlaylistID)) || (body.Artist != "" && body.PlaylistID != "") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if body.IntervalHours < 1 || body.IntervalHours > 168 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "检查间隔须为 1–168 小时"})
		return
	}
	var name, artistID string
	if body.Artist != "" {
		var err error
		artistID, err = neteaseSubscriptionArtistID(body.Artist)
		if err != nil {
			writeSubscriptionError(w, err)
			return
		}
		remote, err := a.fetchNeteaseSubscriptionArtist(r.Context(), artistID)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "ARTIST_UNAVAILABLE", "error": err.Error()})
			return
		}
		body.PlaylistID = "netease-artist-" + artistID
		body.Platform, body.RemoteID, name = "netease", artistID, remote.Name
	} else {
		tracks, playlistName, err := a.readSavedPlaylist(body.PlaylistID)
		if err != nil {
			writeSubscriptionError(w, err)
			return
		}
		name = playlistName
		if id, found := strings.CutPrefix(body.PlaylistID, "netease-"); found && body.Platform == "" && remoteIDOK("netease", id) {
			for _, track := range tracks {
				if track.NeteaseSongID > 0 {
					body.Platform, body.RemoteID = "netease", id
					break
				}
			}
		}
	}
	if body.Platform != "" && (remotePlatforms[body.Platform].Host == "" || !remoteIDOK(body.Platform, body.RemoteID)) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "只订阅已接入的公开歌单"})
		return
	}
	storefront := strings.TrimSpace(body.Storefront)
	if body.Platform == "applemusic" {
		storefront = normalizeAppleMusicStorefront(storefront)
	} else if body.Platform != "" {
		storefront = ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	rows, err := a.loadSubscriptions()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE"})
		return
	}
	now := a.now()
	next := now.Add(time.Duration(body.IntervalHours) * time.Hour).UTC().Format(time.RFC3339)
	row := playlistSubscription{
		PlaylistID: body.PlaylistID, ArtistID: artistID, Name: name, IntervalHours: body.IntervalHours,
		IncludeExisting: body.IncludeExisting, NextCheck: next, LastResult: "已订阅，尚未检查",
		Platform: body.Platform, RemoteID: body.RemoteID, Storefront: storefront,
	}
	if name == "" {
		row.Name = body.PlaylistID
	}
	replaced := false
	for i := range rows {
		if rows[i].PlaylistID == body.PlaylistID {
			row.Seen = rows[i].Seen
			row.RetryMissing = rows[i].RetryMissing
			row.AlbumRetry = rows[i].AlbumRetry
			row.Paused = rows[i].Paused
			row.LastChecked = rows[i].LastChecked
			row.LastResult = rows[i].LastResult
			if body.Platform == "" {
				row.Platform = rows[i].Platform
				row.RemoteID = rows[i].RemoteID
				if row.Platform == "applemusic" && strings.TrimSpace(body.Storefront) != "" {
					row.Storefront = normalizeAppleMusicStorefront(body.Storefront)
				} else {
					row.Storefront = rows[i].Storefront
				}
			}
			rows[i] = row
			replaced = true
		}
	}
	if !replaced {
		row.NextCheck = now.UTC().Format(time.RFC3339)
		rows = append(rows, row)
	}
	if err := a.storeSubscriptions(rows); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "subscription": row})
}

func (a *App) pauseSubscription(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PlaylistID string `json:"playlist_id"`
		Paused     bool   `json:"paused"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	body.PlaylistID = normalizeSubscriptionPlaylistID(body.PlaylistID)
	if !playlistSlugPattern.MatchString(body.PlaylistID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	row, err := a.updateSubscription(body.PlaylistID, func(row *playlistSubscription) {
		row.Paused = body.Paused
		if row.Enabled != nil {
			enabled := !body.Paused
			row.Enabled = &enabled
		}
		if body.Paused {
			row.LastResult = "已暂停"
		} else {
			row.LastResult = "已恢复"
		}
	})
	if err != nil {
		writeSubscriptionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "subscription": row})
}

func (a *App) deleteSubscription(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PlaylistID string `json:"playlist_id"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	body.PlaylistID = normalizeSubscriptionPlaylistID(body.PlaylistID)
	if !playlistSlugPattern.MatchString(body.PlaylistID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	rows, err := a.loadSubscriptions()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE"})
		return
	}
	kept := rows[:0]
	found := false
	for _, row := range rows {
		if row.PlaylistID == body.PlaylistID {
			found = true
			continue
		}
		kept = append(kept, row)
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND"})
		return
	}
	if err := a.storeSubscriptions(kept); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": body.PlaylistID})
}

func (a *App) checkSubscription(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PlaylistID string `json:"playlist_id"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	body.PlaylistID = normalizeSubscriptionPlaylistID(body.PlaylistID)
	if !playlistSlugPattern.MatchString(body.PlaylistID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	result, err := a.runSubscriptionCheck(body.PlaylistID, true)
	if err != nil {
		writeSubscriptionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *App) runDueSubscriptions() {
	a.mu.Lock()
	rows, err := a.loadSubscriptions()
	a.mu.Unlock()
	if err != nil {
		return
	}
	now := a.now()
	for _, row := range rows {
		if !subscriptionEnabled(row) {
			continue
		}
		next, err := time.Parse(time.RFC3339, row.NextCheck)
		if err != nil || now.Before(next) {
			continue
		}
		if isAppleMusicChartSubscription(row) {
			_, _ = a.runAppleMusicChartsSubscription(row.PlaylistID, false)
			continue
		}
		_, _ = a.runSubscriptionCheck(row.PlaylistID, false)
	}
}

func (a *App) tryBeginSubscriptionCheck(playlistID string) bool {
	a.subscriptionCheckMu.Lock()
	defer a.subscriptionCheckMu.Unlock()
	if a.subscriptionChecking == nil {
		a.subscriptionChecking = make(map[string]bool)
	}
	if a.subscriptionChecking[playlistID] {
		return false
	}
	a.subscriptionChecking[playlistID] = true
	return true
}

func (a *App) endSubscriptionCheck(playlistID string) {
	a.subscriptionCheckMu.Lock()
	delete(a.subscriptionChecking, playlistID)
	a.subscriptionCheckMu.Unlock()
}

func (a *App) runSubscriptionCheck(playlistID string, manual bool) (map[string]any, error) {
	playlistID = normalizeSubscriptionPlaylistID(playlistID)
	// Apple Music 排行榜订阅与普通歌单订阅共用同一份 subscriptions.json、
	// 暂停/删除接口与调度循环；检查请求按 ID 前缀路由到排行榜执行器。
	if isAppleMusicChartSubscriptionID(playlistID) {
		return a.runAppleMusicChartsSubscription(playlistID, manual)
	}
	if !a.tryBeginSubscriptionCheck(playlistID) {
		return nil, errors.New("该订阅正在检查中，请稍后重试")
	}
	defer a.endSubscriptionCheck(playlistID)
	a.mu.Lock()
	rows, err := a.loadSubscriptions()
	if err != nil {
		a.mu.Unlock()
		return nil, err
	}
	index := -1
	for i := range rows {
		if rows[i].PlaylistID == playlistID {
			index = i
		}
	}
	if index < 0 {
		a.mu.Unlock()
		return nil, errSubscriptionNotFound
	}
	row := rows[index]
	// 旧版未 slug 化的 ID 在本次检查写回时一并迁移为规范化 ID。
	row.PlaylistID = playlistID
	if row.Paused && !manual {
		a.mu.Unlock()
		return map[string]any{"ok": true, "subscription": row, "queued": 0, "job_ids": []string{}, "downloaded": false}, nil
	}
	if row.Paused && manual {
		a.mu.Unlock()
		return nil, errors.New("订阅已暂停")
	}
	a.mu.Unlock()

	var tracks []playlistTrack
	preservedFromLocal := false
	remoteTruncated, remotePreview := false, false
	remoteTrackCount := 0
	incompleteNotice := ""
	ctx, cancel := context.WithTimeout(a.lifecycleContext(), 45*time.Second)
	defer cancel()
	if row.Platform != "" && row.RemoteID != "" {
		var remote remotePlaylist
		var remoteErr error
		if row.ArtistID != "" {
			remote, remoteErr = a.fetchNeteaseSubscriptionArtist(ctx, row.ArtistID)
		} else {
			remote, remoteErr = a.fetchRemotePlaylistWithStorefront(ctx, row.Platform, row.RemoteID, row.Storefront, a.playlistBase(row.Platform), true)
		}
		if remoteErr != nil {
			row.LastResult = "远端刷新失败，稍后重试：" + candidateFailureMessage("", remoteErr)
			row.NextCheck = a.now().Add(playlistSubscriptionIncompleteRetry).UTC().Format(time.RFC3339)
			if err := a.updateStoredSubscription(row); err != nil {
				return nil, err
			}
			return nil, remoteErr
		}
		remoteTruncated, remotePreview = remote.Truncated, remote.Preview
		remoteTrackCount = len(remote.Tracks)
		emptyPreserved := false
		if len(remote.Tracks) == 0 && !remote.Truncated && !remote.Preview {
			if localTracks, _, readErr := a.readSavedPlaylist(playlistID); readErr == nil && len(localTracks) > 0 {
				emptyPreserved = true
			}
		}
		if remote.Truncated || remote.Preview || emptyPreserved {
			// Preserve a canonical saved list while still merging any newly added
			// remote tracks so large playlists (e.g. NetEase playlists with a few
			// unavailable/grey tracks) never silently drop newly liked songs.
			localTracks, _, readErr := a.readSavedPlaylist(playlistID)
			if readErr != nil || len(localTracks) == 0 {
				kind := "截断"
				if remote.Preview {
					kind = "预览"
				}
				now := a.now()
				row.LastResult = fmt.Sprintf("远端刷新只返回%s名单（%d 首），且没有可复用的完整本地名单；稍后重试", kind, len(remote.Tracks))
				row.NextCheck = now.Add(playlistSubscriptionIncompleteRetry).UTC().Format(time.RFC3339)
				if updateErr := a.updateStoredSubscription(row); updateErr != nil {
					return nil, updateErr
				}
				return map[string]any{
					"ok": true, "subscription": row, "queued": 0, "job_ids": []string{},
					"downloaded": false, "preserved": false, "truncated": remote.Truncated,
					"preview": remote.Preview, "remote_track_count": len(remote.Tracks), "local_track_count": 0,
					"message": row.LastResult,
				}, nil
			}
			merged, addedFromRemote := mergeSubscriptionTracks(localTracks, remote.Tracks, row.ArtistID != "")
			tracks = merged
			preservedFromLocal = true
			if addedFromRemote > 0 && row.ArtistID == "" {
				if writeErr := a.writeSavedPlaylist(playlistID, remote.Name, tracks); writeErr != nil {
					return nil, writeErr
				}
			}
			kind := "截断"
			if remote.Preview {
				kind = "预览"
			} else if emptyPreserved {
				kind = "空"
			}
			if addedFromRemote > 0 {
				incompleteNotice = fmt.Sprintf("远端只返回%s名单（%d 首），已合并新增 %d 首至本地名单（共 %d 首）核对", kind, remoteTrackCount, addedFromRemote, len(tracks))
			} else {
				incompleteNotice = fmt.Sprintf("远端只返回%s名单（%d 首），已沿用本地完整名单（%d 首）核对", kind, remoteTrackCount, len(tracks))
			}
		} else {
			tracks = remote.Tracks
			if row.ArtistID == "" {
				if writeErr := a.writeSavedPlaylist(playlistID, remote.Name, tracks); writeErr != nil {
					return nil, writeErr
				}
			}
		}
	} else {
		var readErr error
		tracks, _, readErr = a.readSavedPlaylist(playlistID)
		if readErr != nil {
			return nil, readErr
		}
	}
	keyForTrack := trackKey
	if row.ArtistID != "" {
		keyForTrack = func(track playlistTrack) string { return strconv.FormatInt(track.NeteaseSongID, 10) }
	}
	seen := map[string]bool{}
	for _, key := range row.Seen {
		seen[key] = true
	}
	now := a.now()
	fresh := len(row.Seen) == 0 && row.LastChecked == ""
	if fresh && !row.IncludeExisting {
		keys := make([]string, 0, len(tracks))
		for _, track := range tracks {
			keys = append(keys, keyForTrack(track))
		}
		sort.Strings(keys)
		row.Seen = keys
		row.RetryMissing = make(map[string]string, len(keys))
		retryAt := now.Add(playlistSubscriptionMissingCooldown).UTC().Format(time.RFC3339)
		for _, key := range keys {
			if row.ArtistID != "" {
				row.RetryMissing[key] = artistSubscriptionBaseline
				continue
			}
			row.RetryMissing[key] = retryAt
		}
		row.LastChecked = now.UTC().Format(time.RFC3339)
		row.NextCheck = now.Add(time.Duration(row.IntervalHours) * time.Hour).UTC().Format(time.RFC3339)
		row.LastResult = fmt.Sprintf("已记录现有 %d 首，未创建任务", len(keys))
		if err := a.updateStoredSubscription(row); err != nil {
			return nil, err
		}
		if incompleteNotice != "" {
			row.LastResult = incompleteNotice + "；" + row.LastResult
			if err := a.updateStoredSubscription(row); err != nil {
				return nil, err
			}
		}
		return map[string]any{
			"ok": true, "subscription": row, "queued": 0, "job_ids": []string{}, "downloaded": false,
			"preserved": preservedFromLocal, "truncated": remoteTruncated, "preview": remotePreview,
			"remote_track_count": remoteTrackCount, "local_track_count": len(tracks), "message": row.LastResult,
		}, nil
	}
	retrySeenMissing := manual
	if !manual {
		if last, err := time.Parse(time.RFC3339, row.LastChecked); err == nil {
			retrySeenMissing = !now.Before(last.Add(time.Duration(row.IntervalHours) * time.Hour))
		}
	}
	if row.RetryMissing == nil {
		row.RetryMissing = map[string]string{}
	}
	if row.AlbumRetry == nil {
		row.AlbumRetry = map[string]string{}
	}
	library, err := a.loadPlaylistLibrary()
	if err != nil {
		return nil, err
	}
	var presence []bool
	if len(library.scanFiles) > 0 {
		library.useIndexSnapshot = true
		presenceCtx, presenceCancel := context.WithTimeout(a.lifecycleContext(), 60*time.Second)
		var err error
		presence, err = playlistPresenceForIndexSnapshotContext(presenceCtx, library, tracks)
		presenceCancel()
		if err != nil {
			return nil, err
		}
	}
	// 当远端返回完整名单时，顺手清理已从歌单移除曲目的旧冷却键，防止 subscriptions.json 持续膨胀。
	if !remoteTruncated && !remotePreview && !preservedFromLocal && len(tracks) > 0 {
		activeKeys := make(map[string]struct{}, len(tracks))
		for _, track := range tracks {
			activeKeys[keyForTrack(track)] = struct{}{}
		}
		for k := range row.RetryMissing {
			if _, ok := activeKeys[k]; !ok {
				delete(row.RetryMissing, k)
			}
		}
		for k := range row.AlbumRetry {
			if _, ok := activeKeys[k]; !ok {
				delete(row.AlbumRetry, k)
			}
		}
	}
	groups := map[string][]playlistTrack{}
	groupLabels := map[string]string{}
	order := []string{}
	queuedKeys := map[string]bool{}
	albumPending := map[string]bool{}
	newTracks, missingTracks, albumCompletionTracks := 0, 0, 0
	for i, track := range tracks {
		key := keyForTrack(track)
		if row.ArtistID != "" && !row.IncludeExisting && row.RetryMissing[key] == artistSubscriptionBaseline {
			continue
		}
		var present bool
		if presence != nil {
			present = presence[i]
		} else {
			present = library.hasPlaylistRow(track)
		}
		needsSubscription := !present || library.needsAlbumCompletion(track.Artist, normalizePlaylistAlbumTitle(track.Album), track.Title)
		if !needsSubscription {
			delete(row.RetryMissing, key)
			delete(row.AlbumRetry, key)
			continue
		}
		albumNeedsCompletion := present
		seenTrack := seen[key]
		if seenTrack && !albumNeedsCompletion {
			if !retrySeenMissing {
				continue
			}
			if !(manual && row.IncludeExisting) {
				if retryAt, err := time.Parse(time.RFC3339, row.RetryMissing[key]); err == nil && now.Before(retryAt) {
					continue
				}
			}
		}
		if albumNeedsCompletion {
			albumPending[key] = true
			if !manual {
				if retryAt, err := time.Parse(time.RFC3339, row.AlbumRetry[key]); err == nil && now.Before(retryAt) {
					continue
				}
			}
		}
		if queuedKeys[key] {
			continue
		}
		queuedKeys[key] = true
		groupKey, groupLabel := subscriptionTrackGroup(track)
		if _, ok := groups[groupKey]; !ok {
			// 不再按固定组数硬截断：大歌单必须完整排队，否则未入队曲目会在
			// NextCheck 被推后一整个周期后才再次有机会入队。
			order = append(order, groupKey)
			groupLabels[groupKey] = groupLabel
		}
		groups[groupKey] = append(groups[groupKey], track)
	}
	library.commitPresenceSnapshots()
	jobIDs := []string{}
	queuedTracks := 0
	var reusableCache *subscriptionReusableCache
	for _, groupKey := range order {
		members := groups[groupKey]
		album := groupLabels[groupKey]
		completeAlbum := false
		for _, member := range members {
			if albumPending[keyForTrack(member)] {
				completeAlbum = true
				break
			}
		}
		if reusableCache == nil {
			reusableCache = &subscriptionReusableCache{}
		}
		jobID, reusable, err := a.queueSubscriptionAlbumGroup(playlistID, groupKey, album, members, completeAlbum, reusableCache)
		if err != nil {
			sort.Strings(row.Seen)
			row.LastResult = "排队未完成：" + err.Error()
			_ = a.updateStoredSubscription(row)
			return nil, err
		}
		if reusable {
			continue
		}
		jobIDs = append(jobIDs, jobID)
		queuedTracks += len(members)
		for _, track := range members {
			key := keyForTrack(track)
			switch {
			case albumPending[key]:
				albumCompletionTracks++
			case seen[key]:
				missingTracks++
			default:
				newTracks++
			}
			if !seen[key] {
				row.Seen = append(row.Seen, key)
			}
			seen[key] = true
			row.RetryMissing[key] = now.Add(playlistSubscriptionMissingCooldown).UTC().Format(time.RFC3339)
			if albumPending[key] {
				row.AlbumRetry[key] = now.Add(playlistSubscriptionMissingCooldown).UTC().Format(time.RFC3339)
			} else {
				delete(row.AlbumRetry, key)
			}
		}
	}
	sort.Strings(row.Seen)
	if queuedTracks > 0 {
		row.LastResult = fmt.Sprintf("已排队：新增且未入库 %d 首，已见但仍未入库 %d 首，涉及补专的在库曲目 %d 首；尚未下载", newTracks, missingTracks, albumCompletionTracks)
	}
	row.LastChecked = a.now().UTC().Format(time.RFC3339)
	row.NextCheck = a.now().Add(time.Duration(row.IntervalHours) * time.Hour).UTC().Format(time.RFC3339)
	if queuedTracks == 0 {
		row.LastResult = "没有需要重新排队的曲目"
	}
	if incompleteNotice != "" {
		row.LastResult = incompleteNotice + "；" + row.LastResult
	}
	if err := a.updateStoredSubscription(row); err != nil {
		return nil, err
	}
	return map[string]any{
		"ok": true, "subscription": row, "queued": queuedTracks, "job_ids": jobIDs, "downloaded": false,
		"new_tracks": newTracks, "missing_tracks": missingTracks, "album_completion_tracks": albumCompletionTracks,
		"preserved": preservedFromLocal, "truncated": remoteTruncated, "preview": remotePreview,
		"remote_track_count": remoteTrackCount, "local_track_count": len(tracks), "message": row.LastResult,
	}, nil
}

func playlistTrackNeedsSubscription(library playlistLibraryIndex, track playlistTrack) bool {
	if !library.hasPlaylistRow(track) {
		return true
	}
	album := normalizePlaylistAlbumTitle(track.Album)
	return library.needsAlbumCompletion(track.Artist, album, track.Title)
}

func subscriptionBaseJobID(playlistID, groupKey string) string {
	sum := sha256.Sum256([]byte(playlistID + "\x00" + groupKey))
	return fmt.Sprintf("sub-%s-%s", playlistID, hex.EncodeToString(sum[:6]))
}

// resolveSubscriptionAlbumJobID 为同一订阅专辑分配可复用的任务 ID：
// 若该专辑已有在途任务，直接复用避免手动重复检查产生并行专辑任务；
// 若历史任务已进入终态，则基于 revision 分配新的替换 ID。
type subscriptionReusableCache struct {
	loaded bool
	byBase map[string]string
}

func (a *App) loadSubscriptionReusableIndex(cache *subscriptionReusableCache) error {
	if cache.loaded {
		return nil
	}
	cache.byBase = map[string]string{}
	var cursor []byte
	for {
		page, listErr := a.flows.List(cursor, 200)
		if listErr != nil {
			return listErr
		}
		for _, candidate := range page.Jobs {
			if candidate.CancelRequested || !playlistJobTargetReusable(candidate.Stage) {
				continue
			}
			if idx := strings.Index(candidate.ID, "-r-"); idx > 0 {
				base := candidate.ID[:idx]
				if _, exists := cache.byBase[base]; !exists {
					cache.byBase[base] = candidate.ID
				}
			}
		}
		if len(page.Next) == 0 {
			break
		}
		cursor = page.Next
	}
	cache.loaded = true
	return nil
}

// queueSubscriptionAlbumGroup 在同一把 playlist:<baseJobID> 锁内完成分配 ID、
// 写盘并创建任务，再取消旧任务族；创建失败时不会提前取消旧任务。
func (a *App) queueSubscriptionAlbumGroup(playlistID, groupKey, album string, members []playlistTrack, completeAlbum bool, cache *subscriptionReusableCache) (string, bool, error) {
	baseJobID := subscriptionBaseJobID(playlistID, groupKey)
	unlockBase := a.lockKey("playlist:" + baseJobID)
	defer unlockBase()
	jobID, reusable, replacing, err := a.resolveSubscriptionAlbumJobIDWithCacheLocked(playlistID, groupKey, cache)
	if err != nil || reusable {
		return jobID, reusable, err
	}
	if err := a.queueSubscriptionAlbum(jobID, playlistID, album, members, completeAlbum); err != nil {
		return "", false, err
	}
	if replacing {
		if err := a.supersedePlaylistFamilyExcept(baseJobID, jobID); err != nil {
			nowNS := a.now().UnixNano()
			if _, cancelErr := a.flows.Control(boundedReviewRequestID("cancel-replacement-"+jobID+"-"+strconv.FormatInt(nowNS, 10)), jobID, "cancel", nowNS); cancelErr != nil {
				return "", false, errors.Join(err, fmt.Errorf("撤销刚创建的替换任务 %s 失败: %w", jobID, cancelErr))
			}
			return "", false, err
		}
	}
	if cache != nil && cache.byBase != nil {
		cache.byBase[baseJobID] = jobID
	}
	return jobID, false, nil
}

func (a *App) resolveSubscriptionAlbumJobID(playlistID, groupKey string) (string, bool, error) {
	baseJobID := subscriptionBaseJobID(playlistID, groupKey)
	unlock := a.lockKey("playlist:" + baseJobID)
	defer unlock()
	jobID, reusable, _, err := a.resolveSubscriptionAlbumJobIDWithCacheLocked(playlistID, groupKey, &subscriptionReusableCache{})
	return jobID, reusable, err
}

func (a *App) resolveSubscriptionAlbumJobIDWithCache(playlistID, groupKey string, cache *subscriptionReusableCache) (string, bool, error) {
	baseJobID := subscriptionBaseJobID(playlistID, groupKey)
	unlock := a.lockKey("playlist:" + baseJobID)
	defer unlock()
	jobID, reusable, _, err := a.resolveSubscriptionAlbumJobIDWithCacheLocked(playlistID, groupKey, cache)
	return jobID, reusable, err
}

func (a *App) resolveSubscriptionAlbumJobIDWithCacheLocked(playlistID, groupKey string, cache *subscriptionReusableCache) (string, bool, bool, error) {
	baseJobID := subscriptionBaseJobID(playlistID, groupKey)
	existing, err := a.flows.Job(baseJobID)
	if err != nil {
		return "", false, false, err
	}
	if existing == nil {
		return baseJobID, false, false, nil
	}
	if !existing.CancelRequested && playlistJobTargetReusable(existing.Stage) {
		return baseJobID, true, false, nil
	}
	if cache != nil {
		if err := a.loadSubscriptionReusableIndex(cache); err != nil {
			return "", false, false, err
		}
		if reusableID, ok := cache.byBase[baseJobID]; ok {
			if err := a.supersedePlaylistFamilyExcept(baseJobID, reusableID); err != nil {
				return "", false, false, err
			}
			return reusableID, true, false, nil
		}
	}
	jobID, reused, err := a.replacementPlaylistJobID(baseJobID, existing.Revision)
	if err != nil {
		return "", false, false, err
	}
	if reused {
		// 复用上次已创建但旧任务取消未完成的替换任务：补齐取消旧任务族，避免新旧并行。
		if err := a.supersedePlaylistFamilyExcept(baseJobID, jobID); err != nil {
			return "", false, false, err
		}
		return jobID, true, false, nil
	}
	return jobID, false, true, nil
}

func (a *App) queueSubscriptionAlbum(jobID, playlistID, album string, tracks []playlistTrack, completeAlbum bool) error {
	if !workflow.ValidID(jobID) {
		return fmt.Errorf("订阅任务 ID 无效：%q", jobID)
	}
	encoded := encodeM3U(album, tracks)
	incoming := a.workPath("incoming")
	if err := os.MkdirAll(incoming, 0o755); err != nil {
		return err
	}
	if err := replaceFileAtomically(filepath.Join(incoming, playlistFileName(jobID)), encoded, 0o600); err != nil {
		return err
	}
	sites, err := a.loadSiteSettings()
	if err != nil {
		return err
	}
	streaming := false
	if settings, err := a.loadDownloadSettings(); err == nil {
		streaming = settings.StreamingEnabled
	}
	artist := ""
	if len(tracks) == 1 {
		artist = strings.TrimSpace(tracks[0].Artist)
	} else {
		artist = sharedSubscriptionArtist(tracks)
	}
	plan := SearchPlan{
		RootJobID: jobID, Scene: "playlist", Query: album, ExpectedTitle: album, ExpectedArtist: artist,
		EnabledSites: sites.EnabledSites, StreamingEnabled: streaming,
	}
	plan.TrackOnly = len(tracks) == 1 && !completeAlbum
	if len(tracks) == 1 {
		plan.PlaylistTrack = tracks[0].Title
		if seconds, parseErr := strconv.ParseFloat(strings.TrimSpace(tracks[0].Duration), 64); parseErr == nil && seconds > 0 {
			plan.ExpectedDuration = int(seconds + 0.5)
		}
	}
	if strings.HasPrefix(playlistID, "netease-") {
		albumID := int64(0)
		allSameAlbum, allHaveSongIDs := len(tracks) > 0, len(tracks) > 0
		for _, track := range tracks {
			if track.NeteaseSongID <= 0 {
				allHaveSongIDs = false
			}
			if track.NeteaseAlbumID <= 0 {
				// 首条或任意一条缺少专辑 ID 都不能视为同一专辑，否则会把混合
				// 专辑误判为同一张并生成错误的 album 身份证据。
				allSameAlbum = false
				continue
			}
			if albumID == 0 {
				albumID = track.NeteaseAlbumID
			} else if track.NeteaseAlbumID != albumID {
				allSameAlbum = false
			}
		}
		// NetEase origin controls fallback order, not tracker eligibility.
		// NeteaseOnly is reserved for an explicit user-selected exclusive
		// source; setting it here disabled every PT site before search.
		// A single playlist row can still represent an incomplete album. In
		// that case keep the album id and fetch the full tracklist; treating
		// it as track-only would skip as soon as the one requested track is
		// present and leave the album permanently incomplete.
		plan.NeteaseTrackOnly = len(tracks) == 1 && !completeAlbum
		if len(tracks) == 1 {
			plan.PlaylistTrack = tracks[0].Title
			if seconds, parseErr := strconv.ParseFloat(strings.TrimSpace(tracks[0].Duration), 64); parseErr == nil && seconds > 0 {
				plan.ExpectedDuration = int(seconds + 0.5)
			}
			plan.NeteaseSongID = tracks[0].NeteaseSongID
			plan.NeteaseAlbumID = tracks[0].NeteaseAlbumID
		} else if allSameAlbum {
			plan.NeteaseAlbumID = albumID
		}
		if allHaveSongIDs && (len(tracks) == 1 || allSameAlbum && albumID > 0) {
			identityPayload, _ := json.Marshal(tracks)
			plan.Identity = Identity{
				ID: evidenceID(jobID, 0, "playlist-identity"), Kind: "api", Source: "netease",
				SubjectID: fmt.Sprintf("netease:album:%d:%d", albumID, len(tracks)), TracklistVerified: true,
				IdentityConfirmed: true, Payload: string(identityPayload),
			}
		}
	}
	// 非网易云多曲订阅专辑没有平台 ID 时，若不带任何已确认身份证据，
	// identify 阶段会因缺少单曲证据停在 needs_review/metadata，永远无法进入
	// 专辑检索。这里用专辑行本身作为已确认证据，保留专辑检索路径。
	if len(tracks) > 1 && !plan.Identity.IdentityConfirmed {
		identityPayload, _ := json.Marshal(map[string]any{
			"source": "playlist", "artist": artist, "album": album,
			"tracks": tracks, "track_count": len(tracks),
		})
		plan.Identity = Identity{
			ID: evidenceID(jobID, 0, "playlist-identity"), Kind: "api", Source: "playlist",
			SubjectID:         fmt.Sprintf("playlist:album:%s:%s:%d", textnorm.Fold(artist), textnorm.Fold(album), len(tracks)),
			TracklistVerified: true, IdentityConfirmed: true, Payload: string(identityPayload),
		}
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	ids := make([]string, len(tracks))
	for i := range tracks {
		ids[i] = fmt.Sprintf("t%d", i+1)
	}
	label := album
	if len(label) > 500 {
		label = label[:500]
	}
	_, err = a.flows.Start(boundedReviewRequestID("start-"+jobID), workflow.Start{
		JobID: jobID, BatchID: jobID, Scene: "playlist", Stage: "identifying", Label: label,
		Priority: 10, SourceTrackIDs: ids, MatchedCount: uint64(len(ids)), Payload: raw,
		NowNS: a.now().UnixNano(),
	})
	if err != nil {
		_ = os.Remove(filepath.Join(incoming, playlistFileName(jobID)))
		return err
	}
	return nil
}

// findSavedPlaylistFile 定位已存歌单的实际 .m3u 文件：优先规范化 slug 文件名，
// 其次请求传入的原始文件名，最后遍历目录按规范化后同名或大小写不敏感匹配
// 旧版遗留的大写/未 slug 化文件（例如 youtube-PLABCDEF.m3u）。
func (a *App) findSavedPlaylistFile(id string) (string, error) {
	raw := strings.TrimSpace(id)
	slug := normalizeSubscriptionPlaylistID(raw)
	if !playlistSlugPattern.MatchString(slug) {
		return "", errors.New("歌单 ID 无效")
	}
	dir := a.savedPlaylistsDir()
	candidates := []string{filepath.Join(dir, slug+".m3u")}
	if raw != "" && raw != slug && filepath.Base(raw) == raw && raw != "." && raw != ".." && !strings.ContainsAny(raw, `/\`) {
		candidates = append(candidates, filepath.Join(dir, raw+".m3u"))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", errors.New("找不到该歌单")
	}
	caseInsensitiveMatch, normalizedMatch := "", ""
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".m3u") {
			continue
		}
		stem := strings.TrimSuffix(entry.Name(), ".m3u")
		if raw != "" && strings.EqualFold(stem, raw) {
			if caseInsensitiveMatch == "" {
				caseInsensitiveMatch = filepath.Join(dir, entry.Name())
			}
			continue
		}
		if normalizeSubscriptionPlaylistID(stem) == slug || strings.EqualFold(stem, slug) {
			if normalizedMatch == "" {
				normalizedMatch = filepath.Join(dir, entry.Name())
			}
		}
	}
	if caseInsensitiveMatch != "" {
		return caseInsensitiveMatch, nil
	}
	if normalizedMatch != "" {
		return normalizedMatch, nil
	}
	return "", errors.New("找不到该歌单")
}

func (a *App) readSavedPlaylist(id string) ([]playlistTrack, string, error) {
	path, err := a.findSavedPlaylistFile(id)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", errors.New("找不到该歌单")
	}
	tracks, name, err := parseM3U(data)
	if err != nil {
		return nil, "", err
	}
	return tracks, name, nil
}

func (a *App) updateStoredSubscription(row playlistSubscription) error {
	row.PlaylistID = normalizeSubscriptionPlaylistID(row.PlaylistID)
	return a.rewriteSubscription(row.PlaylistID, func(rows []playlistSubscription) ([]playlistSubscription, error) {
		for i := range rows {
			if rows[i].PlaylistID == row.PlaylistID {
				// 检查可能耗时较长；写回检查进度时保留期间用户修改的配置/暂停状态。
				latest := rows[i]
				merged := row
				merged.Name = latest.Name
				merged.IntervalHours = latest.IntervalHours
				merged.IncludeExisting = latest.IncludeExisting
				merged.Paused = latest.Paused
				merged.Platform = latest.Platform
				merged.RemoteID = latest.RemoteID
				merged.Storefront = latest.Storefront
				merged.ArtistID = latest.ArtistID
				merged.ChartPeriod = latest.ChartPeriod
				merged.Enabled = latest.Enabled
				rows[i] = merged
				return rows, nil
			}
		}
		return nil, errSubscriptionNotFound
	})
}

func sharedSubscriptionArtist(tracks []playlistTrack) string {
	artist := ""
	for _, track := range tracks {
		value := strings.TrimSpace(track.Artist)
		if value == "" {
			return ""
		}
		if artist == "" {
			artist = value
			continue
		}
		if !strings.EqualFold(artist, value) {
			return ""
		}
	}
	return artist
}

func (a *App) upsertStoredSubscription(row playlistSubscription) error {
	row.PlaylistID = normalizeSubscriptionPlaylistID(row.PlaylistID)
	return a.rewriteSubscription(row.PlaylistID, func(rows []playlistSubscription) ([]playlistSubscription, error) {
		for i := range rows {
			if rows[i].PlaylistID == row.PlaylistID {
				rows[i] = row
				return rows, nil
			}
		}
		return append(rows, row), nil
	})
}

func (a *App) updateSubscription(id string, edit func(*playlistSubscription)) (playlistSubscription, error) {
	id = normalizeSubscriptionPlaylistID(id)
	var updated playlistSubscription
	err := a.rewriteSubscription(id, func(rows []playlistSubscription) ([]playlistSubscription, error) {
		for i := range rows {
			if rows[i].PlaylistID == id {
				edit(&rows[i])
				updated = rows[i]
				return rows, nil
			}
		}
		return nil, errSubscriptionNotFound
	})
	return updated, err
}

func (a *App) rewriteSubscription(id string, edit func([]playlistSubscription) ([]playlistSubscription, error)) error {
	id = normalizeSubscriptionPlaylistID(id)
	a.mu.Lock()
	defer a.mu.Unlock()
	rows, err := a.loadSubscriptions()
	if err != nil {
		return err
	}
	rows, err = edit(rows)
	if err != nil {
		return err
	}
	return a.storeSubscriptions(rows)
}

var errSubscriptionNotFound = errors.New("找不到该订阅")

func writeSubscriptionError(w http.ResponseWriter, err error) {
	if errors.Is(err, errSubscriptionNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND"})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
}

func trackKey(track playlistTrack) string {
	return track.Artist + "\x00" + track.Album + "\x00" + track.Title
}

func subscriptionTrackGroup(track playlistTrack) (key, label string) {
	album := strings.TrimSpace(track.Album)
	artist := strings.TrimSpace(track.Artist)
	title := strings.TrimSpace(track.Title)
	albumID := strings.TrimSpace(track.AlbumID)
	year := strings.TrimSpace(track.Year)
	if track.NeteaseAlbumID > 0 {
		label = album
		if label == "" {
			label = artist + " - " + title
		}
		return fmt.Sprintf("netease-album:%d", track.NeteaseAlbumID), label
	}
	if albumID != "" {
		label = album
		if artist != "" && album != "" {
			label = artist + " — " + album
		} else if label == "" {
			label = artist + " - " + title
		}
		return "album-id\x00" + strings.ToLower(albumID), label
	}
	if album != "" && artist != "" {
		// 保留版本/括号差异与发行年份，避免同名不同发行版本（如普通版 vs Deluxe/Remastered 或不同年份重发）
		// 被折叠进同一个补专任务。
		editionKey := strings.Join(strings.Fields(strings.ToLower(album)), " ")
		groupKey := "album\x00" + editionKey + "\x00" + textnorm.Fold(artist)
		if year != "" {
			groupKey += "\x00" + year
		}
		return groupKey, artist + " — " + album
	}
	label = album
	if label == "" {
		label = artist + " - " + title
	}
	return "track\x00" + textnorm.Fold(artist) + "\x00" + textnorm.Fold(album) + "\x00" + textnorm.Fold(title), label
}
func subscriptionJobID(playlistID, album string, now time.Time, index int) string {
	sum := 0
	for _, r := range album {
		sum = (sum*33 + int(r)) % 100000000
	}
	return fmt.Sprintf("sub-%s-%d-%d-%08d", playlistID, now.UnixNano(), index, sum)
}

func subscriptionTrackMergeKey(track playlistTrack, artistSub bool) string {
	if artistSub && track.NeteaseSongID > 0 {
		return strconv.FormatInt(track.NeteaseSongID, 10)
	}
	return trackKey(track)
}

// mergeSubscriptionTracks 保留本地已确认完整名单中的全部曲目，并追加远端新出现但本地尚未收录的曲目。
func mergeSubscriptionTracks(local, remote []playlistTrack, artistSub bool) ([]playlistTrack, int) {
	seen := make(map[string]bool, len(local)+len(remote))
	merged := make([]playlistTrack, 0, len(local)+len(remote))
	for _, track := range local {
		merged = append(merged, track)
		if key := subscriptionTrackMergeKey(track, artistSub); key != "" {
			seen[key] = true
		}
	}
	added := 0
	for _, track := range remote {
		key := subscriptionTrackMergeKey(track, artistSub)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		merged = append(merged, track)
		added++
	}
	return merged, added
}

func (a *App) runSubscriptions(stop <-chan struct{}) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if !a.pipelinePaused() {
				a.runDueSubscriptions()
			}
		}
	}
}
