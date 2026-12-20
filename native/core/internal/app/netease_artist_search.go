package app

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
)

const (
	// neteaseArtistSearchScore 是网易云歌手候选的固定分数：该接口不返回相关度分数，
	// 同源内顺序由归一化名称与 ID 决定，跨源优先级由 artistSourceWeight 决定。
	neteaseArtistSearchScore = 95
	// neteaseArtistSearchLimit 限制单次网易云歌手搜索的候选数量。
	neteaseArtistSearchLimit = 10
)

type neteaseArtistSearchItem struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Alias     []string `json:"alias"`
	Area      string   `json:"area"`
	AlbumSize int      `json:"albumSize"`
}

// decodeNeteaseArtistSearch 解析网易云 /api/search/get?type=100 的歌手搜索响应。
// 只保留 id 与名称有效的条目，按 id 去重；别名做去空白与保序去重，供精确名/别名匹配使用。
func decodeNeteaseArtistSearch(body []byte) ([]mbArtistCandidate, error) {
	var envelope struct {
		Code   *int `json:"code"`
		Result *struct {
			Artists []neteaseArtistSearchItem `json:"artists"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, neteaseContractError("歌手搜索响应结构异常：%v", err)
	}
	code := 0
	if envelope.Code != nil {
		code = *envelope.Code
	}
	if code != 0 && code != 200 {
		return nil, &neteaseHTTPError{operation: "搜索歌手", status: code}
	}
	if envelope.Result == nil {
		return nil, neteaseContractError("歌手搜索响应缺少 result 字段")
	}
	out := make([]mbArtistCandidate, 0, len(envelope.Result.Artists))
	seenID := map[int64]bool{}
	seenName := map[string]bool{}
	for _, item := range envelope.Result.Artists {
		name := strings.TrimSpace(item.Name)
		if item.ID <= 0 || name == "" || seenID[item.ID] {
			continue
		}
		// 同一歌手偶尔会在搜索结果中重复出现（同名同 id 或简繁/别名变体），
		// 按 id 与 artistnorm 归一化名双重去重（“周杰伦”与“周傑倫”合并为同一条）。
		nameKey := artistnorm.Key(name)
		if nameKey == "" {
			nameKey = strings.ToLower(name)
		}
		if seenName[nameKey] {
			continue
		}
		seenID[item.ID] = true
		seenName[nameKey] = true
		aliases := mergeStringListUnique(nil, item.Alias, 6)
		// 别名与主名相同则不重复展示。
		filteredAliases := make([]string, 0, len(aliases))
		for _, alias := range aliases {
			if strings.EqualFold(alias, name) {
				continue
			}
			filteredAliases = append(filteredAliases, alias)
		}
		area := strings.TrimSpace(item.Area)
		disambiguation := "网易云音乐"
		if area != "" {
			disambiguation += " " + area
		}
		idText := strconv.FormatInt(item.ID, 10)
		out = append(out, mbArtistCandidate{
			MBID:           "netease-artist:" + idText,
			NeteaseID:      idText,
			Name:           name,
			Country:        area,
			Region:         area,
			Disambiguation: disambiguation,
			Score:          neteaseArtistSearchScore,
			Sources:        []string{artistSourceNetEase},
			Aliases:        filteredAliases,
			AlbumCount:     item.AlbumSize,
			source:         artistSourceNetEase,
		})
	}
	return out, nil
}

// neteaseSearchArtistCandidates 通过网易云 web 搜索接口（type=100）查询歌手。
// 与 neteaseSearchSongs 一样先走旧版 /api/search/get，再在限流或契约异常时回退
// /api/search/get/web；基础地址与 Cookie 复用 netease.go 中的既有约定。
func (a *App) neteaseSearchArtistCandidates(ctx context.Context, query string) ([]mbArtistCandidate, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	var bestErr error
	for _, path := range []string{"/api/search/get", "/api/search/get/web"} {
		endpoint, err := url.Parse(a.neteaseBase() + path)
		if err != nil {
			return nil, err
		}
		values := endpoint.Query()
		values.Set("s", query)
		values.Set("type", "100")
		values.Set("offset", "0")
		values.Set("limit", strconv.Itoa(neteaseArtistSearchLimit))
		endpoint.RawQuery = values.Encode()

		body, err := a.neteaseGet(ctx, endpoint.String(), a.neteaseCookie())
		if err != nil && ctx.Err() != nil {
			return nil, err
		}
		if err == nil {
			artists, decodeErr := decodeNeteaseArtistSearch(body)
			if decodeErr == nil {
				return artists, nil
			}
			err = decodeErr
		}
		if bestErr == nil || classifyNeteaseFailure(err) == downloadpolicy.ClassRateLimited {
			bestErr = err
		}
	}
	return nil, bestErr
}

// enrichNeteaseArtistCandidate 为单个网易云候选补全地区、热度曲目前三与专辑数。
// 只发起一次有界请求；失败时静默保留已有字段。
func (a *App) enrichNeteaseArtistCandidate(ctx context.Context, candidate *mbArtistCandidate) {
	if candidate == nil {
		return
	}
	id := strings.TrimSpace(candidate.NeteaseID)
	if id == "" {
		id = strings.TrimPrefix(strings.TrimSpace(candidate.MBID), "netease-artist:")
	}
	id, err := neteaseSubscriptionArtistID(id)
	if err != nil {
		return
	}
	endpoint := a.neteaseBase() + "/api/v1/artist/" + url.PathEscape(id)
	raw, err := a.neteaseGet(ctx, endpoint, a.neteaseCookie())
	if err != nil {
		return
	}
	var response struct {
		Code   int `json:"code"`
		Artist struct {
			Name      string   `json:"name"`
			Alias     []string `json:"alias"`
			Area      string   `json:"area"`
			AlbumSize int      `json:"albumSize"`
		} `json:"artist"`
		HotSongs []struct {
			Name string `json:"name"`
		} `json:"hotSongs"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || (response.Code != 0 && response.Code != 200) {
		return
	}
	if area := strings.TrimSpace(response.Artist.Area); area != "" {
		if candidate.Region == "" {
			candidate.Region = area
		}
		if candidate.Country == "" {
			candidate.Country = area
		}
	}
	if response.Artist.AlbumSize > 0 {
		candidate.AlbumCount = response.Artist.AlbumSize
	}
	if len(response.Artist.Alias) > 0 {
		candidate.Aliases = mergeStringListUnique(candidate.Aliases, response.Artist.Alias, 6)
	}
	if len(response.HotSongs) > 0 {
		songs := make([]string, 0, len(response.HotSongs))
		for _, song := range response.HotSongs {
			if name := strings.TrimSpace(song.Name); name != "" {
				songs = append(songs, name)
			}
		}
		candidate.TopSongs = mergeStringListUnique(candidate.TopSongs, songs, 3)
	}
}
