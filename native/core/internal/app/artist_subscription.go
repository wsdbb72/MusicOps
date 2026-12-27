package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func neteaseSubscriptionArtistID(input string) (string, error) {
	input = strings.TrimSpace(input)
	if strings.Contains(input, "://") {
		link, err := url.Parse(input)
		if err != nil || link.User != nil || !strings.EqualFold(link.Host, neteaseHost) ||
			(link.Scheme != "http" && link.Scheme != "https") {
			return "", errors.New("请输入网易云音乐歌手链接或 ID")
		}
		if link.Fragment != "" && link.Path == "/" {
			link, err = url.Parse(link.Fragment)
			if err != nil {
				return "", errors.New("歌手链接无效")
			}
		}
		if link.Path != "/artist" {
			return "", errors.New("链接必须指向网易云歌手页")
		}
		input = link.Query().Get("id")
	}
	id, err := strconv.ParseInt(input, 10, 64)
	if err != nil || id <= 0 || !remoteIDOK("netease", input) {
		return "", errors.New("网易云歌手 ID 无效")
	}
	return strconv.FormatInt(id, 10), nil
}

func (a *App) fetchNeteaseSubscriptionArtist(ctx context.Context, id string) (remotePlaylist, error) {
	if canonical, err := neteaseSubscriptionArtistID(id); err != nil || canonical != id {
		return remotePlaylist{}, errors.New("网易云歌手 ID 无效")
	}
	const pageSize = 100
	const maxPages = 200
	feed := remotePlaylist{Platform: "netease", ID: id}
	seen := map[int64]bool{}
	offset := 0
	for page := 0; page < maxPages; page++ {
		if ctx.Err() != nil {
			if page == 0 || len(feed.Tracks) == 0 {
				return remotePlaylist{}, ctx.Err()
			}
			feed.Truncated = true
			break
		}
		params := url.Values{"id": {id}, "work_type": {"1"}, "order": {"time"}, "offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(pageSize)}}
		raw, err := a.neteaseGet(ctx, a.neteaseBase()+"/api/v1/artist/songs?"+params.Encode(), a.neteaseCookie())
		if err != nil {
			// 首页失败无法核实任何曲目，直接返回错误；后续分页失败保留已取回前缀并显式标记截断，
			// 避免把不完整目录当作全量结果静默写回。
			if page == 0 || len(feed.Tracks) == 0 {
				return remotePlaylist{}, err
			}
			feed.Truncated = true
			break
		}
		var response struct {
			Code  int
			Songs []any
			More  bool
			Total int
		}
		if err := json.Unmarshal(raw, &response); err != nil || response.Code != 200 {
			if page == 0 || len(feed.Tracks) == 0 {
				return remotePlaylist{}, errors.New("无法读取网易云歌手曲目")
			}
			feed.Truncated = true
			break
		}
		if len(response.Songs) == 0 {
			// 接口声明还有后续（more 或 total 未取完）却返回空页时，标记截断而不是静默结束。
			if response.More || (response.Total > 0 && offset < response.Total) {
				feed.Truncated = true
			}
			break
		}
		for _, item := range response.Songs {
			row, _ := item.(map[string]any)
			credits, _ := row["ar"].([]any)
			if len(credits) == 0 {
				credits, _ = row["artists"].([]any)
			}
			var artist string
			for _, item := range credits {
				credit, _ := item.(map[string]any)
				if sameRemoteID(credit["id"], id) {
					artist = textField(credit["name"])
					break
				}
			}
			if artist == "" {
				continue
			}
			tracks := neteaseArtists([]any{item})
			if len(tracks) != 1 || tracks[0].NeteaseSongID <= 0 || seen[tracks[0].NeteaseSongID] {
				continue
			}
			feed.Name = artist
			seen[tracks[0].NeteaseSongID] = true
			feed.Tracks = append(feed.Tracks, tracks[0])
		}
		offset += len(response.Songs)
		more := response.More || (response.Total > 0 && offset < response.Total)
		// 个别响应缺少 total/more 字段：满页时继续向后翻一页，直到空页/短页确认到底。
		if !more && response.Total <= 0 && len(response.Songs) >= pageSize {
			more = true
		}
		if !more {
			break
		}
		if page == maxPages-1 {
			feed.Truncated = true
		}
	}
	if len(feed.Tracks) == 0 {
		return remotePlaylist{}, errors.New("网易云未返回该歌手的可核实曲目")
	}
	return feed, nil
}

// neteaseArtistAlbumReleases 把网易云歌手曲目按专辑归并为去重后的发行目录，
// 保持曲目原有顺序（按时间倒序），供歌手入库处理器逐张入队。
func neteaseArtistAlbumReleases(tracks []playlistTrack) []mbReleaseGroup {
	out := make([]mbReleaseGroup, 0, len(tracks))
	seen := map[string]bool{}
	for _, track := range tracks {
		title := strings.TrimSpace(track.Album)
		if title == "" {
			continue
		}
		key := ""
		if track.NeteaseAlbumID > 0 {
			key = fmt.Sprintf("netease-album-%d", track.NeteaseAlbumID)
		} else {
			key = "title:" + strings.ToLower(title)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, mbReleaseGroup{ID: key, Title: title, PrimaryType: "Album"})
	}
	return out
}

type artistSubscriptionTrackCache struct {
	Name   string          `json:"name"`
	Tracks []playlistTrack `json:"tracks"`
}

func (a *App) artistSubscriptionCachePath(playlistID string) string {
	slug := normalizeSubscriptionPlaylistID(playlistID)
	return filepath.Join(a.Dir, "artist-subscription-cache", slug+".json")
}

// readArtistSubscriptionTracks 读取已持久化的歌手订阅曲目基线缓存（独立于用户保存歌单目录，
// 避免污染“已保存歌单”列表，同时防止大歌手分页截断后每 30 分钟死循环重拉）。
func (a *App) readArtistSubscriptionTracks(playlistID string) ([]playlistTrack, string, error) {
	slug := normalizeSubscriptionPlaylistID(playlistID)
	if !playlistSlugPattern.MatchString(slug) {
		return nil, "", errors.New("歌手订阅 ID 无效")
	}
	unlock := a.lockKey("artist-sub-cache:" + slug)
	defer unlock()
	data, err := os.ReadFile(a.artistSubscriptionCachePath(slug))
	if err != nil {
		return nil, "", err
	}
	var cached artistSubscriptionTrackCache
	if err := json.Unmarshal(data, &cached); err != nil {
		return nil, "", err
	}
	if len(cached.Tracks) == 0 {
		return nil, cached.Name, os.ErrNotExist
	}
	return cached.Tracks, cached.Name, nil
}

func (a *App) writeArtistSubscriptionTracks(playlistID, name string, tracks []playlistTrack) error {
	slug := normalizeSubscriptionPlaylistID(playlistID)
	if !playlistSlugPattern.MatchString(slug) {
		return errors.New("歌手订阅 ID 无效")
	}
	if len(tracks) == 0 {
		return nil
	}
	unlock := a.lockKey("artist-sub-cache:" + slug)
	defer unlock()
	dir := filepath.Join(a.Dir, "artist-subscription-cache")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	encoded, err := json.Marshal(artistSubscriptionTrackCache{Name: name, Tracks: tracks})
	if err != nil {
		return err
	}
	return replaceFileAtomically(a.artistSubscriptionCachePath(slug), encoded, 0o600)
}

func (a *App) removeArtistSubscriptionTracks(playlistID string) {
	slug := normalizeSubscriptionPlaylistID(playlistID)
	if !playlistSlugPattern.MatchString(slug) {
		return
	}
	unlock := a.lockKey("artist-sub-cache:" + slug)
	defer unlock()
	_ = os.Remove(a.artistSubscriptionCachePath(slug))
}
