package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type discogsHit struct {
	Title             string `json:"title"`
	ID                int    `json:"id"`
	Year              string `json:"year,omitempty"`
	Format            string `json:"format,omitempty"`
	TrackCount        int    `json:"track_count,omitempty"`
	IdentityConfirmed bool   `json:"identity_confirmed"`
}

const discogsDefaultBase = "https://api.discogs.com"

// discogsOverrideBase 校验请求体里的 Discogs 覆盖地址。生产不接受请求体改址；
// 测试 App 通过 allowDiscogsLoopbackOverride 打开本机回环 seam。
func (a *App) discogsOverrideBase(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if a != nil && a.allowDiscogsLoopbackOverride && loopbackURL(raw) {
		return strings.TrimRight(raw, "/"), nil
	}
	return "", errors.New("Discogs 地址覆盖已禁用：仅测试环境允许使用本机回环地址")
}

func isOfficialDiscogsBase(base string) bool {
	return strings.EqualFold(strings.TrimRight(strings.TrimSpace(base), "/"), discogsDefaultBase)
}

// attachDiscogs queries Discogs when a token is saved. A hit is a candidate
// only: IdentityConfirmed stays false, and MusicBrainz remains the release check.
// 覆盖地址只用于测试，绝不读取或附加 Vault 里的 Token。
func (a *App) attachDiscogs(resp *catalogIdentifyResponse, req catalogIdentifyRequest) {
	base := discogsDefaultBase
	override := strings.TrimSpace(req.DiscogsBaseURL) != ""
	if override {
		allowed, err := a.discogsOverrideBase(req.DiscogsBaseURL)
		if err != nil {
			return
		}
		base = allowed
	} else {
		saved, _ := a.discogsTokenSaved()
		if !saved {
			return
		}
	}
	hits, reason, ok := a.discogsSearch(base, req.Artist, req.Album)
	for i := range resp.Sources {
		if resp.Sources[i].Source != "discogs" {
			continue
		}
		resp.Sources[i].Available = ok
		resp.Sources[i].Reason = reason
	}
	resp.Discogs = hits
}

func (a *App) discogsSearch(base, artist, album string) ([]discogsHit, string, bool) {
	token := ""
	if isOfficialDiscogsBase(base) {
		stored, found, err := a.vault.Get(discogsTokenRef, "api.discogs.com")
		if err != nil || !found || stored == "" {
			return nil, "Discogs Token 没有读到", false
		}
		token = stored
	}
	return a.discogsSearchWithToken(base, artist, album, token)
}

// discogsSearchWithToken 执行一次 Discogs 搜索。显式传入的 token 为空时不发送
// Authorization：覆盖地址永远不会拿到 Vault 里的 Discogs Token。
func (a *App) discogsSearchWithToken(base, artist, album, token string) ([]discogsHit, string, bool) {
	endpoint, err := url.Parse(base + "/database/search")
	if err != nil {
		return nil, "Discogs 地址无效", false
	}
	values := endpoint.Query()
	values.Set("type", "release")
	values.Set("q", strings.TrimSpace(artist+" "+album))
	endpoint.RawQuery = values.Encode()
	request, err := http.NewRequest(http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, "Discogs 地址无效", false
	}
	if token != "" {
		request.Header.Set("Authorization", "Discogs token="+token)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps/catalog")
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Do(request)
	if err != nil {
		return nil, "Discogs 没有连上", false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, "Discogs 拒绝了查询", false
	}
	var decoded struct {
		Results []struct {
			Title  string `json:"title"`
			ID     int    `json:"id"`
			Year   any    `json:"year"`
			Format any    `json:"format"`
		} `json:"results"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&decoded) != nil {
		return nil, "Discogs 响应无法解析", false
	}
	hits := make([]discogsHit, 0, len(decoded.Results))
	for _, result := range decoded.Results {
		if strings.TrimSpace(result.Title) == "" {
			continue
		}
		hit := discogsHit{Title: result.Title, ID: result.ID, Year: yearText(result.Year), Format: formatText(result.Format), IdentityConfirmed: false}
		if loopbackURL(base) {
			a.fillDiscogsDetail(base, &hit, token)
		}
		hits = append(hits, hit)
		if len(hits) == 8 {
			break
		}
	}
	return hits, "Discogs 候选不能单独确认发行身份", true
}

func (a *App) fillDiscogsDetail(base string, hit *discogsHit, token string) {
	if hit == nil || hit.ID <= 0 || !loopbackURL(base) {
		return
	}
	endpoint := strings.TrimRight(base, "/") + "/releases/" + strconv.Itoa(hit.ID)
	request, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return
	}
	if token != "" {
		request.Header.Set("Authorization", "Discogs token="+token)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps/catalog")
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Do(request)
	if err != nil {
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return
	}
	var decoded struct {
		Year      any `json:"year"`
		Formats   any `json:"formats"`
		Tracklist []struct {
			Title string `json:"title"`
		} `json:"tracklist"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&decoded) != nil {
		return
	}
	count := 0
	for _, track := range decoded.Tracklist {
		if strings.TrimSpace(track.Title) != "" {
			count++
		}
	}
	hit.TrackCount = count
	if year := yearText(decoded.Year); year != "" {
		hit.Year = year
	}
	if format := formatText(decoded.Formats); format != "" {
		hit.Format = format
	}
	hit.IdentityConfirmed = false
}

func yearText(raw any) string {
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case float64:
		if value >= 1000 && value <= 3000 && value == float64(int(value)) {
			return strconv.Itoa(int(value))
		}
	}
	return ""
}

func formatText(raw any) string {
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case []any:
		parts := []string{}
		for _, item := range value {
			if row, ok := item.(map[string]any); ok {
				if name := textField(row["name"]); name != "" {
					parts = append(parts, name)
					continue
				}
			}
			if name := textField(item); name != "" {
				parts = append(parts, name)
			}
		}
		return strings.Join(parts, ", ")
	}
	return ""
}
