package musicservers

// 歌单同步：把 MusicOps 保存歌单的曲目顺序写回已配置的 Plex / Navidrome。
// 只由调用方在服务器已启用且凭据可用时调用；任何失败都返回错误由调用方
// 记录日志，不影响本地歌单与入库结果。未配置或未启用时不会发起请求。

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/textnorm"
)

// ErrPlaylistMatchEmpty 表示歌单本身非空，但所有曲目在远端服务器上均未匹配到；
// 此时严禁清空远端已有歌单，防止服务器尚未扫库完成时误删用户歌单。
var ErrPlaylistMatchEmpty = errors.New("musicservers: none of the playlist tracks matched on server")

// ErrPlaylistShrink 表示按名匹配结果相对传入曲目大幅退化，且会显著截断远端
// 已有歌单；此时跳过整体重写，防止远端扫描中/检索抖动把完整歌单截断。
var ErrPlaylistShrink = errors.New("musicservers: refusing to shrink the existing playlist on degraded matches")

// PlaylistTrack 是同步到音乐服务器的一条歌单曲目身份。
type PlaylistTrack struct {
	Artist string `json:"artist"`
	Title  string `json:"title"`
	Album  string `json:"album,omitempty"`
}

func playlistMatchText(value string) string {
	if folded := textnorm.Fold(value); folded != "" {
		return folded
	}
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(value)), " "))
}

func playlistTextMatches(left, right string) bool {
	a, b := playlistMatchText(left), playlistMatchText(right)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return strings.Contains(a, b) || strings.Contains(b, a)
}

func playlistArtistMatches(left, right string) bool {
	if artistnorm.Same(left, right) {
		return true
	}
	return playlistTextMatches(left, right)
}

// plexPlaylistRequest 发送一次 Plex 请求；不跟随重定向，错误不携带令牌。
func plexPlaylistRequest(ctx context.Context, method, endpoint, token string, limit int64) ([]byte, http.Header, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("musicservers: build Plex request: %w: %w", ErrInvalidInput, err)
	}
	req.Header.Set("X-Plex-Token", token)
	req.Header.Set("Accept", "application/xml")
	client := &http.Client{
		Timeout: requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) && urlErr.Err != nil {
			err = urlErr.Err
		}
		return nil, nil, 0, fmt.Errorf("musicservers: Plex request failed: %w: %w", ErrNetwork, err)
	}
	defer resp.Body.Close()
	reader := io.Reader(resp.Body)
	if limit > 0 {
		reader = io.LimitReader(resp.Body, limit+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, nil, resp.StatusCode, fmt.Errorf("musicservers: read Plex response: %w: %w", ErrNetwork, err)
	}
	if limit > 0 && int64(len(body)) > limit {
		return nil, resp.Header, resp.StatusCode, fmt.Errorf("musicservers: Plex response is too large: %w", ErrInvalidPayload)
	}
	return body, resp.Header, resp.StatusCode, nil
}

func plexPlaylistStatus(status int, action string) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("musicservers: Plex token is invalid or lacks permission: %w", ErrAuthFailed)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("musicservers: Plex rejected the %s request (status %d): %w", action, status, ErrAccessBlocked)
	}
	return nil
}

type plexPlaylistEntry struct {
	RatingKey string `xml:"ratingKey,attr"`
	Title     string `xml:"title,attr"`
}

type plexTrackEntry struct {
	RatingKey      string `xml:"ratingKey,attr"`
	Title          string `xml:"title,attr"`
	Artist         string `xml:"grandparentTitle,attr"`
	Album          string `xml:"parentTitle,attr"`
	PlaylistItemID string `xml:"playlistItemID,attr"`
}

type plexRootContainer struct {
	XMLName           xml.Name            `xml:"MediaContainer"`
	MachineIdentifier string              `xml:"machineIdentifier,attr"`
	Playlists         []plexPlaylistEntry `xml:"Playlist"`
	Tracks            []plexTrackEntry    `xml:"Track"`
}

func decodePlexRoot(body []byte, out *plexRootContainer) error {
	if len(bytes.TrimSpace(body)) == 0 || bytes.Contains(bytes.ToUpper(body), []byte("<!DOCTYPE")) {
		return fmt.Errorf("musicservers: Plex returned an invalid playlist response: %w", ErrInvalidPayload)
	}
	dec := xml.NewDecoder(bytes.NewReader(body))
	for {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("musicservers: Plex returned an invalid playlist response: %w: %w", ErrInvalidPayload, err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if start.Name.Local != "MediaContainer" {
			return fmt.Errorf("musicservers: Plex returned an invalid playlist response: %w", ErrInvalidPayload)
		}
		if err := dec.DecodeElement(out, &start); err != nil {
			return fmt.Errorf("musicservers: Plex returned an invalid playlist response: %w: %w", ErrInvalidPayload, err)
		}
		return nil
	}
}

func plexPlaylists(ctx context.Context, baseURL, token string) ([]plexPlaylistEntry, error) {
	body, _, status, err := plexPlaylistRequest(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/playlists", token, plexMaxResponseBytes)
	if err != nil {
		return nil, err
	}
	if err := plexPlaylistStatus(status, "playlist list"); err != nil {
		return nil, err
	}
	var root plexRootContainer
	if err := decodePlexRoot(body, &root); err != nil {
		return nil, err
	}
	return root.Playlists, nil
}

func plexSearchTrack(ctx context.Context, baseURL, token string, track PlaylistTrack) (string, bool, error) {
	query := strings.TrimSpace(strings.TrimSpace(track.Artist) + " " + strings.TrimSpace(track.Title))
	if query == "" {
		return "", false, nil
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/library/search?query=" + url.QueryEscape(query) + "&type=10&limit=10"
	body, _, status, err := plexPlaylistRequest(ctx, http.MethodGet, endpoint, token, plexMaxResponseBytes)
	if err != nil {
		return "", false, err
	}
	if err := plexPlaylistStatus(status, "library search"); err != nil {
		return "", false, err
	}
	var root plexRootContainer
	if err := decodePlexRoot(body, &root); err != nil {
		return "", false, err
	}
	bestKey, bestScore := "", -1
	wantTitle := playlistMatchText(track.Title)
	for _, row := range root.Tracks {
		if row.RatingKey == "" || wantTitle == "" || playlistMatchText(row.Title) != wantTitle {
			continue
		}
		score := 2
		if strings.TrimSpace(track.Artist) != "" {
			if !playlistArtistMatches(track.Artist, row.Artist) {
				continue
			}
			score += 2
		}
		if strings.TrimSpace(track.Album) != "" && playlistTextMatches(track.Album, row.Album) {
			score++
		}
		if score > bestScore {
			bestKey, bestScore = row.RatingKey, score
		}
	}
	return bestKey, bestKey != "", nil
}

func plexMachineIdentifier(ctx context.Context, baseURL, token string) string {
	base := strings.TrimRight(baseURL, "/")
	for _, path := range []string{"/", "/identity"} {
		body, _, status, err := plexPlaylistRequest(ctx, http.MethodGet, base+path, token, plexMaxResponseBytes)
		if err != nil || plexPlaylistStatus(status, "identity read") != nil {
			continue
		}
		var root plexRootContainer
		if err := decodePlexRoot(body, &root); err != nil {
			continue
		}
		if id := strings.TrimSpace(root.MachineIdentifier); id != "" {
			return id
		}
	}
	return ""
}

func plexMetadataURI(machineID string, keys ...string) string {
	joined := strings.Join(keys, ",")
	if machineID != "" {
		return "server://" + machineID + "/com.plexapp.plugins.library/library/metadata/" + joined
	}
	return "library://metadata/" + joined
}

func plexEncodeQuery(params url.Values) string {
	return strings.ReplaceAll(params.Encode(), "+", "%20")
}

func plexPlaylistItems(ctx context.Context, baseURL, token, playlistID string) ([]plexTrackEntry, error) {
	endpoint := strings.TrimRight(baseURL, "/") + "/playlists/" + url.PathEscape(playlistID) + "/items"
	body, _, status, err := plexPlaylistRequest(ctx, http.MethodGet, endpoint, token, plexMaxResponseBytes)
	if err != nil {
		return nil, err
	}
	if err := plexPlaylistStatus(status, "playlist items read"); err != nil {
		return nil, err
	}
	var root plexRootContainer
	if err := decodePlexRoot(body, &root); err != nil {
		return nil, err
	}
	return root.Tracks, nil
}

// PlexSyncPlaylist 把歌单按给定顺序同步到 Plex：先解析曲目 ratingKey，再按名称查找歌单；
// 不存在时携带首个匹配曲目的 uri 通过 POST /playlists 创建（Plex 要求 smart=0 建单必须带
// 非空 uri，否则返回 400），再将剩余曲目按顺序 PUT 写入；已存在时比较顺序，不一致才通过
// DELETE + PUT 重写。曲目已一致时不写。调用前需由调用方确认 Plex 已启用且凭据可用。
func PlexSyncPlaylist(ctx context.Context, baseURL, token, playlistName string, tracks []PlaylistTrack) error {
	if err := ValidatePlexURL(baseURL); err != nil {
		return err
	}
	if token == "" {
		return fmt.Errorf("musicservers: Plex X-Plex-Token is required: %w", ErrAuthRequired)
	}
	playlistName = strings.TrimSpace(playlistName)
	if playlistName == "" {
		return fmt.Errorf("musicservers: playlist name is required: %w", ErrInvalidInput)
	}
	lists, err := plexPlaylists(ctx, baseURL, token)
	if err != nil {
		return err
	}
	playlistID := ""
	for _, list := range lists {
		if strings.TrimSpace(list.Title) == playlistName {
			playlistID = list.RatingKey
			break
		}
	}
	desired := make([]string, 0, len(tracks))
	for _, track := range tracks {
		key, found, err := plexSearchTrack(ctx, baseURL, token, track)
		if err != nil {
			return err
		}
		if found {
			desired = append(desired, key)
		}
	}
	if len(tracks) > 0 && len(desired) == 0 {
		// 远端尚未扫出任何曲目时绝不能清空已有歌单，也不能向 Plex 发起空 uri 建单（必报 400）。
		return fmt.Errorf("musicservers: Plex playlist %q sync skipped to protect existing items: %w", playlistName, ErrPlaylistMatchEmpty)
	}
	base := strings.TrimRight(baseURL, "/")
	if playlistID == "" {
		if len(desired) == 0 {
			// Plex 不支持创建不含曲目的普通歌单（smart=0 必须提供 uri）；传入空列表时直接跳过。
			return nil
		}
		machineID := plexMachineIdentifier(ctx, baseURL, token)
		createParams := url.Values{}
		createParams.Set("type", "audio")
		createParams.Set("title", playlistName)
		createParams.Set("smart", "0")
		createParams.Set("uri", plexMetadataURI(machineID, desired[0]))
		createEndpoint := base + "/playlists?" + plexEncodeQuery(createParams)
		body, _, status, err := plexPlaylistRequest(ctx, http.MethodPost, createEndpoint, token, plexMaxResponseBytes)
		if err != nil {
			return err
		}
		if err := plexPlaylistStatus(status, "playlist create"); err != nil {
			return err
		}
		if len(bytes.TrimSpace(body)) > 0 {
			var root plexRootContainer
			if err := decodePlexRoot(body, &root); err == nil {
				for _, list := range root.Playlists {
					if list.RatingKey != "" {
						playlistID = list.RatingKey
						break
					}
				}
			}
		}
		if playlistID == "" {
			lists, err = plexPlaylists(ctx, baseURL, token)
			if err != nil {
				return err
			}
			for _, list := range lists {
				if strings.TrimSpace(list.Title) == playlistName {
					playlistID = list.RatingKey
					break
				}
			}
		}
		if playlistID == "" {
			return fmt.Errorf("musicservers: Plex did not return the created playlist: %w", ErrInvalidPayload)
		}
		// 建单请求已将 desired[0] 写入新歌单，这里只需按顺序追加其余曲目，避免重复写入首曲，
		// 同时保证建单 URL 长度恒定受控、不会因长 query string 触发 400/414。
		for _, key := range desired[1:] {
			addParams := url.Values{}
			addParams.Set("uri", plexMetadataURI(machineID, key))
			endpoint := base + "/playlists/" + url.PathEscape(playlistID) + "/items?" + plexEncodeQuery(addParams)
			_, _, status, err := plexPlaylistRequest(ctx, http.MethodPut, endpoint, token, 1<<20)
			if err != nil {
				return err
			}
			if err := plexPlaylistStatus(status, "playlist item add"); err != nil {
				return err
			}
		}
		return nil
	}
	existing, err := plexPlaylistItems(ctx, baseURL, token, playlistID)
	if err != nil {
		return err
	}
	same := len(existing) == len(desired)
	if same {
		for i := range existing {
			if existing[i].RatingKey != desired[i] {
				same = false
				break
			}
		}
	}
	if same {
		return nil
	}
	// 截断保护：匹配结果远小于传入曲目且远端现有内容远多于匹配结果时，
	// 说明按名匹配严重退化（远端扫库中、检索抖动等），绝不能整体重写。
	if len(tracks) > 0 && len(desired) < len(tracks)/2 && len(existing) > len(desired)*3/2 {
		return fmt.Errorf("musicservers: Plex playlist %q sync skipped: matched %d of %d tracks while remote holds %d items: %w",
			playlistName, len(desired), len(tracks), len(existing), ErrPlaylistShrink)
	}
	for _, item := range existing {
		itemID := strings.TrimSpace(item.PlaylistItemID)
		if itemID == "" {
			itemID = strings.TrimSpace(item.RatingKey)
		}
		if itemID == "" {
			continue
		}
		endpoint := base + "/playlists/" + url.PathEscape(playlistID) + "/items/" + url.PathEscape(itemID)
		_, _, status, err := plexPlaylistRequest(ctx, http.MethodDelete, endpoint, token, 1<<20)
		if err != nil {
			return err
		}
		if err := plexPlaylistStatus(status, "playlist item delete"); err != nil {
			return err
		}
	}
	if len(desired) == 0 {
		return nil
	}
	machineID := plexMachineIdentifier(ctx, baseURL, token)
	for _, key := range desired {
		addParams := url.Values{}
		addParams.Set("uri", plexMetadataURI(machineID, key))
		endpoint := base + "/playlists/" + url.PathEscape(playlistID) + "/items?" + plexEncodeQuery(addParams)
		_, _, status, err := plexPlaylistRequest(ctx, http.MethodPut, endpoint, token, 1<<20)
		if err != nil {
			return err
		}
		if err := plexPlaylistStatus(status, "playlist item add"); err != nil {
			return err
		}
	}
	return nil
}

// subsonicID 兼容 Subsonic 返回字符串或数字形式的 ID。
type subsonicID string

func (id *subsonicID) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*id = ""
		return nil
	}
	if trimmed[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		*id = subsonicID(value)
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return err
	}
	*id = subsonicID(number.String())
	return nil
}

func (id subsonicID) String() string { return string(id) }

func navidromePlaylistCall(ctx context.Context, baseURL, username, password, path string, params url.Values) ([]byte, error) {
	return navidromePlaylistCallMethod(ctx, http.MethodGet, baseURL, username, password, path, params)
}

func navidromePlaylistPostCall(ctx context.Context, baseURL, username, password, path string, params url.Values) ([]byte, error) {
	return navidromePlaylistCallMethod(ctx, http.MethodPost, baseURL, username, password, path, params)
}

func navidromePlaylistCallMethod(ctx context.Context, method, baseURL, username, password, path string, params url.Values) ([]byte, error) {
	if err := ValidateNavidromeURL(baseURL); err != nil {
		return nil, err
	}
	if password == "" {
		return nil, fmt.Errorf("musicservers: Navidrome password is required: %w", ErrAuthRequired)
	}
	if username == "" {
		return nil, fmt.Errorf("musicservers: Navidrome username is required: %w", ErrAuthRequired)
	}
	var saltBytes [16]byte
	if _, err := rand.Read(saltBytes[:]); err != nil {
		return nil, fmt.Errorf("musicservers: generate Navidrome salt: %w", err)
	}
	salt := hex.EncodeToString(saltBytes[:])
	sum := md5.Sum([]byte(password + salt))
	query := url.Values{}
	for key, values := range params {
		for _, value := range values {
			query.Add(key, value)
		}
	}
	query.Set("u", username)
	query.Set("t", hex.EncodeToString(sum[:]))
	query.Set("s", salt)
	query.Set("v", "1.16.1")
	query.Set("c", "MusicOps")
	query.Set("f", "json")
	var (
		body   []byte
		status int
		err    error
	)
	if method == http.MethodPost {
		endpoint := strings.TrimRight(baseURL, "/") + path
		body, status, err = httpPostFormWithTimeout(ctx, endpoint, query, nil, 4<<20, requestTimeout)
	} else {
		endpoint := strings.TrimRight(baseURL, "/") + path + "?" + query.Encode()
		body, status, err = httpGetWithTimeout(ctx, endpoint, nil, 4<<20, requestTimeout)
	}
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return nil, fmt.Errorf("musicservers: Navidrome rejected the credentials (status %d): %w: %w", status, ErrAuthFailed, ErrAccessBlocked)
		}
		return nil, fmt.Errorf("musicservers: Navidrome rejected the request (status %d): %w", status, ErrAccessBlocked)
	}
	var payload struct {
		Response struct {
			Status string `json:"status"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("musicservers: Navidrome returned an invalid response: %w: %w", ErrAccessBlocked, ErrInvalidPayload)
	}
	if payload.Response.Status != "ok" {
		if errInfo := payload.Response.Error; errInfo != nil {
			switch errInfo.Code {
			case 40, 41, 42, 43, 44, 50:
				return nil, fmt.Errorf("musicservers: Navidrome authentication failed (code %d): %w", errInfo.Code, ErrAuthFailed)
			}
		}
		return nil, fmt.Errorf("musicservers: Navidrome did not confirm success: %w", ErrAccessBlocked)
	}
	return body, nil
}

type subsonicPlaylist struct {
	ID   subsonicID `json:"id"`
	Name string     `json:"name"`
}

type subsonicSong struct {
	ID     subsonicID `json:"id"`
	Title  string     `json:"title"`
	Artist string     `json:"artist"`
	Album  string     `json:"album"`
}

func navidromePlaylists(ctx context.Context, baseURL, username, password string) ([]subsonicPlaylist, error) {
	body, err := navidromePlaylistCall(ctx, baseURL, username, password, "/rest/getPlaylists", nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Response struct {
			Playlists struct {
				Playlists []subsonicPlaylist `json:"playlist"`
			} `json:"playlists"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("musicservers: Navidrome returned an invalid playlist list: %w: %w", ErrInvalidPayload, err)
	}
	return payload.Response.Playlists.Playlists, nil
}

func navidromePlaylistEntries(ctx context.Context, baseURL, username, password, playlistID string) ([]subsonicSong, error) {
	params := url.Values{}
	params.Set("id", playlistID)
	body, err := navidromePlaylistCall(ctx, baseURL, username, password, "/rest/getPlaylist", params)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Response struct {
			Playlist struct {
				Entries []subsonicSong `json:"entry"`
			} `json:"playlist"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("musicservers: Navidrome returned an invalid playlist: %w: %w", ErrInvalidPayload, err)
	}
	return payload.Response.Playlist.Entries, nil
}

func navidromeSearchSong(ctx context.Context, baseURL, username, password string, track PlaylistTrack) (string, bool, error) {
	query := strings.TrimSpace(strings.TrimSpace(track.Artist) + " " + strings.TrimSpace(track.Title))
	if query == "" {
		return "", false, nil
	}
	params := url.Values{}
	params.Set("query", query)
	params.Set("songCount", "20")
	params.Set("artistCount", "0")
	params.Set("albumCount", "0")
	body, err := navidromePlaylistCall(ctx, baseURL, username, password, "/rest/search3", params)
	if err != nil {
		return "", false, err
	}
	var payload struct {
		Response struct {
			SearchResult3 struct {
				Songs []subsonicSong `json:"song"`
			} `json:"searchResult3"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", false, fmt.Errorf("musicservers: Navidrome returned an invalid search result: %w: %w", ErrInvalidPayload, err)
	}
	bestID, bestScore := "", -1
	wantTitle := playlistMatchText(track.Title)
	for _, song := range payload.Response.SearchResult3.Songs {
		if song.ID == "" || wantTitle == "" || playlistMatchText(song.Title) != wantTitle {
			continue
		}
		score := 2
		if strings.TrimSpace(track.Artist) != "" {
			if !playlistArtistMatches(track.Artist, song.Artist) {
				continue
			}
			score += 2
		}
		if strings.TrimSpace(track.Album) != "" && playlistTextMatches(track.Album, song.Album) {
			score++
		}
		if score > bestScore {
			bestID, bestScore = song.ID.String(), score
		}
	}
	return bestID, bestID != "", nil
}

// NavidromeSyncPlaylist 通过 Subsonic API 同步歌单：先按名称在 getPlaylists 中查找；
// 不存在时调用 createPlaylist，存在时读取 getPlaylist 并在顺序不同时调用
// updatePlaylist 清空旧索引并按顺序加入曲目。曲目通过 search3 解析为歌曲 ID。
// 调用前需由调用方确认 Navidrome 已启用且凭据可用。
func NavidromeSyncPlaylist(ctx context.Context, baseURL, username, password, playlistName string, tracks []PlaylistTrack) error {
	if err := ValidateNavidromeURL(baseURL); err != nil {
		return err
	}
	playlistName = strings.TrimSpace(playlistName)
	if playlistName == "" {
		return fmt.Errorf("musicservers: playlist name is required: %w", ErrInvalidInput)
	}
	if password == "" || username == "" {
		return fmt.Errorf("musicservers: Navidrome credentials are required: %w", ErrAuthRequired)
	}
	lists, err := navidromePlaylists(ctx, baseURL, username, password)
	if err != nil {
		return err
	}
	existingID, existingNameFound := "", false
	for _, list := range lists {
		if strings.TrimSpace(list.Name) == playlistName {
			existingID, existingNameFound = list.ID.String(), true
			break
		}
	}
	desired := make([]string, 0, len(tracks))
	for _, track := range tracks {
		id, found, err := navidromeSearchSong(ctx, baseURL, username, password, track)
		if err != nil {
			return err
		}
		if found {
			desired = append(desired, id)
		}
	}
	if len(tracks) > 0 && len(desired) == 0 {
		// 歌单非空但远端未匹配到任何曲目时，保护已有歌单绝不清空。
		return fmt.Errorf("musicservers: Navidrome playlist %q sync skipped to protect existing items: %w", playlistName, ErrPlaylistMatchEmpty)
	}
	if existingNameFound && existingID != "" {
		entries, err := navidromePlaylistEntries(ctx, baseURL, username, password, existingID)
		if err != nil {
			return err
		}
		same := len(entries) == len(desired)
		if same {
			for i := range entries {
				if entries[i].ID.String() != desired[i] {
					same = false
					break
				}
			}
		}
		if same {
			return nil
		}
		// 截断保护：匹配结果远小于传入曲目且远端现有内容远多于匹配结果时，
		// 说明按名匹配严重退化，绝不能整体重写截断远端歌单。
		if len(tracks) > 0 && len(desired) < len(tracks)/2 && len(entries) > len(desired)*3/2 {
			return fmt.Errorf("musicservers: Navidrome playlist %q sync skipped: matched %d of %d tracks while remote holds %d items: %w",
				playlistName, len(desired), len(tracks), len(entries), ErrPlaylistShrink)
		}
		params := url.Values{}
		params.Set("playlistId", existingID)
		for i := range entries {
			params.Add("songIndexToRemove", strconv.Itoa(i))
		}
		for _, id := range desired {
			params.Add("songIdToAdd", id)
		}
		// 使用 POST form 避免大歌单在 GET URL 上触发 414 URI Too Long。
		_, err = navidromePlaylistPostCall(ctx, baseURL, username, password, "/rest/updatePlaylist", params)
		return err
	}
	if len(desired) == 0 {
		return nil
	}
	params := url.Values{}
	params.Set("name", playlistName)
	for _, id := range desired {
		params.Add("songId", id)
	}
	_, err = navidromePlaylistPostCall(ctx, baseURL, username, password, "/rest/createPlaylist", params)
	return err
}
