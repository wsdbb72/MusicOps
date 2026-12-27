package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Apple Music 每周/每月排行榜专辑自动订阅。
//
// 排行榜来自 Apple 公开的 RSS 榜单接口（rss.applemarketingtools.com），
// 不需要账号、Developer Token 或 Music User Token，也不请求音频。抓取到
// 的专辑先与本地曲库和已排队状态去重，再交给现有订阅专辑排队路径
// （queueSubscriptionAlbum），由现有下载流程完成识别、检索与入库。
//
// 排行榜订阅行与普通歌单/歌手订阅共用 subscriptions.json：通过
// Platform=applemusic-charts 与 ChartPeriod 区分，复用现有 next_check /
// last_checked / seen 持久化字段与 runDueSubscriptions 调度循环。

const (
	appleMusicChartsPlatform     = "applemusic-charts"
	appleMusicChartPeriodWeekly  = "weekly"
	appleMusicChartPeriodMonthly = "monthly"
	appleMusicChartWeeklyHours   = 168
	appleMusicChartMonthlyHours  = 720
	appleMusicChartDefaultLimit  = 100
	appleMusicChartMaxLimit      = 200
	// appleMusicChartsJobNamespace 让不同地区/周期的排行榜订阅共享同一套
	// 专辑任务基础 ID，从而在任务在途时复用而不是重复排队。
	appleMusicChartsJobNamespace = "applemusic-charts"
)

// appleMusicChartBaseURL 是公开榜单接口的基址；测试可改为本地 httptest 地址。
var appleMusicChartBaseURL = "https://rss.applemarketingtools.com"

type appleMusicChartAlbum struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Artist string `json:"artist"`
	URL    string `json:"url,omitempty"`
}

var appleMusicChartAlbumURLPattern = regexp.MustCompile(`(?i)/album/(?:[^/?#]+/)?(\d{1,20})(?:[/?#]|$)`)

func normalizeAppleMusicChartStorefront(storefront string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(storefront))
	if len(value) != 2 || value[0] < 'a' || value[0] > 'z' || value[1] < 'a' || value[1] > 'z' {
		return "", errors.New("Apple Music 排行榜地区须为两位字母代码（如 us、jp）")
	}
	return value, nil
}

func normalizeAppleMusicChartPeriod(period string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(period))
	switch value {
	case appleMusicChartPeriodWeekly, appleMusicChartPeriodMonthly:
		return value, nil
	default:
		return "", errors.New("Apple Music 排行榜周期须为 weekly 或 monthly")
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

func appleMusicChartSubscriptionID(storefront, period string) string {
	return appleMusicChartsPlatform + "-" + storefront + "-" + period
}

func isAppleMusicChartSubscription(row playlistSubscription) bool {
	return row.Platform == appleMusicChartsPlatform || strings.TrimSpace(row.ChartPeriod) != ""
}

func isAppleMusicChartSubscriptionID(id string) bool {
	id = normalizeSubscriptionPlaylistID(id)
	return strings.HasPrefix(id, appleMusicChartsPlatform+"-")
}

func appleMusicChartIntervalHours(period string) int {
	if period == appleMusicChartPeriodMonthly {
		return appleMusicChartMonthlyHours
	}
	return appleMusicChartWeeklyHours
}

// appleMusicChartNextCheck 计算下一次检查时间：每周固定 168 小时后；
// 每月对齐到下个月 1 日 00:00 UTC，由现有 NextCheck 持久化字段驱动调度。
func appleMusicChartNextCheck(now time.Time, period string) time.Time {
	now = now.UTC()
	if period == appleMusicChartPeriodMonthly {
		year, month, _ := now.Date()
		return time.Date(year, month+1, 1, 0, 0, 0, 0, time.UTC)
	}
	return now.Add(7 * 24 * time.Hour)
}

func appleMusicChartSubscriptionName(storefront, period string) string {
	periodLabel := "每周"
	if period == appleMusicChartPeriodMonthly {
		periodLabel = "每月"
	}
	return "Apple Music 排行榜 · " + strings.ToUpper(storefront) + " · " + periodLabel
}

func appleMusicChartSubscriptionView(row playlistSubscription) map[string]any {
	seen := row.Seen
	if seen == nil {
		seen = []string{}
	}
	return map[string]any{
		"playlist_id":    row.PlaylistID,
		"platform":       appleMusicChartsPlatform,
		"name":           row.Name,
		"storefront":     row.Storefront,
		"period":         row.ChartPeriod,
		"chart_period":   row.ChartPeriod,
		"enabled":        subscriptionEnabled(row),
		"interval_hours": row.IntervalHours,
		"last_checked":   row.LastChecked,
		"next_check":     row.NextCheck,
		"last_result":    row.LastResult,
		"seen":           seen,
		"seen_count":     len(seen),
	}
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
		base = "https://rss.applemarketingtools.com"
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
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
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

func parseAppleMusicTopAlbums(body []byte) ([]appleMusicChartAlbum, error) {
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
	a.mu.Lock()
	defer a.mu.Unlock()
	rows, err := a.loadSubscriptions()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SUBSCRIPTION_UNAVAILABLE"})
		return
	}
	now := a.now()
	id := appleMusicChartSubscriptionID(storefront, period)
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	row := playlistSubscription{
		PlaylistID:      id,
		Name:            appleMusicChartSubscriptionName(storefront, period),
		IntervalHours:   appleMusicChartIntervalHours(period),
		IncludeExisting: true,
		Paused:          !enabled,
		Platform:        appleMusicChartsPlatform,
		Storefront:      storefront,
		ChartPeriod:     period,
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
		"period": period, "chart_period": period, "enabled": enabled,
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
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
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
		id = appleMusicChartSubscriptionID(storefront, period)
	}
	result, err := a.runAppleMusicChartsSubscription(id, true)
	if err != nil {
		writeSubscriptionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// runAppleMusicChartsSubscription 拉取公开榜单，跳过本地曲库已有、本次订阅已见
// 以及仍在途的专辑，然后把剩余专辑交给现有订阅专辑排队路径。
func (a *App) runAppleMusicChartsSubscription(playlistID string, manual bool) (map[string]any, error) {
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
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(a.lifecycleContext(), 45*time.Second)
	defer cancel()
	albums, err := fetchAppleMusicTopAlbums(ctx, storefront, appleMusicChartDefaultLimit)
	if err != nil {
		if errors.Is(err, context.Canceled) || a.lifecycleContext().Err() != nil {
			return nil, err
		}
		now := a.now()
		row.ConsecutiveFailures++
		row.LastResult = "Apple Music 排行榜读取失败，稍后重试：" + candidateFailureMessage("", err)
		row.NextCheck = now.Add(subscriptionFailureBackoff(row.ConsecutiveFailures)).UTC().Format(time.RFC3339)
		if updateErr := a.updateStoredSubscription(row); updateErr != nil {
			return nil, updateErr
		}
		return nil, err
	}
	library, err := a.loadPlaylistLibrary()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, id := range row.Seen {
		seen[id] = true
	}
	now := a.now()
	jobIDs := []string{}
	queued, present, skipped := 0, 0, 0
	var reusableCache *subscriptionReusableCache
	for _, album := range albums {
		if album.ID == "" || strings.TrimSpace(album.Name) == "" {
			skipped++
			continue
		}
		if seen[album.ID] {
			skipped++
			continue
		}
		if library.hasAlbum(album.Artist, album.Name) {
			present++
			continue
		}
		tracks := []playlistTrack{{
			Artist:  album.Artist,
			Title:   album.Name,
			Album:   album.Name,
			AlbumID: album.ID,
		}}
		if reusableCache == nil {
			reusableCache = &subscriptionReusableCache{}
		}
		jobID, reusable, queueErr := a.queueSubscriptionAlbumGroup(
			appleMusicChartsJobNamespace, "apple-album:"+album.ID, album.Name, tracks, true, reusableCache,
		)
		if queueErr != nil {
			sort.Strings(row.Seen)
			row.LastResult = "排行榜排队未完成：" + queueErr.Error() + "；尚未下载"
			_ = a.updateStoredSubscription(row)
			return nil, queueErr
		}
		if reusable {
			skipped++
			continue
		}
		jobIDs = append(jobIDs, jobID)
		queued++
		row.Seen = append(row.Seen, album.ID)
		seen[album.ID] = true
	}
	sort.Strings(row.Seen)
	row.ConsecutiveFailures = 0
	row.LastChecked = now.UTC().Format(time.RFC3339)
	row.NextCheck = appleMusicChartNextCheck(now, period).Format(time.RFC3339)
	row.LastResult = fmt.Sprintf(
		"Apple Music 排行榜（%s/%s）共 %d 张：已排队 %d 张，已入库 %d 张，跳过 %d 张；尚未下载",
		strings.ToUpper(storefront), period, len(albums), queued, present, skipped,
	)
	if err := a.updateStoredSubscription(row); err != nil {
		return nil, err
	}
	return map[string]any{
		"ok": true, "subscription": appleMusicChartSubscriptionView(row),
		"queued": queued, "job_ids": jobIDs, "downloaded": false,
		"album_count": len(albums), "present": present, "skipped": skipped,
		"message": row.LastResult,
	}, nil
}
