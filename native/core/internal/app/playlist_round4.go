package app

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/netproxy"
)

// fetchNetease reads a public playlist. When the detail response only carries
// trackIds, the song names come from /api/v3/song/detail in batches. Nothing
// here downloads audio.
func (a *App) fetchNetease(ctx context.Context, spec remotePlatform, origin, id, cookie, bearer string) (remotePlaylist, error) {
	body, err := a.readPlaylistPage(ctx, spec, origin, id, 0, cookie, bearer)
	if err != nil {
		return remotePlaylist{}, err
	}
	var decoded struct {
		Code     *int `json:"code"`
		Playlist struct {
			ID         any    `json:"id"`
			Name       string `json:"name"`
			TrackCount int    `json:"trackCount"`
			Tracks     []any  `json:"tracks"`
			TrackIDs   []any  `json:"trackIds"`
		} `json:"playlist"`
	}
	if json.Unmarshal(body, &decoded) != nil || decoded.Playlist.Name == "" && len(decoded.Playlist.Tracks) == 0 && len(decoded.Playlist.TrackIDs) == 0 {
		return remotePlaylist{}, errors.New("网易云音乐歌单不存在或未公开")
	}
	if decoded.Playlist.ID != nil && !sameRemoteID(decoded.Playlist.ID, id) {
		return remotePlaylist{}, errors.New("网易云返回了其他歌单")
	}
	if decoded.Code != nil && *decoded.Code != 200 {
		return remotePlaylist{}, errors.New("网易云音乐歌单未公开或需要登录")
	}
	tracks := []playlistTrack{}
	ids := neteaseIDs(decoded.Playlist.TrackIDs)
	rawTracks := neteaseArtists(decoded.Playlist.Tracks)
	truncated := false
	if len(ids) == 0 {
		tracks = rawTracks
	} else {
		byID := make(map[int]playlistTrack, len(ids))
		for _, track := range rawTracks {
			if id := int(track.NeteaseSongID); id > 0 {
				if _, ok := byID[id]; !ok {
					byID[id] = track
				}
			}
		}
		missing := missingNeteaseTrackIDs(ids, decoded.Playlist.Tracks, rawTracks)
		if len(missing) > 0 {
			more, short, detailErr := a.neteaseSongDetails(ctx, spec, origin, missing, cookie, bearer)
			for _, track := range more {
				if id := int(track.NeteaseSongID); id > 0 {
					if _, ok := byID[id]; !ok {
						byID[id] = track
					}
				}
			}
			if detailErr != nil {
				// 单批失败时保留已取到的前缀（含详情里已返回的曲目），
				// 标记不完整供订阅稍后重试，而不是整份丢弃。
				if len(byID) == 0 {
					return remotePlaylist{}, detailErr
				}
				truncated = true
			} else {
				truncated = short
			}
		}
		// 按原始 trackIds 顺序回填，保留重复曲目位置；详情未返回的灰歌/不可用曲目
		// 直接跳过，但不因此标记整份歌单为截断。
		inIDs := make(map[int]bool, len(ids))
		for _, id := range ids {
			inIDs[id] = true
			if track, ok := byID[id]; ok {
				tracks = append(tracks, track)
			}
		}
		for _, track := range rawTracks {
			id := int(track.NeteaseSongID)
			if id == 0 || !inIDs[id] {
				tracks = append(tracks, track)
			}
		}
	}
	// 详情接口返回空 songs（版权下架/灰歌/异常空数组）时不能当成完整的空歌单，
	// 否则会用空列表覆盖本地已有名单和订阅。真实空歌单由 trackCount==0 且无
	// trackIds/tracks 区分。
	if len(tracks) == 0 && (len(ids) > 0 || len(rawTracks) > 0 || decoded.Playlist.TrackCount > 0) {
		return remotePlaylist{}, errors.New("网易云音乐歌单没有可读曲目")
	}
	name := decoded.Playlist.Name
	if name == "" {
		name = spec.Name
	}
	return remotePlaylist{Platform: "netease", ID: id, Name: name, Tracks: tracks, Truncated: truncated}, nil
}

func missingNeteaseTrackIDs(ids []int, rawTracks []any, parsed []playlistTrack) []int {
	if len(parsed) == 0 && len(rawTracks) == 0 {
		return ids
	}
	have := make(map[int]bool, len(parsed)+len(rawTracks))
	for _, track := range parsed {
		if track.NeteaseSongID > 0 {
			have[int(track.NeteaseSongID)] = true
		}
	}
	for _, item := range rawTracks {
		if row, ok := item.(map[string]any); ok {
			if id := wideID(row["id"]); id > 0 {
				have[id] = true
			}
		}
	}
	if len(have) == 0 {
		// 响应未携带任何可核对的曲目 ID 时，绝不按条数盲目截取（会漏掉前面实际缺失的 ID）；
		// 返回全部去重后的 IDs 交由后续批次补查。
		seen := make(map[int]bool, len(ids))
		missing := make([]int, 0, len(ids))
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				missing = append(missing, id)
			}
		}
		return missing
	}
	seen := make(map[int]bool, len(ids))
	missing := make([]int, 0, len(ids))
	for _, id := range ids {
		if !have[id] && !seen[id] {
			seen[id] = true
			missing = append(missing, id)
		}
	}
	return missing
}

func neteaseIDs(raw []any) []int {
	ids := make([]int, 0, len(raw))
	for _, item := range raw {
		switch value := item.(type) {
		case float64:
			if value > 0 && value < 1_000_000_000_000 {
				ids = append(ids, int(value))
			}
		case map[string]any:
			if id := wideID(value["id"]); id > 0 {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func wideID(raw any) int {
	switch value := raw.(type) {
	case float64:
		if value > 0 && value < 1e12 && value == float64(int(value)) {
			return int(value)
		}
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err == nil && parsed > 0 {
			return parsed
		}
	}
	return 0
}

const (
	playlistResponseLimit         = 8 << 20
	playlistSongDetailBatch       = 200
	playlistSongDetailMaxBatches  = 200
	playlistSongDetailWorkers     = 3
	playlistSongDetailThrottle    = 15 * time.Millisecond
	playlistSongDetailBackoffBase = 100 * time.Millisecond
	playlistMaxPages              = 200
)

// playlistHTTPClient 复用共享连接池并继承运行时代理设置，避免并发拉取大歌单时每次新建 Client。
var playlistHTTPClient = &http.Client{
	Timeout: 15 * time.Second,
	Transport: netproxy.Transport(&http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}),
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (a *App) neteaseSongDetails(ctx context.Context, spec remotePlatform, origin string, ids []int, cookie, bearer string) ([]playlistTrack, bool, error) {
	if len(ids) == 0 {
		return nil, false, nil
	}
	// 每批 200 首、上限 200 批（覆盖 40,000 首），配合最多 3 并发 worker 与共享连接池降低风控概率。
	// 任一批失败仍保留所有已成功批次并标记 truncated=true，供订阅稍后补齐。
	totalBatches := (len(ids) + playlistSongDetailBatch - 1) / playlistSongDetailBatch
	capped := false
	if totalBatches > playlistSongDetailMaxBatches {
		totalBatches = playlistSongDetailMaxBatches
		capped = true
	}

	detailForm := func(start, end int) (string, error) {
		query := make([]map[string]int, 0, end-start)
		for _, id := range ids[start:end] {
			query = append(query, map[string]int{"id": id, "v": 0})
		}
		encoded, err := json.Marshal(query)
		if err != nil {
			return "", err
		}
		return "c=" + url.QueryEscape(string(encoded)), nil
	}

	// fetchOnce 负责单次请求与 429/5xx 重试。POST 返回 400/404/405 或空响应时
	// 返回 fallback=true，由调用方降级为每批 100 首的 GET 兜底。
	fetchOnce := func(method, endpoint, formBody string) ([]playlistTrack, bool, error) {
		var detailErr error
		for attempt := 0; attempt < 3; attempt++ {
			var reader io.Reader
			if method == http.MethodPost {
				reader = strings.NewReader(formBody)
			}
			request, reqErr := http.NewRequestWithContext(ctx, method, endpoint, reader)
			if reqErr != nil {
				return nil, false, errors.New("网易云音乐地址无效")
			}
			if method == http.MethodPost {
				request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			body, _, err := a.playlistDoResponse(request, spec.Name, cookie, bearer)
			if err != nil {
				statusErr, ok := err.(*playlistHTTPStatusError)
				if ok && method == http.MethodPost && (statusErr.status == http.StatusBadRequest || statusErr.status == http.StatusNotFound || statusErr.status == http.StatusMethodNotAllowed) {
					return nil, true, nil
				}
				if !ok || (statusErr.status != http.StatusTooManyRequests && statusErr.status < 500) {
					detailErr = err
					break
				}
				if attempt == 2 || ctx.Err() != nil {
					detailErr = err
					break
				}
				delay := playlistSongDetailBackoffBase << attempt
				if statusErr.status == http.StatusTooManyRequests {
					delay *= 2
				}
				if err := playlistSleep(ctx, delay); err != nil {
					return nil, false, err
				}
				continue
			}
			if method == http.MethodPost && len(bytes.TrimSpace(body)) == 0 {
				return nil, true, nil
			}
			var decoded struct {
				Code  *int  `json:"code"`
				Songs []any `json:"songs"`
			}
			if json.Unmarshal(body, &decoded) != nil {
				detailErr = errors.New("网易云音乐歌曲详情无法解析")
				break
			}
			if decoded.Code != nil && *decoded.Code != 200 {
				if (*decoded.Code == http.StatusTooManyRequests || *decoded.Code >= 500) && attempt < 2 && ctx.Err() == nil {
					delay := playlistSongDetailBackoffBase << attempt
					if *decoded.Code == http.StatusTooManyRequests {
						delay *= 2
					}
					if err := playlistSleep(ctx, delay); err != nil {
						return nil, false, err
					}
					continue
				}
				if *decoded.Code == http.StatusTooManyRequests || *decoded.Code >= 500 {
					detailErr = &playlistHTTPStatusError{name: spec.Name, status: *decoded.Code}
				} else {
					detailErr = errors.New("网易云音乐歌曲详情未公开")
				}
				break
			}
			return neteaseArtists(decoded.Songs), false, nil
		}
		return nil, false, detailErr
	}

	fetchBatch := func(start, end int) ([]playlistTrack, error) {
		form, err := detailForm(start, end)
		if err != nil {
			return nil, err
		}
		// 使用 POST 表单提交 c 参数，避免 200 首经 URL 编码后 GET 超过网关长度限制。
		tracks, fallback, err := fetchOnce(http.MethodPost, origin+"/api/v3/song/detail", form)
		if err != nil {
			return nil, err
		}
		if !fallback {
			return tracks, nil
		}
		// 降级兜底：每批 100 首的 GET 请求，保证路径长度可控且按原顺序合并。
		var combined []playlistTrack
		for chunkStart := start; chunkStart < end; chunkStart += 100 {
			chunkEnd := chunkStart + 100
			if chunkEnd > end {
				chunkEnd = end
			}
			chunkForm, formErr := detailForm(chunkStart, chunkEnd)
			if formErr != nil {
				return combined, formErr
			}
			part, _, chunkErr := fetchOnce(http.MethodGet, origin+"/api/v3/song/detail?"+chunkForm, "")
			combined = append(combined, part...)
			if chunkErr != nil {
				return combined, chunkErr
			}
		}
		return combined, nil
	}

	if totalBatches == 1 {
		part, err := fetchBatch(0, len(ids))
		if err != nil {
			return nil, true, err
		}
		return part, false, nil
	}

	batchTracks := make([][]playlistTrack, totalBatches)
	batchErrs := make([]error, totalBatches)
	jobs := make(chan int, totalBatches)
	for batchIndex := 0; batchIndex < totalBatches; batchIndex++ {
		jobs <- batchIndex
	}
	close(jobs)

	workers := playlistSongDetailWorkers
	if totalBatches < workers {
		workers = totalBatches
	}
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			first := true
			for batchIndex := range jobs {
				if ctx.Err() != nil {
					batchErrs[batchIndex] = ctx.Err()
					continue
				}
				if !first {
					if err := playlistSleep(ctx, playlistSongDetailThrottle); err != nil {
						batchErrs[batchIndex] = err
						continue
					}
				}
				first = false
				start := batchIndex * playlistSongDetailBatch
				end := start + playlistSongDetailBatch
				if end > len(ids) {
					end = len(ids)
				}
				batchTracks[batchIndex], batchErrs[batchIndex] = fetchBatch(start, end)
			}
		}()
	}
	wg.Wait()

	totalTracks := 0
	for i := 0; i < totalBatches; i++ {
		totalTracks += len(batchTracks[i])
	}
	tracks := make([]playlistTrack, 0, totalTracks)
	var firstErr error
	for i := 0; i < totalBatches; i++ {
		if batchErrs[i] != nil && firstErr == nil {
			firstErr = batchErrs[i]
		}
		if len(batchTracks[i]) > 0 {
			tracks = append(tracks, batchTracks[i]...)
		}
	}
	if firstErr != nil {
		return tracks, true, firstErr
	}
	return tracks, capped, nil
}

func playlistSleep(ctx context.Context, duration time.Duration) error {
	if duration <= 0 {
		return nil
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// fetchKugouList reads collection_ and gcid_ playlists. A share page that only
// exposes a short preview is marked incomplete and is not treated as the full list.
func (a *App) fetchKugouList(ctx context.Context, origin, id string) (remotePlaylist, error) {
	collectionID := id
	if strings.HasPrefix(id, "gcid_") {
		body, err := a.kugouGET(ctx, kugouShareOrigin(origin)+"/songlist/"+url.PathEscape(id)+"/")
		if err != nil {
			return remotePlaylist{}, err
		}
		payload := kugouEmbedded(body)
		if payload == nil {
			return remotePlaylist{}, errors.New("酷狗分享页没有可解析的完整清单")
		}
		var decoded map[string]any
		if json.Unmarshal(payload, &decoded) != nil {
			return remotePlaylist{}, errors.New("酷狗分享页没有可解析的完整清单")
		}
		collectionID = firstNonEmpty(textField(decoded["encode_gic"]), textField(decoded["global_collection_id"]))
		if info, _ := decoded["info"].(map[string]any); info != nil {
			if list, _ := info["listinfo"].(map[string]any); list != nil && collectionID == "" {
				collectionID = textField(list["global_collection_id"])
			}
		}
		if !strings.HasPrefix(collectionID, "collection_") {
			rows := kugouRows(decoded)
			if len(rows) == 0 {
				return remotePlaylist{}, errors.New("酷狗分享页没有可读曲目")
			}
			return remotePlaylist{Platform: "kugou", ID: id, Name: kugouName(decoded), Tracks: rows, Truncated: true}, nil
		}
	}
	tracks, name, truncated, err := a.kugouCollectionPages(ctx, origin, collectionID)
	if err != nil {
		return remotePlaylist{}, err
	}
	if len(tracks) == 0 {
		return remotePlaylist{}, errors.New("酷狗歌单没有可读曲目")
	}
	return remotePlaylist{Platform: "kugou", ID: id, Name: name, Tracks: tracks, Truncated: truncated}, nil
}

func (a *App) kugouCollectionPages(ctx context.Context, origin, id string) ([]playlistTrack, string, bool, error) {
	var tracks []playlistTrack
	name := "酷狗音乐"
	total := 0
	truncated := false
	for page := 1; page <= playlistMaxPages; page++ {
		endpoint, err := kugouCollectionURL(kugouCollectionOrigin(origin), id, page)
		if err != nil {
			return nil, "", false, err
		}
		body, err := a.kugouGET(ctx, endpoint)
		if err != nil {
			return nil, "", false, err
		}
		part, partName, count, err := decodeKugouCollection(body)
		if err != nil {
			return nil, "", false, err
		}
		if partName != "" {
			name = partName
		}
		if count > 0 {
			total = count
		}
		if len(part) == 0 {
			break
		}
		tracks = append(tracks, part...)
		if total > 0 && len(tracks) >= total {
			return tracks, name, false, nil
		}
		if page == playlistMaxPages {
			truncated = true
		}
	}
	return tracks, name, truncated || total > len(tracks), nil
}

func kugouCollectionURL(origin, id string, page int) (string, error) {
	values := url.Values{}
	values.Set("srcappid", "2919")
	values.Set("clientver", "20000")
	stamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	values.Set("clienttime", stamp)
	values.Set("mid", stamp)
	values.Set("uuid", stamp)
	values.Set("dfid", "-")
	values.Set("uid", "0")
	values.Set("appid", "1058")
	values.Set("token", "")
	values.Set("type", "0")
	values.Set("module", "playlist")
	values.Set("page", strconv.Itoa(page))
	values.Set("pagesize", "100")
	values.Set("global_collection_id", id)
	// Public H5 client signing string from the old reader. It is not a user secret.
	values.Set("signature", kugouSignature(values))
	endpoint, err := url.Parse(strings.TrimRight(origin, "/") + "/v2/get_other_list_file")
	if err != nil {
		return "", errors.New("酷狗地址无效")
	}
	endpoint.RawQuery = values.Encode()
	return endpoint.String(), nil
}

func kugouSignature(values url.Values) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		if key == "signature" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var ordered strings.Builder
	for _, key := range keys {
		ordered.WriteString(key)
		ordered.WriteByte('=')
		ordered.WriteString(values.Get(key))
	}
	const material = "NVPh5oo715z5DIWAeQlhMDsWXXQV4hwt"
	sum := md5.Sum([]byte(material + ordered.String() + material))
	return hex.EncodeToString(sum[:])
}

func decodeKugouCollection(body []byte) ([]playlistTrack, string, int, error) {
	var decoded map[string]any
	if json.Unmarshal(body, &decoded) != nil {
		return nil, "", 0, errors.New("酷狗歌单无法解析")
	}
	if status := intField(decoded["status"]); decoded["status"] != nil && status != 1 {
		return nil, "", 0, errors.New("酷狗歌单未公开")
	}
	data, _ := decoded["data"].(map[string]any)
	if data == nil {
		data = decoded
	}
	rows := kugouRows(data)
	name := kugouName(data)
	total := intField(data["count"])
	if total == 0 {
		total = intField(decoded["count"])
	}
	return rows, name, total, nil
}

func kugouRows(decoded map[string]any) []playlistTrack {
	raw := decoded["info"]
	if info, _ := decoded["info"].(map[string]any); info != nil {
		if songs := info["songs"]; songs != nil {
			raw = songs
		}
	}
	if raw == nil {
		raw = decoded["songs"]
	}
	items, _ := raw.([]any)
	out := make([]playlistTrack, 0, len(items))
	for _, item := range items {
		row, _ := item.(map[string]any)
		if row == nil {
			continue
		}
		title := firstNonEmpty(textField(row["name"]), textField(row["songname"]))
		if title == "" {
			continue
		}
		artist := firstNonEmpty(textField(row["singername"]), joinNames(row["singerinfo"]))
		album := firstNonEmpty(textField(row["album_name"]), textField(row["albumname"]))
		duration := secondsText(row["duration"])
		if duration == "" {
			duration = secondsText(row["timelen"])
		}
		out = append(out, playlistTrack{Title: title, Artist: artist, Album: album, Duration: duration})
	}
	return out
}

func kugouName(decoded map[string]any) string {
	if name := textField(decoded["name"]); name != "" {
		return name
	}
	if info, _ := decoded["info"].(map[string]any); info != nil {
		if list, _ := info["listinfo"].(map[string]any); list != nil {
			if name := textField(list["name"]); name != "" {
				return name
			}
		}
	}
	return "酷狗音乐"
}

func kugouEmbedded(body []byte) []byte {
	text := string(body)
	if json.Valid(body) && (strings.HasPrefix(strings.TrimSpace(text), "{") || strings.HasPrefix(strings.TrimSpace(text), "[")) {
		return body
	}
	for _, marker := range []string{"window.$output =", "var data ="} {
		if raw := embeddedJSON(text, marker); raw != nil {
			return raw
		}
	}
	return nil
}

func (a *App) kugouGET(ctx context.Context, endpoint string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.New("酷狗地址无效")
	}
	return a.playlistDo(request, "酷狗音乐", "", "")
}

func kugouCollectionOrigin(origin string) string {
	if loopbackURL(origin) {
		return origin
	}
	return "https://pubsongscdn.kugou.com"
}

func kugouShareOrigin(origin string) string {
	if loopbackURL(origin) {
		return origin
	}
	return "https://m.kugou.com"
}

// fetchSpotifyEmbed reads the public embed the old client read when the user
// has no token. The result is a preview, not a confirmed complete playlist.
func (a *App) fetchSpotifyEmbed(ctx context.Context, origin, id string) (remotePlaylist, error) {
	endpoint := strings.TrimRight(spotifyEmbedOrigin(origin), "/") + "/embed/playlist/" + url.PathEscape(id)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return remotePlaylist{}, errors.New("Spotify 地址无效")
	}
	body, err := a.playlistDo(request, "Spotify", "", "")
	if err != nil {
		return remotePlaylist{}, err
	}
	raw := scriptJSON(string(body), "__NEXT_DATA__")
	if raw == nil {
		return remotePlaylist{}, errors.New("Spotify 公开嵌入没有可读清单")
	}
	var decoded map[string]any
	if json.Unmarshal(raw, &decoded) != nil {
		return remotePlaylist{}, errors.New("Spotify 公开嵌入没有可读清单")
	}
	entity := spotifyEntity(decoded)
	if entity == nil {
		return remotePlaylist{}, errors.New("Spotify 公开嵌入没有可读清单")
	}
	if uri := textField(entity["uri"]); uri != "" && uri != "spotify:playlist:"+id {
		return remotePlaylist{}, errors.New("Spotify 公开嵌入返回了其他歌单")
	}
	rows := spotifyEmbedRows(entity["trackList"])
	if len(rows) == 0 {
		return remotePlaylist{}, errors.New("Spotify 公开嵌入没有可读曲目")
	}
	name := textField(entity["name"])
	if name == "" {
		name = "Spotify"
	}
	return remotePlaylist{Platform: "spotify", ID: id, Name: name, Tracks: rows, Truncated: true, Preview: true}, nil
}

func spotifyEntity(decoded map[string]any) map[string]any {
	props, _ := decoded["props"].(map[string]any)
	page, _ := props["pageProps"].(map[string]any)
	state, _ := page["state"].(map[string]any)
	data, _ := state["data"].(map[string]any)
	entity, _ := data["entity"].(map[string]any)
	return entity
}

func spotifyEmbedRows(raw any) []playlistTrack {
	items, _ := raw.([]any)
	out := make([]playlistTrack, 0, len(items))
	for _, item := range items {
		row, _ := item.(map[string]any)
		if row == nil {
			continue
		}
		title := firstNonEmpty(textField(row["title"]), textField(row["name"]))
		if title == "" {
			continue
		}
		artist := textField(row["subtitle"])
		if artist == "" {
			artist = joinNames(row["artists"])
		}
		out = append(out, playlistTrack{Title: title, Artist: artist, Album: textField(row["album"]), Duration: millisField(row["duration_ms"])})
	}
	return out
}

func spotifyEmbedOrigin(origin string) string {
	if loopbackURL(origin) {
		return origin
	}
	return "https://open.spotify.com"
}

func embeddedJSON(text, marker string) []byte {
	rest := text
	if marker != "" {
		i := strings.Index(text, marker)
		if i < 0 {
			return nil
		}
		rest = text[i+len(marker):]
	}
	rest = strings.TrimSpace(rest)
	decoder := json.NewDecoder(strings.NewReader(rest))
	var raw json.RawMessage
	if decoder.Decode(&raw) != nil {
		return nil
	}
	return raw
}

func scriptJSON(text, id string) []byte {
	needle := `id="` + id + `"`
	i := strings.Index(text, needle)
	if i < 0 {
		return nil
	}
	rest := text[i:]
	gt := strings.Index(rest, ">")
	if gt < 0 {
		return nil
	}
	return embeddedJSON(rest[gt+1:], "")
}

type playlistHTTPStatusError struct {
	name   string
	status int
}

func (e *playlistHTTPStatusError) Error() string {
	message := e.name + " 没有返回歌单"
	switch e.status {
	case http.StatusUnauthorized:
		return message + "：鉴权失败（HTTP 401），请检查平台凭据或改用公开页面"
	case http.StatusForbidden:
		return message + "：访问被拒绝（HTTP 403），请检查账号权限或凭据"
	default:
		return message
	}
}

func (a *App) playlistDo(request *http.Request, name, cookie, bearer string) ([]byte, error) {
	body, _, err := a.playlistDoResponse(request, name, cookie, bearer)
	return body, err
}

func (a *App) playlistDoResponse(request *http.Request, name, cookie, bearer string) ([]byte, int, error) {
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps")
	if cookie != "" {
		request.Header.Set("Cookie", cookie)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := playlistHTTPClient.Do(request)
	if err != nil {
		return nil, 0, errors.New(name + " 没有连上")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, response.StatusCode, &playlistHTTPStatusError{name: name, status: response.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, playlistResponseLimit+1))
	if err != nil {
		return nil, response.StatusCode, errors.New(name + " 响应不完整")
	}
	if len(body) > playlistResponseLimit {
		return nil, response.StatusCode, errors.New(name + " 响应超过 8MB 上限")
	}
	return body, response.StatusCode, nil
}

func (a *App) fetchPaged(ctx context.Context, spec remotePlatform, platform, origin, id, header, bearer string) (remotePlaylist, error) {
	var tracks []playlistTrack
	var prevPage []playlistTrack
	name := spec.Name
	truncated := false
	pageToken := ""
	seenTokens := map[string]bool{}
	for page := 0; page < playlistMaxPages; page++ {
		payload, err := a.readPlaylistPageWithToken(ctx, spec, origin, id, page, pageToken, header, bearer)
		if err != nil {
			return remotePlaylist{}, err
		}
		part, partName, total, err := decodePlaylistPage(platform, id, payload)
		if err != nil {
			return remotePlaylist{}, err
		}
		if partName != "" {
			name = partName
		}
		if len(part) == 0 {
			// The provider declared more tracks but returned no next page.
			// That is an incomplete list even when it stopped before the
			// pagination cap; treating it as complete would overwrite a full
			// saved playlist with the short prefix.
			truncated = true
			break
		}
		if page > 0 && samePlaylistPage(prevPage, part) {
			// 上游未翻页、重复返回了上一页，立即停止并标记为截断，避免重复追加误判完整。
			truncated = true
			break
		}
		prevPage = part
		tracks = append(tracks, part...)
		if platform == "applemusic" {
			nextPath := extractAppleMusicNextPath(payload)
			if nextPath == "" {
				truncated = false
				break
			}
			if !strings.HasPrefix(nextPath, "/") || strings.HasPrefix(nextPath, "//") || seenTokens[nextPath] {
				truncated = true
				break
			}
			seenTokens[nextPath] = true
			pageToken = nextPath
			truncated = page == playlistMaxPages-1
			continue
		}
		if platform == "youtube" {
			nextToken := extractNextPageToken(payload)
			if nextToken == "" {
				truncated = total > len(tracks)
				break
			}
			if seenTokens[nextToken] {
				truncated = true
				break
			}
			seenTokens[nextToken] = true
			pageToken = nextToken
			truncated = page == playlistMaxPages-1
			continue
		}
		if total <= len(tracks) {
			truncated = false
			break
		}
		truncated = page == playlistMaxPages-1
	}
	if len(tracks) == 0 {
		return remotePlaylist{}, errors.New(spec.Name + " 歌单没有可读曲目")
	}
	return remotePlaylist{Platform: platform, ID: id, Name: name, Tracks: tracks, Truncated: truncated}, nil
}

func extractAppleMusicNextPath(payload []byte) string {
	var body struct {
		Next string `json:"next"`
		Data []struct {
			Relationships struct {
				Tracks struct {
					Next string `json:"next"`
				} `json:"tracks"`
			} `json:"relationships"`
		} `json:"data"`
	}
	if json.Unmarshal(payload, &body) != nil {
		return ""
	}
	if len(body.Data) > 0 {
		if next := strings.TrimSpace(body.Data[0].Relationships.Tracks.Next); next != "" {
			return next
		}
	}
	return strings.TrimSpace(body.Next)
}

func extractNextPageToken(payload []byte) string {
	var body struct {
		NextPageToken string `json:"nextPageToken"`
	}
	if json.Unmarshal(payload, &body) != nil {
		return ""
	}
	return strings.TrimSpace(body.NextPageToken)
}

func samePlaylistPage(a, b []playlistTrack) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
