package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/cookies"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

// Public playlist reads follow the 0.4.31 domestic provider for the two
// platforms whose public metadata does not need a login. A saved cookie is
// attached only when its vault host is the platform host. Audio is never
// requested. A redirect is refused. base_url is accepted only for a loopback
// stand-in; an empty value uses the public origin.

var remotePlaylistID = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

type remotePlatform struct {
	Name   string
	Host   string
	Origin string
	Path   string
}

var remotePlatforms = map[string]remotePlatform{
	"qqmusic": {Name: "QQ 音乐", Host: "c.y.qq.com", Origin: "https://c.y.qq.com", Path: "/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg"},
	"kuwo":    {Name: "酷我音乐", Host: "m.kuwo.cn", Origin: "https://m.kuwo.cn", Path: "/newh5app/wapi/api/www/playlist/playListInfo"},
}

type remotePlaylist struct {
	Platform   string
	ID         string
	Name       string
	Storefront string
	Tracks     []playlistTrack
	Truncated  bool
	Preview    bool
}

func (a *App) fetchPlaylist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Platform   string `json:"platform"`
		PlaylistID string `json:"playlist_id"`
		BaseURL    string `json:"base_url"`
		Save       bool   `json:"save"`
		Subscribe  bool   `json:"subscribe"`
		Storefront string `json:"storefront,omitempty"`
		// Enqueue creates the playlist job that actually works through the
		// list. Saving the name list alone never produced a task, which is
		// why "歌单入库" looked like a no-op.
		Enqueue       bool   `json:"enqueue"`
		Mode          string `json:"mode"`
		IncludeTracks bool   `json:"include_tracks"`
		Priority      int    `json:"priority"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if body.Priority < 0 || body.Priority > 9999 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "优先级须为 1-9999"})
		return
	}
	// The field accepts a share link as well as a bare id: pasting the link
	// the platform gave the user is the normal case, and asking them to dig
	// the id out of it by hand is a pointless step. A complete link carries
	// stronger platform evidence than the form default, so infer it before
	// applying the bare-id default.
	body.Platform = strings.TrimSpace(body.Platform)
	storefront := strings.TrimSpace(body.Storefront)
	if strings.Contains(body.PlaylistID, "://") {
		found, locateErr := parsePlaylistLocator(body.PlaylistID, "auto")
		if locateErr != nil || len(found) != 1 || found[0].PlaylistID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "这个链接里没有可用的歌单 ID"})
			return
		}
		if body.Platform != "" && body.Platform != "auto" && body.Platform != found[0].Platform {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "歌单域名与所选平台不匹配"})
			return
		}
		if found[0].Platform == "applemusic" {
			if strings.TrimSpace(found[0].Storefront) != "" {
				storefront = found[0].Storefront
			} else {
				storefront = appleMusicStorefrontFromURL(body.PlaylistID)
			}
		}
		body.Platform = found[0].Platform
		body.PlaylistID = found[0].PlaylistID
	}
	if body.Platform == "" {
		body.Platform = "netease"
	}
	remote, err := a.fetchRemotePlaylistWithStorefront(r.Context(), body.Platform, body.PlaylistID, storefront, body.BaseURL, strings.TrimSpace(body.BaseURL) == "")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "PLAYLIST_UNAVAILABLE", "error": err.Error(), "downloaded": false})
		return
	}
	complete := !remote.Truncated && !remote.Preview
	remoteTrackCount := len(remote.Tracks)
	canonical := remote
	canonicalReused := false
	mergedFromRemote := 0
	slug := ""
	if body.Save || body.Subscribe || body.Enqueue {
		slug = playlistSlug(body.Platform + "-" + body.PlaylistID)
	}
	// 绝不拿空的远端曲目覆盖本地已有的非空名单；把它当作不完整远端走下面的
	// 复用逻辑，保留本地完整名单与订阅基准。
	if complete && len(remote.Tracks) == 0 && slug != "" {
		if localTracks, _, readErr := a.readSavedPlaylist(slug); readErr == nil && len(localTracks) > 0 {
			complete = false
		}
	}
	// A partial remote response must not overwrite a complete saved list. It
	// can still drive the same ingestion task from that list: blocking behind
	// a permanently truncated public response is less useful than preserving
	// the canonical rows we already have and retrying the remote refresh later.
	// 远端截断时合并其新增曲目到本地完整名单，而不是直接丢弃远端新增。
	if !complete && slug != "" {
		tracks, savedName, readErr := a.readSavedPlaylist(slug)
		if readErr == nil && len(tracks) > 0 && len(tracks) > remoteTrackCount {
			merged, added := mergeSubscriptionTracks(tracks, remote.Tracks, false)
			canonical.Tracks = merged
			if savedName != "" {
				canonical.Name = savedName
			}
			canonicalReused = true
			mergedFromRemote = added
			if added > 0 && (body.Save || body.Subscribe || body.Enqueue) {
				if err = a.writeSavedPlaylist(slug, canonical.Name, merged); err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "PLAYLIST_UNAVAILABLE", "downloaded": false})
					return
				}
			}
		}
	}
	if complete && (body.Save || body.Subscribe || body.Enqueue) {
		if err = a.writeSavedPlaylist(slug, remote.Name, remote.Tracks); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "PLAYLIST_UNAVAILABLE", "downloaded": false})
			return
		}
	}
	if (complete || canonicalReused) && body.Subscribe && slug != "" {
		if err = a.rememberRemoteSubscription(slug, canonical); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE", "downloaded": false})
			return
		}
	}
	jobID := ""
	if (complete || canonicalReused) && body.Enqueue && slug != "" {
		jobID, err = a.startPlaylistJob(slug, canonical, body.Mode, body.Priority)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "PLAYLIST_JOB_UNAVAILABLE", "error": "歌单已读取，但没有创建任务：" + err.Error()})
			return
		}
	}
	note := "只读取了公开曲目名单。没有下载音频，也没有写入音乐库。"
	if jobID != "" {
		note = "已创建歌单入库任务（" + jobID + "），共 " + strconv.Itoa(len(canonical.Tracks)) + " 首；任务在识别阶段，不会立刻下载。"
	}
	if canonicalReused {
		note = "远端只返回 " + strconv.Itoa(remoteTrackCount) + " 首可能不完整的名单；已复用本地完整的 " + strconv.Itoa(len(canonical.Tracks)) + " 首名单。"
		if mergedFromRemote > 0 {
			note = "远端只返回 " + strconv.Itoa(remoteTrackCount) + " 首可能不完整的名单；已合并新增 " + strconv.Itoa(mergedFromRemote) + " 首至本地名单（共 " + strconv.Itoa(len(canonical.Tracks)) + " 首）。"
		}
		if jobID != "" {
			note += "已创建歌单入库任务（" + jobID + "）。"
		}
	} else if remote.Preview {
		note = "只读取了公开嵌入清单，不保证完整。没有下载音频，也没有写入音乐库。"
	} else if remote.Truncated {
		note = "这份名单可能不完整，且没有可复用的完整本地名单。没有下载音频，也没有写入音乐库。"
	}
	resp := map[string]any{
		"ok": true, "platform": remote.Platform, "playlist_id": slug, "remote_id": remote.ID,
		"name": canonical.Name, "track_count": len(canonical.Tracks), "remote_track_count": remoteTrackCount,
		"canonical_reused": canonicalReused, "truncated": remote.Truncated,
		"preview": remote.Preview, "downloaded": false, "imported": false, "note": note, "job_id": jobID,
	}
	if body.IncludeTracks {
		resp["tracks"] = formatPlaylistFetchTracks(canonical.Tracks)
	}
	writeJSON(w, http.StatusOK, resp)
}

type playlistFetchTrack struct {
	Title          string `json:"title"`
	Artist         string `json:"artist"`
	Album          string `json:"album,omitempty"`
	AlbumID        string `json:"album_id,omitempty"`
	Year           string `json:"year,omitempty"`
	DurationMS     int64  `json:"duration_ms,omitempty"`
	NeteaseSongID  int64  `json:"netease_song_id,omitempty"`
	NeteaseAlbumID int64  `json:"netease_album_id,omitempty"`
}

func formatPlaylistFetchTracks(tracks []playlistTrack) []playlistFetchTrack {
	out := make([]playlistFetchTrack, 0, len(tracks))
	for _, tr := range tracks {
		var durationMS int64
		if sec, err := strconv.ParseFloat(strings.TrimSpace(tr.Duration), 64); err == nil && sec > 0 {
			durationMS = int64(math.Round(sec * 1000))
		}
		out = append(out, playlistFetchTrack{
			Title:          tr.Title,
			Artist:         tr.Artist,
			Album:          tr.Album,
			AlbumID:        tr.AlbumID,
			Year:           tr.Year,
			DurationMS:     durationMS,
			NeteaseSongID:  tr.NeteaseSongID,
			NeteaseAlbumID: tr.NeteaseAlbumID,
		})
	}
	return out
}

func (a *App) fetchRemotePlaylist(ctx context.Context, platform, id, base string) (remotePlaylist, error) {
	allowVault := strings.TrimSpace(base) == "" || (a.playlistBase(platform) != "" && strings.TrimRight(strings.TrimSpace(base), "/") == strings.TrimRight(a.playlistBase(platform), "/"))
	return a.fetchRemotePlaylistWithCredentials(ctx, platform, id, base, allowVault)
}

func (a *App) fetchRemotePlaylistWithCredentials(ctx context.Context, platform, id, base string, allowVault bool) (remotePlaylist, error) {
	return a.fetchRemotePlaylistWithStorefront(ctx, platform, id, "", base, allowVault)
}

func (a *App) fetchRemotePlaylistWithStorefront(ctx context.Context, platform, id, storefront, base string, allowVault bool) (remotePlaylist, error) {
	if platform == "applemusic" && strings.Contains(id, "://") {
		found, locateErr := parsePlaylistLocator(id, "applemusic")
		if locateErr != nil || len(found) != 1 || found[0].PlaylistID == "" {
			return remotePlaylist{}, errors.New("歌单平台或 ID 不符合旧版只读接口")
		}
		if strings.TrimSpace(storefront) == "" {
			if strings.TrimSpace(found[0].Storefront) != "" {
				storefront = found[0].Storefront
			} else {
				storefront = appleMusicStorefrontFromURL(id)
			}
		}
		id = found[0].PlaylistID
	}
	spec, ok := remotePlatforms[platform]
	if !ok || !remoteIDOK(platform, id) {
		return remotePlaylist{}, errors.New("歌单平台或 ID 不符合旧版只读接口")
	}
	if platform == "applemusic" {
		storefront = normalizeAppleMusicStorefront(storefront)
		spec.Path = appleMusicPlaylistPath(storefront)
	} else {
		storefront = ""
	}
	origin := spec.Origin
	if strings.TrimSpace(base) == "" {
		base = a.playlistBase(platform)
	}
	if strings.TrimSpace(base) != "" {
		if !loopbackURL(base) {
			return remotePlaylist{}, errors.New("歌单测试地址只能指向本机")
		}
		origin = strings.TrimRight(base, "/")
	}
	// Vault 凭据绑定官方平台 host：请求地址被覆盖时绝不附带 Vault 凭据，
	// 仅允许不携带凭据的公开读取（进程内 playlistBases 测试 seam 例外，生产为 nil）。
	if allowVault && origin != spec.Origin {
		seam := a.playlistBase(platform)
		if seam == "" || origin != strings.TrimRight(seam, "/") {
			allowVault = false
		}
	}
	var header, bearer string
	if allowVault {
		var err error
		header, bearer, err = a.playlistAuth(platform, spec.Host)
		if err != nil && platform != "applemusic" {
			return remotePlaylist{}, err
		}
		if err != nil {
			// Apple Music 凭据缺失或不可读时仍可直接读取公开歌单页面。
			header, bearer = "", ""
		}
		if platform == "netease" && strings.TrimSpace(header) == "" {
			// The signed-in NetEase cookie lives under the streaming credential.
			// Older profiles did not duplicate it into playlist-sources, so a
			// private liked playlist otherwise looked "not public" on recovery.
			header = a.neteaseCookie()
		}
	}
	if platform == "youtube" && header == "" && bearer == "" && !loopbackURL(origin) {
		return remotePlaylist{}, errors.New("YouTube 需要用户自己的 API Key，不会改去读取网页")
	}
	if platform == "netease" {
		remote, fetchErr := a.fetchNetease(ctx, spec, origin, id, header, bearer)
		if fetchErr == nil {
			return remote, nil
		}
		if allowVault {
			fallback := a.neteaseCookie()
			if fallback != "" && fallback != header {
				// playlist-sources may still point at an older credential. A
				// signed-in streaming cookie is the same account and can read the
				// selected liked playlist without weakening public-playlist reads.
				return a.fetchNetease(ctx, spec, origin, id, fallback, bearer)
			}
		}
		return remote, fetchErr
	}
	if platform == "kugou" && (strings.HasPrefix(id, "collection_") || strings.HasPrefix(id, "gcid_")) {
		return a.fetchKugouList(ctx, origin, id)
	}
	if platform == "spotify" && header == "" && bearer == "" {
		return a.fetchSpotifyEmbed(ctx, origin, id)
	}
	if platform == "applemusic" {
		return a.fetchAppleMusicWithCredentials(ctx, spec, origin, storefront, id, header, bearer)
	}
	remote, err := a.fetchPaged(ctx, spec, platform, origin, id, header, bearer)
	if err != nil && platform == "spotify" {
		embedded, embedErr := a.fetchSpotifyEmbed(ctx, origin, id)
		if embedErr == nil {
			embedded.Preview = true
			return embedded, nil
		}
	}
	return remote, err
}

func (a *App) fetchAppleMusicWithCredentials(ctx context.Context, spec remotePlatform, origin, storefront, id, header, bearer string) (remotePlaylist, error) {
	if header == "" && bearer == "" {
		return a.fetchAppleMusicWeb(ctx, origin, storefront, id)
	}
	remote, err := a.fetchPaged(ctx, spec, "applemusic", origin, id, header, bearer)
	if err == nil {
		remote.Storefront = storefront
		return remote, nil
	}
	webRemote, webErr := a.fetchAppleMusicWeb(ctx, origin, storefront, id)
	if webErr == nil {
		return webRemote, nil
	}
	return remotePlaylist{}, fmt.Errorf("Apple Music 官方接口不可用（%v），公开页面回退也失败：%v", err, webErr)
}

func (a *App) playlistBase(platform string) string {
	if a.playlistBases == nil {
		return ""
	}
	return a.playlistBases[platform]
}

type playlistSourceEntry struct {
	CredentialRef string `json:"credential_ref"`
	Timeout       int    `json:"timeout,omitempty"`
}

func (a *App) loadPlaylistSources() (map[string]playlistSourceEntry, bool, error) {
	var raw map[string]json.RawMessage
	found, err := a.loadJSONSetting([]byte("app/settings/playlist-sources"), &raw)
	if err != nil || !found {
		return nil, found, err
	}
	cleaned := make(map[string]playlistSourceEntry, len(raw))
	dirty := false
	for k, v := range raw {
		var entry playlistSourceEntry
		if unmarshalErr := json.Unmarshal(v, &entry); unmarshalErr != nil {
			// 旧版 configmigrate 曾将整数 updated_ns 写入同一 map，导致强类型反序列化失败。
			// 跳过非法条目并在读取时就地自愈。
			dirty = true
			continue
		}
		cleaned[k] = entry
	}
	if dirty {
		_ = a.casMutateJSON([]byte("app/settings/playlist-sources"), func(found bool, rawBytes []byte) ([]byte, error) {
			if !found || len(rawBytes) == 0 {
				return nil, nil
			}
			var latest map[string]json.RawMessage
			if err := json.Unmarshal(rawBytes, &latest); err != nil {
				return rawBytes, nil
			}
			cleaned := make(map[string]playlistSourceEntry, len(latest))
			for k, v := range latest {
				var entry playlistSourceEntry
				if json.Unmarshal(v, &entry) == nil {
					cleaned[k] = entry
				}
			}
			return json.Marshal(cleaned)
		})
	}
	return cleaned, true, nil
}

func (a *App) playlistAuth(platform, host string) (string, string, error) {
	cookie, err := a.playlistCookie(platform, host)
	if err == nil || !strings.Contains(err.Error(), "无法读取") {
		return cookie, "", err
	}
	if platform != "spotify" && platform != "applemusic" && platform != "youtube" {
		return "", "", err
	}
	saved, found, loadErr := a.loadPlaylistSources()
	if loadErr != nil || !found || a.vault == nil {
		return "", "", err
	}
	raw, ok, getErr := a.vault.Get(strings.TrimSpace(saved[platform].CredentialRef), host)
	if getErr != nil || !ok {
		return "", "", err
	}
	token := strings.TrimSpace(raw)
	if token == "" || strings.ContainsAny(token, "\r\n {}=") {
		return "", "", err
	}
	return "", token, nil
}

func (a *App) playlistCookie(platform, host string) (string, error) {
	saved, found, err := a.loadPlaylistSources()
	if err != nil || !found {
		return "", err
	}
	ref := strings.TrimSpace(saved[platform].CredentialRef)
	if ref == "" || a.vault == nil {
		return "", nil
	}
	raw, ok, err := a.vault.Get(ref, host)
	if err != nil || !ok || raw == "" {
		return "", errors.New("歌单 Cookie 未配置或不适用于该平台")
	}
	parsed, err := cookies.Unmarshal(raw)
	if err != nil {
		return "", errors.New("歌单 Cookie 无法读取")
	}
	header, err := cookies.Header(parsed, "/", a.now())
	if err != nil || header == "" {
		return "", errors.New("歌单 Cookie 无法用于这个请求")
	}
	return header, nil
}

func remoteIDOK(platform, id string) bool {
	pattern := remoteIDPatterns[platform]
	if pattern == nil {
		pattern = remotePlaylistID
	}
	return pattern.MatchString(id)
}

func (a *App) readPlaylistPage(ctx context.Context, spec remotePlatform, origin, id string, page int, cookie, bearer string) ([]byte, error) {
	return a.readPlaylistPageWithToken(ctx, spec, origin, id, page, "", cookie, bearer)
}

func (a *App) readPlaylistPageWithToken(ctx context.Context, spec remotePlatform, origin, id string, page int, pageToken, cookie, bearer string) ([]byte, error) {
	request, err := playlistPageRequestWithToken(ctx, spec, origin, id, page, pageToken)
	if err != nil {
		return nil, errors.New("歌单地址无效")
	}
	if request.Method == http.MethodPost && request.Header.Get("Content-Type") == "" {
		request.Header.Set("Content-Type", "application/json")
	}
	body, err := a.playlistDo(request, spec.Name, cookie, bearer)
	if err != nil {
		return nil, err
	}
	return body, nil
}

func decodePlaylistPage(platform, id string, payload []byte) ([]playlistTrack, string, int, error) {
	var decoded map[string]any
	if json.Unmarshal(payload, &decoded) != nil {
		return nil, "", 0, errors.New("歌单响应不是 JSON")
	}
	if extra, name, total, ok, err := decodeExtraPlaylist(platform, id, decoded); ok || err != nil {
		return extra, name, total, err
	}
	if platform == "qqmusic" {
		if code, _ := decoded["code"].(float64); code != 0 {
			return nil, "", 0, errors.New("QQ 音乐歌单未公开或需要登录")
		}
		list, _ := decoded["cdlist"].([]any)
		if len(list) == 0 {
			return nil, "", 0, errors.New("QQ 音乐歌单不存在或未公开")
		}
		meta, _ := list[0].(map[string]any)
		if meta == nil || !sameRemoteID(meta["disstid"], id) && meta["disstid"] != nil {
			return nil, "", 0, errors.New("QQ 音乐返回了其他歌单")
		}
		return playlistRows(meta["songlist"], "name", "singer", "albumname", "interval"), textField(meta["dissname"]), intField(meta["songnum"]), nil
	}
	if code, _ := decoded["code"].(float64); code != 200 {
		return nil, "", 0, errors.New("酷我歌单未公开或需要登录")
	}
	meta, _ := decoded["data"].(map[string]any)
	if meta == nil || !sameRemoteID(meta["id"], id) && meta["id"] != nil {
		return nil, "", 0, errors.New("酷我返回了其他歌单")
	}
	return playlistRows(meta["musicList"], "name", "artist", "album", "duration"), textField(meta["name"]), intField(meta["total"]), nil
}

func playlistRows(raw any, titleKey, artistKey, albumKey, durationKey string) []playlistTrack {
	items, _ := raw.([]any)
	var tracks []playlistTrack
	for _, item := range items {
		row, _ := item.(map[string]any)
		if row == nil {
			continue
		}
		title := textField(row[titleKey])
		if title == "" {
			title = textField(row["songname"])
		}
		if title == "" {
			continue
		}
		artist := artistField(row[artistKey])
		album := textField(row[albumKey])
		if album == "" {
			if albumObj, _ := row["album"].(map[string]any); albumObj != nil {
				album = textField(albumObj["name"])
			}
		}
		tracks = append(tracks, playlistTrack{Title: title, Artist: artist, Album: album, Duration: strconv.Itoa(intField(row[durationKey]))})
	}
	return tracks
}

func artistField(raw any) string {
	switch value := raw.(type) {
	case string:
		return textField(value)
	case []any:
		var names []string
		for _, item := range value {
			switch artist := item.(type) {
			case string:
				if textField(artist) != "" {
					names = append(names, textField(artist))
				}
			case map[string]any:
				if name := textField(artist["name"]); name != "" {
					names = append(names, name)
				}
			}
		}
		return strings.Join(names, " / ")
	default:
		return ""
	}
}

func textField(raw any) string {
	text, _ := raw.(string)
	text = strings.TrimSpace(text)
	if len([]rune(text)) > 500 {
		text = string([]rune(text)[:500])
	}
	return text
}

func intField(raw any) int {
	switch value := raw.(type) {
	case float64:
		if value > 0 && value < 1_000_000 {
			return int(value)
		}
	case string:
		parsed, err := strconv.Atoi(value)
		if err == nil && parsed > 0 && parsed < 1_000_000 {
			return parsed
		}
	}
	return 0
}

func sameRemoteID(raw any, id string) bool {
	switch value := raw.(type) {
	case string:
		return value == id
	case float64:
		return strconv.FormatInt(int64(value), 10) == id
	default:
		return false
	}
}

func (a *App) writeSavedPlaylist(slug, name string, tracks []playlistTrack) error {
	// 旧订阅 ID 可能含大写/非法字符，按统一规则规范化后再写入文件。
	slug = normalizeSubscriptionPlaylistID(slug)
	if !playlistSlugPattern.MatchString(slug) {
		return errors.New("歌单名称无法保存")
	}
	// 与未入库曲目后台入库后的位置回填共用同一把歌单文件锁，
	// 避免订阅刷新覆盖/回填同时写同一 M3U。
	unlock := a.lockKey("playlist-file:" + slug)
	defer unlock()
	if len(tracks) == 0 {
		if existing, _, readErr := a.readSavedPlaylist(slug); readErr == nil && len(existing) > 0 {
			return errors.New("远端歌单为空，拒绝覆盖本地非空歌单")
		}
	}
	dir := a.savedPlaylistsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return replaceFileAtomically(filepath.Join(dir, slug+".m3u"), encodeM3U(name, tracks), 0o644)
}

// startPlaylistJob turns a fetched playlist into one workflow job. The job
// walks the list in the fallback stage: it reads incoming/playlist-<job>.m3u,
// records the tracklist as evidence and stops in needs_review, because the
// per-track download decisions are not this stage's to make.
func (a *App) startPlaylistJob(slug string, remote remotePlaylist, mode string, priority int) (string, error) {
	if priority <= 0 {
		priority = workflowPriorityDefault
	}
	jobID := "pl-" + slug + "-" + strconv.FormatInt(a.now().UnixNano(), 36)
	if err := os.MkdirAll(a.workPath("incoming"), 0o700); err != nil {
		return "", err
	}
	dir, err := resolveInDir(a.workDir(), "incoming")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := replaceFileAtomically(filepath.Join(dir, playlistFileName(jobID)), encodeM3U(remote.Name, remote.Tracks), 0o600); err != nil {
		return "", err
	}
	sites := []string{}
	if settings, loadErr := a.loadSiteSettings(); loadErr == nil {
		sites = settings.EnabledSites
	}
	plan := SearchPlan{
		RootJobID: jobID, Scene: "playlist", PlaylistImport: true, PlaylistMode: mode,
		Query: remote.Name, ExpectedTitle: remote.Name,
		EnabledSites: sites, StreamingEnabled: true,
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return "", err
	}
	ids := make([]string, 0, len(remote.Tracks))
	for i := range remote.Tracks {
		if len(ids) >= maxPlaylistTracks {
			break
		}
		ids = append(ids, "track-"+strconv.Itoa(i+1))
	}
	if _, err := a.flows.Start(boundedReviewRequestID("start-"+jobID), workflow.Start{
		JobID: jobID, BatchID: jobID, Scene: "playlist", Stage: "identifying", Label: remote.Name,
		Priority: priority, SourceTrackIDs: ids, MatchedCount: uint64(len(ids)), Payload: raw, NowNS: a.now().UnixNano(),
	}); err != nil {
		_ = os.Remove(filepath.Join(dir, playlistFileName(jobID)))
		return "", err
	}
	return jobID, nil
}

func (a *App) rememberRemoteSubscription(slug string, remote remotePlaylist) error {
	slug = normalizeSubscriptionPlaylistID(slug)
	a.mu.Lock()
	defer a.mu.Unlock()
	rows, err := a.loadSubscriptions()
	if err != nil {
		return err
	}
	storefront := ""
	if remote.Platform == "applemusic" {
		storefront = normalizeAppleMusicStorefront(remote.Storefront)
	}
	row := playlistSubscription{
		PlaylistID: slug, Name: remote.Name, IntervalHours: 24, Platform: remote.Platform, RemoteID: remote.ID, Storefront: storefront,
		NextCheck: a.now().Add(24 * time.Hour).UTC().Format(time.RFC3339), LastResult: "已订阅公开歌单，尚未检查",
	}
	replaced := false
	for i := range rows {
		if rows[i].PlaylistID != slug {
			continue
		}
		rows[i].Name = remote.Name
		rows[i].Platform = remote.Platform
		rows[i].RemoteID = remote.ID
		rows[i].Storefront = storefront
		replaced = true
	}
	if !replaced {
		rows = append(rows, row)
	}
	return a.storeSubscriptions(rows)
}
