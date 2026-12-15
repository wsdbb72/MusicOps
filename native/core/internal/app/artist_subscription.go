package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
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
		params := url.Values{"id": {id}, "work_type": {"1"}, "order": {"time"}, "offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(pageSize)}}
		raw, err := a.neteaseGet(ctx, a.neteaseBase()+"/api/v1/artist/songs?"+params.Encode(), a.neteaseCookie())
		if err != nil {
			return remotePlaylist{}, err
		}
		var response struct {
			Code  int
			Songs []any
			More  bool
			Total int
		}
		if err := json.Unmarshal(raw, &response); err != nil || response.Code != 200 {
			return remotePlaylist{}, errors.New("无法读取网易云歌手曲目")
		}
		if len(response.Songs) == 0 {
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
