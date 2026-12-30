package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/textnorm"
)

// Apple Music 每周/每月排行榜专辑自动订阅。
//
// 排行榜来自 Apple 公开的 RSS 榜单接口（rss.marketingtools.apple.com），
// 不需要账号、Developer Token 或 Music User Token，也不请求音频。抓取到
// 的专辑先与本地曲库和已排队状态去重，再交给现有订阅专辑排队路径
// （queueSubscriptionAlbum），由现有下载流程完成识别、检索与入库。
//
// 排行榜订阅行与普通歌单/歌手订阅共用 subscriptions.json：通过
// Platform=applemusic-charts 与 ChartPeriod 区分，复用现有 next_check /
// last_checked / seen 持久化字段与 runDueSubscriptions 调度循环。

const (
	appleMusicChartsPlatform         = "applemusic-charts"
	appleMusicChartKindAlbums        = "albums"
	appleMusicChartKindSongs         = "songs"
	appleMusicChartPeriodDaily       = "daily"
	appleMusicChartPeriodWeekly      = "weekly"
	appleMusicChartPeriodMonthly     = "monthly"
	appleMusicChartDailyHours        = 24
	appleMusicChartWeeklyHours       = 168
	appleMusicChartMonthlyHours      = 720
	appleMusicChartDefaultLimit      = 100
	appleMusicChartMaxLimit          = 200
	appleMusicSongsChartDefaultLimit = 50
	appleMusicSongsChartMinLimit     = 10
	appleMusicSongsChartMaxLimit     = 100
	appleMusicChartLookupBatchSize   = 50
	appleMusicChartAlbumsDefaultBase = "https://rss.marketingtools.apple.com"
	appleMusicChartSongsDefaultBase  = "https://rss.marketingtools.apple.com"
	appleMusicChartLookupDefaultBase = "https://itunes.apple.com"
	// appleMusicChartsJobNamespace 让不同地区/周期的排行榜订阅共享同一套
	// 专辑任务基础 ID，从而在任务在途时复用而不是重复排队。
	appleMusicChartsJobNamespace = "applemusic-charts"
)

var (
	// appleMusicChartBaseURL 是 albums 公开榜单接口的基址；测试可改为本地 httptest 地址。
	appleMusicChartBaseURL = appleMusicChartAlbumsDefaultBase
	// appleMusicChartsBase 是 songs 公开榜单接口的基址；指向本机回环测试桩时，
	// iTunes Lookup 默认复用同一地址，也可用 appleMusicChartsLookupBase 单独注入。
	appleMusicChartsBase = appleMusicChartSongsDefaultBase
	// appleMusicChartsLookupBase 仅供测试注入 iTunes Lookup 基址。
	appleMusicChartsLookupBase = ""
)

type appleMusicChartAlbum struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Artist string `json:"artist"`
	URL    string `json:"url,omitempty"`
	// Tracks 是 iTunes Lookup（entity=song）按榜单地区反查到的专辑曲目；
	// 排行榜接口本身只给专辑名，缺少曲名时下游 Qobuz/AM/流媒体匹配只能把
	// 专辑名当曲名比较，几乎无法命中。
	Tracks []appleMusicChartTrack `json:"-"`
}

// appleMusicChartTrack 是榜单专辑内的一首可独立检索/下载的曲目。
type appleMusicChartTrack struct {
	ID         string
	Name       string
	Artist     string
	Album      string
	DurationMS int64
}

var appleMusicChartAlbumURLPattern = regexp.MustCompile(`(?i)/album/(?:[^/?#]+/)?(\d{1,20})(?:[/?#]|$)`)

func normalizeAppleMusicChartStorefront(storefront string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(storefront))
	if len(value) != 2 || value[0] < 'a' || value[0] > 'z' || value[1] < 'a' || value[1] > 'z' {
		return "", errors.New("Apple Music 排行榜地区须为两位字母代码（如 us、jp）")
	}
	return value, nil
}

func normalizeAppleMusicChartKind(kind string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(kind))
	switch value {
	case "", appleMusicChartKindAlbums:
		return appleMusicChartKindAlbums, nil
	case appleMusicChartKindSongs:
		return appleMusicChartKindSongs, nil
	default:
		return "", errors.New("Apple Music 排行榜种类须为 albums 或 songs")
	}
}

func normalizeAppleMusicChartPeriod(period string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(period))
	switch value {
	case appleMusicChartPeriodDaily, appleMusicChartPeriodWeekly, appleMusicChartPeriodMonthly:
		return value, nil
	default:
		return "", errors.New("Apple Music 排行榜周期须为 daily、weekly 或 monthly")
	}
}

func clampAppleMusicChartLimit(limit int) int {
	if limit <= 0 {
		return appleMusicChartDefaultLimit
	}
	if limit > appleMusicChartMaxLimit {
		return appleMusicChartMaxLimit
	}
	return limit
}

func clampAppleMusicSongsChartLimit(limit int) int {
	if limit <= 0 {
		return appleMusicSongsChartDefaultLimit
	}
	if limit < appleMusicSongsChartMinLimit {
		return appleMusicSongsChartMinLimit
	}
	if limit > appleMusicSongsChartMaxLimit {
		return appleMusicSongsChartMaxLimit
	}
	return limit
}

func appleMusicChartLimit(kind string, limit int) int {
	if kind == appleMusicChartKindSongs {
		return clampAppleMusicSongsChartLimit(limit)
	}
	return clampAppleMusicChartLimit(limit)
}

func appleMusicChartSubscriptionID(storefront, period string, kind ...string) string {
	resolved := appleMusicChartKindAlbums
	if len(kind) > 0 {
		if normalized, err := normalizeAppleMusicChartKind(kind[0]); err == nil {
			resolved = normalized
		}
	}
	if resolved == appleMusicChartKindSongs {
		return appleMusicChartsPlatform + "-" + storefront + "-songs-" + period
	}
	return appleMusicChartsPlatform + "-" + storefront + "-" + period
}

func appleMusicChartRowKind(row playlistSubscription) string {
	if kind, err := normalizeAppleMusicChartKind(row.ChartKind); err == nil {
		return kind
	}
	if strings.Contains(row.PlaylistID, "-songs-") {
		return appleMusicChartKindSongs
	}
	return appleMusicChartKindAlbums
}

func isAppleMusicChartSubscription(row playlistSubscription) bool {
	return row.Platform == appleMusicChartsPlatform || strings.TrimSpace(row.ChartPeriod) != ""
}

func isAppleMusicChartSubscriptionID(id string) bool {
	id = normalizeSubscriptionPlaylistID(id)
	return strings.HasPrefix(id, appleMusicChartsPlatform+"-")
}

func appleMusicChartIntervalHours(period string) int {
	switch period {
	case appleMusicChartPeriodDaily:
		return appleMusicChartDailyHours
	case appleMusicChartPeriodMonthly:
		return appleMusicChartMonthlyHours
	default:
		return appleMusicChartWeeklyHours
	}
}

// appleMusicChartNextCheck 计算下一次检查时间：每日 24 小时、每周 168 小时后；
// 每月对齐到下个月 1 日 00:00 UTC，由现有 NextCheck 持久化字段驱动调度。
func appleMusicChartNextCheck(now time.Time, period string) time.Time {
	now = now.UTC()
	switch period {
	case appleMusicChartPeriodMonthly:
		year, month, _ := now.Date()
		return time.Date(year, month+1, 1, 0, 0, 0, 0, time.UTC)
	case appleMusicChartPeriodDaily:
		return now.Add(24 * time.Hour)
	default:
		return now.Add(7 * 24 * time.Hour)
	}
}

func appleMusicChartSubscriptionName(storefront, period string, kind ...string) string {
	periodLabel := "每周"
	switch period {
	case appleMusicChartPeriodDaily:
		periodLabel = "每日"
	case appleMusicChartPeriodMonthly:
		periodLabel = "每月"
	}
	resolved := appleMusicChartKindAlbums
	if len(kind) > 0 {
		if normalized, err := normalizeAppleMusicChartKind(kind[0]); err == nil {
			resolved = normalized
		}
	}
	if resolved == appleMusicChartKindSongs {
		return "Apple Music 热门歌曲所属专辑榜 · " + strings.ToUpper(storefront) + " · " + periodLabel
	}
	return "Apple Music 排行榜 · " + strings.ToUpper(storefront) + " · " + periodLabel
}

func appleMusicChartSubscriptionView(row playlistSubscription) map[string]any {
	seen := row.Seen
	if seen == nil {
		seen = []string{}
	}
	kind := appleMusicChartRowKind(row)
	limit := appleMusicChartLimit(kind, row.ChartLimit)
	return map[string]any{
		"playlist_id":    row.PlaylistID,
		"platform":       appleMusicChartsPlatform,
		"name":           row.Name,
		"storefront":     row.Storefront,
		"period":         row.ChartPeriod,
		"chart_period":   row.ChartPeriod,
		"chart_kind":     kind,
		"kind":           kind,
		"limit":          limit,
		"chart_limit":    limit,
		"enabled":        subscriptionEnabled(row),
		"interval_hours": row.IntervalHours,
		"last_checked":   row.LastChecked,
		"next_check":     row.NextCheck,
		"last_result":    row.LastResult,
		"seen":           seen,
		"seen_count":     len(seen),
	}
}

// appleMusicChartRedirectCheck 只允许榜单请求重定向到 Apple 官方新域名
// rss.marketingtools.apple.com，其他跨域跳转一律拒绝。
func appleMusicChartRedirectCheck(next *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("Apple Music 排行榜重定向次数超过上限")
	}
	if next == nil || next.URL == nil {
		return errors.New("Apple Music 排行榜重定向地址无效")
	}
	if strings.ToLower(next.URL.Scheme) != "https" || strings.ToLower(next.URL.Hostname()) != "rss.marketingtools.apple.com" {
		return http.ErrUseLastResponse
	}
	return nil
}

// fetchAppleMusicTopAlbums 读取 Apple 公开的 most-played 专辑榜，不需要任何凭据。
func fetchAppleMusicTopAlbums(ctx context.Context, storefront string, limit int) ([]appleMusicChartAlbum, error) {
	normalizedStorefront, err := normalizeAppleMusicChartStorefront(storefront)
	if err != nil {
		return nil, err
	}
	limit = clampAppleMusicChartLimit(limit)
	base := strings.TrimRight(strings.TrimSpace(appleMusicChartBaseURL), "/")
	if base == "" {
		base = "https://rss.marketingtools.apple.com"
	}
	parsedBase, err := url.Parse(base)
	if err != nil || parsedBase.Host == "" {
		return nil, errors.New("Apple Music 排行榜地址无效")
	}
	switch strings.ToLower(parsedBase.Scheme) {
	case "https":
	case "http":
		if !isLoopbackHostname(parsedBase.Hostname()) {
			return nil, errors.New("Apple Music 排行榜地址只能使用 HTTPS 或本机测试地址")
		}
	default:
		return nil, errors.New("Apple Music 排行榜地址无效")
	}
	endpoint := base + "/api/v2/" + normalizedStorefront + "/music/most-played/" + strconv.Itoa(limit) + "/albums.json"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps")
	client := &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: appleMusicChartRedirectCheck,
	}
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, errors.New("Apple Music 排行榜读取失败：" + err.Error())
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Apple Music 排行榜读取失败：HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, playlistResponseLimit+1))
	if err != nil {
		return nil, errors.New("Apple Music 排行榜响应不完整")
	}
	if len(body) > playlistResponseLimit {
		return nil, errors.New("Apple Music 排行榜响应超过 8MB 上限")
	}
	return parseAppleMusicTopAlbums(body)
}

func appleMusicChartText(raw any) string {
	switch value := raw.(type) {
	case string:
		return textField(value)
	case map[string]any:
		for _, key := range []string{"label", "name", "title"} {
			if text := appleMusicChartText(value[key]); text != "" {
				return text
			}
		}
	case json.Number:
		return strings.TrimSpace(value.String())
	case float64:
		if value > 0 && value < 1e18 && value == float64(int64(value)) {
			return strconv.FormatInt(int64(value), 10)
		}
	}
	return ""
}

func appleMusicChartAlbumID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if match := appleMusicChartAlbumURLPattern.FindStringSubmatch(raw); match != nil {
		return match[1]
	}
	if strings.Contains(raw, "://") {
		return ""
	}
	if len(raw) > 20 {
		return ""
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return raw
}

func appleMusicChartFeedItems(body []byte) ([]map[string]any, error) {
	var payload struct {
		Feed struct {
			Results []map[string]any `json:"results"`
			Entry   json.RawMessage  `json:"entry"`
		} `json:"feed"`
		Results []map[string]any `json:"results"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		return nil, errors.New("Apple Music 排行榜响应不是有效 JSON")
	}
	items := payload.Feed.Results
	if len(items) == 0 {
		items = payload.Results
	}
	if len(items) == 0 && len(payload.Feed.Entry) > 0 {
		var many []map[string]any
		if json.Unmarshal(payload.Feed.Entry, &many) == nil {
			items = many
		} else {
			var one map[string]any
			if json.Unmarshal(payload.Feed.Entry, &one) == nil && one != nil {
				items = []map[string]any{one}
			}
		}
	}
	return items, nil
}

func parseAppleMusicTopAlbums(body []byte) ([]appleMusicChartAlbum, error) {
	items, err := appleMusicChartFeedItems(body)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, errors.New("Apple Music 排行榜没有返回专辑")
	}
	albums := make([]appleMusicChartAlbum, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		if item == nil {
			continue
		}
		name := appleMusicChartText(item["name"])
		if name == "" {
			name = appleMusicChartText(item["title"])
		}
		if name == "" {
			name = appleMusicChartText(item["im:name"])
		}
		artist := appleMusicChartText(item["artistName"])
		if artist == "" {
			artist = appleMusicChartText(item["artist"])
		}
		if artist == "" {
			artist = appleMusicChartText(item["im:artist"])
		}
		id, link := "", ""
		for _, key := range []string{"id", "url", "link"} {
			raw := appleMusicChartText(item[key])
			if raw == "" {
				continue
			}
			if link == "" && strings.Contains(raw, "://") {
				link = raw
			}
			if id == "" {
				id = appleMusicChartAlbumID(raw)
			}
		}
		if name == "" || id == "" || seen[id] {
			continue
		}
		seen[id] = true
		albums = append(albums, appleMusicChartAlbum{ID: id, Name: name, Artist: artist, URL: link})
	}
	if len(albums) == 0 {
		return nil, errors.New("Apple Music 排行榜没有可解析的专辑")
	}
	return albums, nil
}

// appleMusicChartSong 是热门歌曲榜单条目；AlbumID 仅从条目 url 中的
// /album/.../<albumID> 提取，避免把歌曲 ID 误当专辑 ID。
type appleMusicChartSong struct {
	ID      string
	Name    string
	Artist  string
	URL     string
	AlbumID string
}

func appleMusicChartSongURL(item map[string]any) string {
	for _, key := range []string{"url", "link"} {
		raw, ok := item[key]
		if !ok || raw == nil {
			continue
		}
		switch value := raw.(type) {
		case string:
			if link := appleMusicChartText(value); strings.Contains(link, "://") {
				return link
			}
		case map[string]any:
			if attrs, _ := value["attributes"].(map[string]any); attrs != nil {
				if link := appleMusicChartText(attrs["href"]); strings.Contains(link, "://") {
					return link
				}
			}
			if link := appleMusicChartText(value["href"]); strings.Contains(link, "://") {
				return link
			}
		}
	}
	return ""
}

func parseAppleMusicTopSongs(body []byte) ([]appleMusicChartSong, error) {
	items, err := appleMusicChartFeedItems(body)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, errors.New("Apple Music 排行榜没有返回歌曲")
	}
	songs := make([]appleMusicChartSong, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		name := appleMusicChartText(item["name"])
		if name == "" {
			name = appleMusicChartText(item["title"])
		}
		if name == "" {
			name = appleMusicChartText(item["im:name"])
		}
		artist := appleMusicChartText(item["artistName"])
		if artist == "" {
			artist = appleMusicChartText(item["artist"])
		}
		if artist == "" {
			artist = appleMusicChartText(item["im:artist"])
		}
		if name == "" {
			continue
		}
		link := appleMusicChartSongURL(item)
		albumID := ""
		if link != "" {
			albumID = appleMusicChartAlbumID(link)
		}
		songs = append(songs, appleMusicChartSong{
			ID:      appleMusicChartText(item["id"]),
			Name:    name,
			Artist:  artist,
			URL:     link,
			AlbumID: albumID,
		})
	}
	if len(songs) == 0 {
		return nil, errors.New("Apple Music 排行榜没有可解析的歌曲")
	}
	return songs, nil
}

func appleMusicChartInt64(raw any) int64 {
	text := appleMusicChartText(raw)
	if text == "" {
		return 0
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0
	}
	return value
}

// lookupAppleMusicChartAlbumTracks 按榜单地区用 iTunes Lookup 反查专辑曲目。
// 与 Apple Music 账号当前 storefront 无关，避免账号在 tr/us 时拿不到日区专辑曲目。
func lookupAppleMusicChartAlbumTracks(ctx context.Context, base, storefront string, ids []string) (map[string][]appleMusicChartTrack, error) {
	if len(ids) == 0 {
		return map[string][]appleMusicChartTrack{}, nil
	}
	endpoint := base + "/lookup?id=" + strings.Join(ids, ",") + "&country=" + url.QueryEscape(storefront) + "&entity=song&limit=200"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps")
	response, err := appleMusicITunesHTTPClient.Do(request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, playlistResponseLimit+1))
	if err != nil {
		return nil, errors.New("响应不完整")
	}
	if len(body) > playlistResponseLimit {
		return nil, errors.New("响应超过 8MB 上限")
	}
	var payload struct {
		Results []map[string]any `json:"results"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		return nil, errors.New("响应不是有效 JSON")
	}
	requested := make(map[string]bool, len(ids))
	for _, id := range ids {
		requested[id] = true
	}
	tracks := make(map[string][]appleMusicChartTrack, len(ids))
	seen := map[string]bool{}
	for _, item := range payload.Results {
		if item == nil {
			continue
		}
		albumID := appleMusicChartText(item["collectionId"])
		if albumID == "" || !requested[albumID] {
			continue
		}
		name := appleMusicChartText(item["trackName"])
		trackID := appleMusicChartText(item["trackId"])
		if name == "" || (trackID == "" && !strings.EqualFold(appleMusicChartText(item["wrapperType"]), "track")) {
			// entity=song 还会返回 collection 条目，跳过非曲目行。
			continue
		}
		if trackID == "" {
			trackID = textnorm.Fold(appleMusicChartText(item["artistName"])) + ":" + textnorm.Fold(name)
		}
		key := albumID + "\x00" + trackID
		if seen[key] {
			continue
		}
		seen[key] = true
		tracks[albumID] = append(tracks[albumID], appleMusicChartTrack{
			ID:         trackID,
			Name:       name,
			Artist:     appleMusicChartText(item["artistName"]),
			Album:      appleMusicChartText(item["collectionName"]),
			DurationMS: appleMusicChartInt64(item["trackTimeMillis"]),
		})
	}
	return tracks, nil
}

// attachAppleMusicChartAlbumTracks 为榜单专辑补齐曲目列表；反查失败时保留原条目，
// 继续按专辑级任务入队，不中断整个榜单订阅。
func attachAppleMusicChartAlbumTracks(ctx context.Context, storefront string, albums []appleMusicChartAlbum) []appleMusicChartAlbum {
	ids := make([]string, 0, len(albums))
	seen := map[string]bool{}
	for _, album := range albums {
		id := strings.TrimSpace(album.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return albums
	}
	base, err := appleMusicChartLookupBase()
	if err != nil {
		log.Printf("Apple Music 排行榜曲目反查不可用（%s）：%v", storefront, err)
		return albums
	}
	// iTunes Lookup 的 entity=song 响应总数受 limit=200 上限约束；一次查多张
	// 专辑时后面的专辑会被静默截断，因此逐专辑反查并限制并发。
	const appleMusicChartTrackLookupWorkers = 4
	rows := make([][]appleMusicChartTrack, len(ids))
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	sem := make(chan struct{}, appleMusicChartTrackLookupWorkers)
	for index, id := range ids {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(slot int, albumID string) {
			defer wg.Done()
			defer func() { <-sem }()
			tracks, lookupErr := lookupAppleMusicChartAlbumTracks(ctx, base, storefront, []string{albumID})
			if lookupErr != nil {
				errs[slot] = lookupErr
				return
			}
			rows[slot] = tracks[albumID]
		}(index, id)
	}
	wg.Wait()
	found := make(map[string][]appleMusicChartTrack, len(ids))
	for index, id := range ids {
		if errs[index] != nil && ctx.Err() == nil {
			log.Printf("Apple Music 排行榜曲目反查失败（%s，专辑 %s）：%v", storefront, id, errs[index])
			continue
		}
		if len(rows[index]) > 0 {
			found[id] = rows[index]
		}
	}
	out := make([]appleMusicChartAlbum, 0, len(albums))
	for _, album := range albums {
		album.Tracks = found[strings.TrimSpace(album.ID)]
		out = append(out, album)
	}
	return out
}

func resolveAppleMusicChartBase(base, fallback, label string) (string, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		base = fallback
	}
	parsedBase, err := url.Parse(base)
	if err != nil || parsedBase.Host == "" {
		return "", errors.New(label + "地址无效")
	}
	switch strings.ToLower(parsedBase.Scheme) {
	case "https":
	case "http":
		if !isLoopbackHostname(parsedBase.Hostname()) {
			return "", errors.New(label + "地址只能使用 HTTPS 或本机测试地址")
		}
	default:
		return "", errors.New(label + "地址无效")
	}
	return base, nil
}

// fetchAppleMusicTopSongs 读取 Apple 公开的 most-played 歌曲榜。
func fetchAppleMusicTopSongs(ctx context.Context, storefront string, limit int) ([]appleMusicChartSong, error) {
	normalizedStorefront, err := normalizeAppleMusicChartStorefront(storefront)
	if err != nil {
		return nil, err
	}
	limit = clampAppleMusicSongsChartLimit(limit)
	base, err := resolveAppleMusicChartBase(appleMusicChartsBase, appleMusicChartSongsDefaultBase, "Apple Music 排行榜")
	if err != nil {
		return nil, err
	}
	endpoint := base + "/api/v2/" + normalizedStorefront + "/music/most-played/" + strconv.Itoa(limit) + "/songs.json"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps")
	client := *appleMusicITunesHTTPClient
	client.CheckRedirect = appleMusicChartRedirectCheck
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, errors.New("Apple Music 排行榜读取失败：" + err.Error())
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Apple Music 排行榜读取失败：HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, playlistResponseLimit+1))
	if err != nil {
		return nil, errors.New("Apple Music 排行榜响应不完整")
	}
	if len(body) > playlistResponseLimit {
		return nil, errors.New("Apple Music 排行榜响应超过 8MB 上限")
	}
	return parseAppleMusicTopSongs(body)
}

func appleMusicChartLookupBase() (string, error) {
	override := strings.TrimRight(strings.TrimSpace(appleMusicChartsLookupBase), "/")
	if override != "" {
		return resolveAppleMusicChartBase(override, appleMusicChartLookupDefaultBase, "iTunes 查询")
	}
	songsBase := strings.TrimRight(strings.TrimSpace(appleMusicChartsBase), "/")
	if songsBase == "" {
		songsBase = appleMusicChartSongsDefaultBase
	}
	if parsed, err := url.Parse(songsBase); err == nil && parsed.Hostname() != "" && isLoopbackHostname(parsed.Hostname()) {
		if resolved, resolveErr := resolveAppleMusicChartBase(songsBase, appleMusicChartSongsDefaultBase, "iTunes 查询"); resolveErr == nil {
			return resolved, nil
		}
	}
	return appleMusicChartLookupDefaultBase, nil
}

func lookupAppleMusicChartAlbumBatch(ctx context.Context, base, storefront string, ids []string) (map[string]appleMusicChartAlbum, error) {
	endpoint := base + "/lookup?id=" + strings.Join(ids, ",") + "&country=" + url.QueryEscape(storefront) + "&entity=album"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps")
	response, err := appleMusicITunesHTTPClient.Do(request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, playlistResponseLimit+1))
	if err != nil {
		return nil, errors.New("响应不完整")
	}
	if len(body) > playlistResponseLimit {
		return nil, errors.New("响应超过 8MB 上限")
	}
	var payload struct {
		Results []map[string]any `json:"results"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		return nil, errors.New("响应不是有效 JSON")
	}
	requested := make(map[string]bool, len(ids))
	for _, id := range ids {
		requested[id] = true
	}
	albums := make(map[string]appleMusicChartAlbum, len(payload.Results))
	for _, item := range payload.Results {
		if item == nil {
			continue
		}
		id := appleMusicChartText(item["collectionId"])
		if id == "" || !requested[id] {
			continue
		}
		name := appleMusicChartText(item["collectionName"])
		if name == "" {
			continue
		}
		albums[id] = appleMusicChartAlbum{
			ID:     id,
			Name:   name,
			Artist: appleMusicChartText(item["artistName"]),
			URL:    appleMusicChartText(item["collectionViewUrl"]),
		}
	}
	return albums, nil
}

// lookupAppleMusicChartAlbums 按每批最多 50 个 albumID 调用 iTunes Lookup API 反查精确专辑名；
// 单批失败只记录日志并交给调用方回退条目自身的艺人/歌曲名，不中断整批。
func lookupAppleMusicChartAlbums(ctx context.Context, storefront string, ids []string) (map[string]appleMusicChartAlbum, error) {
	found := map[string]appleMusicChartAlbum{}
	if len(ids) == 0 {
		return found, nil
	}
	base, err := appleMusicChartLookupBase()
	if err != nil {
		return found, err
	}
	seen := map[string]bool{}
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	for start := 0; start < len(unique); start += appleMusicChartLookupBatchSize {
		if ctx.Err() != nil {
			return found, ctx.Err()
		}
		end := start + appleMusicChartLookupBatchSize
		if end > len(unique) {
			end = len(unique)
		}
		batch := unique[start:end]
		albums, lookupErr := lookupAppleMusicChartAlbumBatch(ctx, base, storefront, batch)
		if lookupErr != nil {
			if ctx.Err() != nil {
				return found, ctx.Err()
			}
			log.Printf("Apple Music 热门歌曲榜专辑反查失败（%s，%d 张）：%v", storefront, len(batch), lookupErr)
			continue
		}
		for id, album := range albums {
			found[id] = album
		}
	}
	return found, nil
}

// resolveAppleMusicChartSongAlbums 把热门歌曲按所属专辑 albumID 去重，并用 Lookup 结果替换为
// 精确专辑名与艺人名；无法提取 albumID 或 Lookup 未命中的歌曲回退使用自身 artistName + name。
func resolveAppleMusicChartSongAlbums(ctx context.Context, storefront string, songs []appleMusicChartSong) ([]appleMusicChartAlbum, error) {
	normalizedStorefront, err := normalizeAppleMusicChartStorefront(storefront)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(songs))
	seenID := map[string]bool{}
	for _, song := range songs {
		if song.AlbumID == "" || seenID[song.AlbumID] {
			continue
		}
		seenID[song.AlbumID] = true
		ids = append(ids, song.AlbumID)
	}
	lookup, lookupErr := lookupAppleMusicChartAlbums(ctx, normalizedStorefront, ids)
	if lookupErr != nil {
		if errors.Is(lookupErr, context.Canceled) || errors.Is(lookupErr, context.DeadlineExceeded) {
			return nil, lookupErr
		}
		log.Printf("Apple Music 热门歌曲榜专辑反查不可用（%s）：%v；将使用歌曲信息回退", normalizedStorefront, lookupErr)
	}
	albums := make([]appleMusicChartAlbum, 0, len(songs))
	seenAlbum := map[string]bool{}
	seenFallback := map[string]bool{}
	for _, song := range songs {
		name := strings.TrimSpace(song.Name)
		artist := strings.TrimSpace(song.Artist)
		if name == "" {
			continue
		}
		if song.AlbumID != "" {
			if seenAlbum[song.AlbumID] {
				continue
			}
			seenAlbum[song.AlbumID] = true
			if meta, ok := lookup[song.AlbumID]; ok && strings.TrimSpace(meta.Name) != "" {
				if strings.TrimSpace(meta.Artist) != "" {
					artist = strings.TrimSpace(meta.Artist)
				}
				albums = append(albums, appleMusicChartAlbum{
					ID: song.AlbumID, Name: strings.TrimSpace(meta.Name), Artist: artist, URL: meta.URL,
				})
				continue
			}
			log.Printf("Apple Music 热门歌曲榜未反查到专辑 %s，回退歌曲信息：%s - %s", song.AlbumID, artist, name)
			albums = append(albums, appleMusicChartAlbum{ID: song.AlbumID, Name: name, Artist: artist, URL: song.URL})
			continue
		}
		key := textnorm.Fold(artist) + "\x00" + textnorm.Fold(name)
		if seenFallback[key] {
			continue
		}
		seenFallback[key] = true
		log.Printf("Apple Music 热门歌曲榜条目缺少专辑链接，回退歌曲信息：%s - %s", artist, name)
		albums = append(albums, appleMusicChartAlbum{ID: "", Name: name, Artist: artist, URL: song.URL})
	}
	if len(albums) == 0 {
		return nil, errors.New("Apple Music 排行榜没有可解析的歌曲所属专辑")
	}
	return albums, nil
}

func fetchAppleMusicTopSongAlbums(ctx context.Context, storefront string, limit int) ([]appleMusicChartAlbum, error) {
	songs, err := fetchAppleMusicTopSongs(ctx, storefront, limit)
	if err != nil {
		return nil, err
	}
	return resolveAppleMusicChartSongAlbums(ctx, storefront, songs)
}

func appleMusicChartAlbumKey(album appleMusicChartAlbum) string {
	if id := strings.TrimSpace(album.ID); id != "" {
		return id
	}
	return "fallback:" + textnorm.Fold(album.Artist) + ":" + textnorm.Fold(album.Name)
}

// listAppleMusicChartsSubscriptions 返回已配置的 Apple Music 排行榜订阅。
func (a *App) listAppleMusicChartsSubscriptions(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	rows, err := a.loadSubscriptions()
	a.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE"})
		return
	}
	views := make([]map[string]any, 0)
	for _, row := range rows {
		if isAppleMusicChartSubscription(row) {
			views = append(views, appleMusicChartSubscriptionView(row))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "subscriptions": views, "count": len(views)})
}

// saveAppleMusicChartsSubscription 新增或更新一条排行榜订阅；同一地区与周期
// 重复保存会覆盖原行并保留已见相册 ID、上次检查时间等持久化状态。
func (a *App) saveAppleMusicChartsSubscription(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Storefront  string `json:"storefront"`
		Period      string `json:"period"`
		ChartPeriod string `json:"chart_period"`
		ChartKind   string `json:"chart_kind"`
		Kind        string `json:"kind"`
		Limit       int    `json:"limit"`
		ChartLimit  int    `json:"chart_limit"`
		Enabled     *bool  `json:"enabled"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	storefront, err := normalizeAppleMusicChartStorefront(body.Storefront)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	periodInput := body.Period
	if strings.TrimSpace(periodInput) == "" {
		periodInput = body.ChartPeriod
	}
	period, err := normalizeAppleMusicChartPeriod(periodInput)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	kindInput := body.ChartKind
	if strings.TrimSpace(kindInput) == "" {
		kindInput = body.Kind
	}
	kind, err := normalizeAppleMusicChartKind(kindInput)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	limitInput := body.Limit
	if limitInput <= 0 {
		limitInput = body.ChartLimit
	}
	limit := appleMusicChartLimit(kind, limitInput)
	a.mu.Lock()
	defer a.mu.Unlock()
	rows, err := a.loadSubscriptions()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE"})
		return
	}
	now := a.now()
	id := appleMusicChartSubscriptionID(storefront, period, kind)
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	row := playlistSubscription{
		PlaylistID:      id,
		Name:            appleMusicChartSubscriptionName(storefront, period, kind),
		IntervalHours:   appleMusicChartIntervalHours(period),
		IncludeExisting: true,
		Paused:          !enabled,
		Platform:        appleMusicChartsPlatform,
		Storefront:      storefront,
		ChartPeriod:     period,
		ChartKind:       kind,
		ChartLimit:      limit,
		Enabled:         &enabled,
		NextCheck:       now.UTC().Format(time.RFC3339),
		LastResult:      "已订阅，尚未检查",
	}
	replaced := false
	for i := range rows {
		if rows[i].PlaylistID != id {
			continue
		}
		prev := rows[i]
		if body.Enabled == nil {
			enabled = subscriptionEnabled(prev)
			row.Enabled = &enabled
			row.Paused = !enabled
		}
		row.Seen = prev.Seen
		row.LastChecked = prev.LastChecked
		row.NextCheck = prev.NextCheck
		row.LastResult = prev.LastResult
		if row.NextCheck == "" {
			row.NextCheck = now.UTC().Format(time.RFC3339)
		}
		if row.LastResult == "" {
			row.LastResult = "已订阅，尚未检查"
		}
		rows[i] = row
		replaced = true
		break
	}
	if !replaced {
		rows = append(rows, row)
	}
	if err := a.storeSubscriptions(rows); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE"})
		return
	}
	view := appleMusicChartSubscriptionView(row)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "subscription": view, "playlist_id": id, "storefront": storefront,
		"period": period, "chart_period": period, "chart_kind": kind, "kind": kind,
		"limit": limit, "enabled": enabled,
	})
}

// runAppleMusicChartsSubscriptionNow 立即执行一条排行榜订阅（不影响其周/月排期
// 之外的状态：仍会推进下一次检查时间并持久化已见专辑 ID）。
func (a *App) runAppleMusicChartsSubscriptionNow(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PlaylistID  string `json:"playlist_id"`
		Storefront  string `json:"storefront"`
		Period      string `json:"period"`
		ChartPeriod string `json:"chart_period"`
		ChartKind   string `json:"chart_kind"`
		Kind        string `json:"kind"`
		Limit       int    `json:"limit"`
		ChartLimit  int    `json:"chart_limit"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	limitOverride := body.Limit
	if limitOverride <= 0 {
		limitOverride = body.ChartLimit
	}
	if body.Limit < 0 || body.ChartLimit < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "limit 须为正整数"})
		return
	}
	id := normalizeSubscriptionPlaylistID(body.PlaylistID)
	if id == "" {
		storefront, err := normalizeAppleMusicChartStorefront(body.Storefront)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		periodInput := body.Period
		if strings.TrimSpace(periodInput) == "" {
			periodInput = body.ChartPeriod
		}
		period, err := normalizeAppleMusicChartPeriod(periodInput)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		kindInput := body.ChartKind
		if strings.TrimSpace(kindInput) == "" {
			kindInput = body.Kind
		}
		kind, err := normalizeAppleMusicChartKind(kindInput)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		id = appleMusicChartSubscriptionID(storefront, period, kind)
	}
	result, err := a.runAppleMusicChartsSubscriptionWithLimit(id, true, limitOverride)
	if err != nil {
		writeSubscriptionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// runAppleMusicChartsSubscription 拉取公开榜单，跳过本地曲库已有、本次订阅已见
// 以及仍在途的专辑，然后把剩余专辑交给现有订阅专辑排队路径。
func (a *App) runAppleMusicChartsSubscription(playlistID string, manual bool) (map[string]any, error) {
	return a.runAppleMusicChartsSubscriptionWithLimit(playlistID, manual, 0)
}

// runAppleMusicChartsSubscriptionWithLimit applies an optional per-run limit
// override without changing the persisted subscription's chart_limit.
func (a *App) runAppleMusicChartsSubscriptionWithLimit(playlistID string, manual bool, limitOverride int) (map[string]any, error) {
	playlistID = normalizeSubscriptionPlaylistID(playlistID)
	if !isAppleMusicChartSubscriptionID(playlistID) {
		return nil, errSubscriptionNotFound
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
		if rows[i].PlaylistID == playlistID && isAppleMusicChartSubscription(rows[i]) {
			index = i
			break
		}
	}
	if index < 0 {
		a.mu.Unlock()
		return nil, errSubscriptionNotFound
	}
	row := rows[index]
	row.PlaylistID = playlistID
	if !subscriptionEnabled(row) && !manual {
		a.mu.Unlock()
		return map[string]any{
			"ok": true, "subscription": appleMusicChartSubscriptionView(row),
			"queued": 0, "job_ids": []string{}, "downloaded": false,
		}, nil
	}
	if !subscriptionEnabled(row) && manual {
		a.mu.Unlock()
		return nil, errors.New("订阅已暂停")
	}
	storefront, err := normalizeAppleMusicChartStorefront(row.Storefront)
	if err != nil {
		a.mu.Unlock()
		return nil, err
	}
	period, err := normalizeAppleMusicChartPeriod(row.ChartPeriod)
	if err != nil {
		a.mu.Unlock()
		return nil, err
	}
	kind := appleMusicChartRowKind(row)
	limit := appleMusicChartLimit(kind, row.ChartLimit)
	if limitOverride > 0 {
		limit = appleMusicChartLimit(kind, limitOverride)
	}
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(a.lifecycleContext(), 60*time.Second)
	defer cancel()
	songCount := 0
	var albums []appleMusicChartAlbum
	if kind == appleMusicChartKindSongs {
		var songs []appleMusicChartSong
		songs, err = fetchAppleMusicTopSongs(ctx, storefront, limit)
		if err == nil {
			songCount = len(songs)
			albums, err = resolveAppleMusicChartSongAlbums(ctx, storefront, songs)
		}
	} else {
		albums, err = fetchAppleMusicTopAlbums(ctx, storefront, limit)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || a.lifecycleContext().Err() != nil {
			return nil, err
		}
		now := a.now()
		row.ConsecutiveFailures++
		failurePrefix := "Apple Music 排行榜读取失败，稍后重试："
		if kind == appleMusicChartKindSongs {
			failurePrefix = "Apple Music 热门歌曲所属专辑榜读取失败，稍后重试："
		}
		row.LastResult = failurePrefix + candidateFailureMessage("", err)
		row.NextCheck = now.Add(subscriptionFailureBackoff(row.ConsecutiveFailures)).UTC().Format(time.RFC3339)
		if updateErr := a.updateStoredSubscription(row); updateErr != nil {
			return nil, updateErr
		}
		return nil, err
	}
	albums = attachAppleMusicChartAlbumTracks(ctx, storefront, albums)
	library, err := a.loadPlaylistLibrary()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, id := range row.Seen {
		seen[id] = true
	}
	if row.RetryMissing == nil {
		row.RetryMissing = map[string]string{}
	}
	now := a.now()
	jobIDs := []string{}
	queued, present, skipped := 0, 0, 0
	var reusableCache *subscriptionReusableCache
	for _, album := range albums {
		albumKey := appleMusicChartAlbumKey(album)
		if albumKey == "" || strings.TrimSpace(album.Name) == "" {
			skipped++
			continue
		}
		if library.hasAlbum(album.Artist, album.Name) {
			present++
			delete(row.RetryMissing, albumKey)
			continue
		}
		if seen[albumKey] {
			// 已排队过且仍未入库：冷却期（24 小时）内跳过；旧版本遗留的已见
			// 专辑没有冷却时间，会在下次运行/手动检查时自动补排，避免失败后永远跳过。
			if retryAt, parseErr := time.Parse(time.RFC3339, row.RetryMissing[albumKey]); parseErr == nil && now.Before(retryAt) {
				skipped++
				continue
			}
		}
		if reusableCache == nil {
			reusableCache = &subscriptionReusableCache{}
		}
		albumQueued := false
		if len(album.Tracks) > 0 {
			// 有曲目清单时按单曲任务入队：Qobuz/AM/流媒体链路都按曲名检索，
			// 用专辑名当曲名会导致除同名主打曲外全部匹配失败。
			for index, track := range album.Tracks {
				title := strings.TrimSpace(track.Name)
				if title == "" {
					continue
				}
				artist := strings.TrimSpace(track.Artist)
				if artist == "" {
					artist = album.Artist
				}
				albumName := strings.TrimSpace(track.Album)
				if albumName == "" {
					albumName = album.Name
				}
				duration := ""
				if track.DurationMS > 0 {
					duration = strconv.FormatFloat(float64(track.DurationMS)/1000, 'f', 3, 64)
				}
				trackKey := strings.TrimSpace(track.ID)
				if trackKey == "" {
					trackKey = strconv.Itoa(index + 1)
				}
				members := []playlistTrack{{
					Artist:   artist,
					Title:    title,
					Album:    albumName,
					AlbumID:  album.ID,
					Duration: duration,
				}}
				jobID, reusable, queueErr := a.queueSubscriptionAlbumGroupWithPriority(
					appleMusicChartsJobNamespace, "apple-track-v2:"+albumKey+":"+trackKey, albumName, members, false, reusableCache, workflowPriorityChart,
				)
				if queueErr != nil {
					sort.Strings(row.Seen)
					row.LastResult = "排行榜排队未完成：" + queueErr.Error() + "；尚未下载"
					_ = a.updateStoredSubscription(row)
					return nil, queueErr
				}
				if reusable {
					continue
				}
				jobIDs = append(jobIDs, jobID)
				albumQueued = true
			}
		} else {
			tracks := []playlistTrack{{
				Artist:  album.Artist,
				Title:   album.Name,
				Album:   album.Name,
				AlbumID: album.ID,
			}}
			jobID, reusable, queueErr := a.queueSubscriptionAlbumGroupWithPriority(
				appleMusicChartsJobNamespace, "apple-album:"+albumKey, album.Name, tracks, true, reusableCache, workflowPriorityChart,
			)
			if queueErr != nil {
				sort.Strings(row.Seen)
				row.LastResult = "排行榜排队未完成：" + queueErr.Error() + "；尚未下载"
				_ = a.updateStoredSubscription(row)
				return nil, queueErr
			}
			if !reusable {
				jobIDs = append(jobIDs, jobID)
				albumQueued = true
			}
		}
		if !albumQueued {
			skipped++
			continue
		}
		queued++
		row.RetryMissing[albumKey] = now.Add(24 * time.Hour).UTC().Format(time.RFC3339)
		if !seen[albumKey] {
			row.Seen = append(row.Seen, albumKey)
			seen[albumKey] = true
		}
	}
	sort.Strings(row.Seen)
	row.ConsecutiveFailures = 0
	row.LastChecked = now.UTC().Format(time.RFC3339)
	row.NextCheck = appleMusicChartNextCheck(now, period).Format(time.RFC3339)
	if kind == appleMusicChartKindSongs {
		row.LastResult = fmt.Sprintf(
			"Apple Music 热门歌曲所属专辑榜（%s/%s）共 %d 首歌曲、%d 张所属专辑：已排队 %d 张，已入库 %d 张，跳过 %d 张；尚未下载",
			strings.ToUpper(storefront), period, songCount, len(albums), queued, present, skipped,
		)
	} else {
		row.LastResult = fmt.Sprintf(
			"Apple Music 排行榜（%s/%s）共 %d 张：已排队 %d 张，已入库 %d 张，跳过 %d 张；尚未下载",
			strings.ToUpper(storefront), period, len(albums), queued, present, skipped,
		)
	}
	if err := a.updateStoredSubscription(row); err != nil {
		return nil, err
	}
	return map[string]any{
		"ok": true, "subscription": appleMusicChartSubscriptionView(row),
		"playlist_id": playlistID, "name": row.Name,
		"queued": queued, "job_ids": jobIDs, "downloaded": false,
		"album_count": len(albums), "present": present, "skipped": skipped,
		"chart_kind": kind, "kind": kind, "limit": limit, "song_count": songCount,
		"message": row.LastResult,
	}, nil
}
