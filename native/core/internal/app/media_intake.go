package app

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

const intakeUserAgent = "MusicOps/1.0 (https://github.com/wsdbb72/MusicOps)"

var (
	reOGTitle   = regexp.MustCompile(`(?i)<meta[^>]+property=["']og:title["'][^>]+content=["']([^"']+)["']`)
	reOGDesc    = regexp.MustCompile(`(?i)<meta[^>]+property=["']og:description["'][^>]+content=["']([^"']+)["']`)
	reHTMLTitle = regexp.MustCompile(`(?i)<title[^>]*>([^<]+)</title>`)
)

// detectMediaURLKind 识别音乐链接类型：playlist / album / track。
func detectMediaURLKind(raw string) (kind string, platform string) {
	u := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(u, "qobuz.com"):
		platform = "qobuz"
		if strings.Contains(u, "/album/") {
			return "album", platform
		}
		if strings.Contains(u, "/track/") {
			return "track", platform
		}
		return "playlist", platform
	case strings.Contains(u, "deezer.com"):
		platform = "deezer"
		if strings.Contains(u, "/album/") {
			return "album", platform
		}
		if strings.Contains(u, "/track/") {
			return "track", platform
		}
		return "playlist", platform
	case strings.Contains(u, "music.apple.com"):
		platform = "apple"
		if strings.Contains(u, "/album/") {
			if strings.Contains(u, "i=") {
				return "track", platform
			}
			return "album", platform
		}
		if strings.Contains(u, "/song/") {
			return "track", platform
		}
		return "playlist", platform
	case strings.Contains(u, "open.spotify.com"):
		platform = "spotify"
		if strings.Contains(u, "/album/") {
			return "album", platform
		}
		if strings.Contains(u, "/track/") {
			return "track", platform
		}
		return "playlist", platform
	case strings.Contains(u, "music.163.com"):
		platform = "netease"
		if strings.Contains(u, "/album") {
			return "album", platform
		}
		if strings.Contains(u, "/song") {
			return "track", platform
		}
		return "playlist", platform
	case strings.Contains(u, "y.qq.com"):
		platform = "qq"
		if strings.Contains(u, "/album") {
			return "album", platform
		}
		if strings.Contains(u, "/song") {
			return "track", platform
		}
		return "playlist", platform
	case strings.Contains(u, "qishui.") || strings.Contains(u, "luna.music"):
		platform = "qishui"
		if strings.Contains(u, "track_id=") || strings.Contains(u, "/track") {
			return "track", platform
		}
		return "playlist", platform
	case strings.Contains(u, "kuwo.cn"):
		platform = "kuwo"
		if strings.Contains(u, "/album_detail") {
			return "album", platform
		}
		if strings.Contains(u, "/play_detail") {
			return "track", platform
		}
		return "playlist", platform
	case strings.Contains(u, "kugou.com"):
		platform = "kugou"
		if strings.Contains(u, "/album") {
			return "album", platform
		}
		if strings.Contains(u, "/song") || strings.Contains(u, "/mixsong") {
			return "track", platform
		}
		return "playlist", platform
	case strings.Contains(u, "music.youtube.com") || strings.Contains(u, "youtube.com") || strings.Contains(u, "youtu.be"):
		platform = "youtube"
		if strings.Contains(u, "list=") {
			return "playlist", platform
		}
		return "track", platform
	default:
		return "playlist", "auto"
	}
}

type resolvedMediaMeta struct {
	Artist string `json:"artist"`
	Album  string `json:"album"`
	Title  string `json:"title"`
	Year   string `json:"year"`
}

func httpGetJSON(ctx context.Context, rawURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", intakeUserAgent)
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

func fetchHTMLOGMeta(ctx context.Context, rawURL string) (string, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return "", ""
	}
	html := string(bodyBytes)
	ogTitle, ogDesc := "", ""
	if m := reOGTitle.FindStringSubmatch(html); len(m) > 1 {
		ogTitle = strings.TrimSpace(m[1])
	}
	if m := reOGDesc.FindStringSubmatch(html); len(m) > 1 {
		ogDesc = strings.TrimSpace(m[1])
	}
	if ogTitle == "" {
		if m := reHTMLTitle.FindStringSubmatch(html); len(m) > 1 {
			ogTitle = strings.TrimSpace(m[1])
		}
	}
	return ogTitle, ogDesc
}

func extractTrailingID(rawURL, marker string) string {
	idx := strings.Index(strings.ToLower(rawURL), marker)
	if idx < 0 {
		return ""
	}
	rest := rawURL[idx+len(marker):]
	for _, sep := range []string{"?", "#", "&", "/"} {
		if p := strings.Index(rest, sep); p >= 0 {
			rest = rest[:p]
		}
	}
	return strings.TrimSpace(rest)
}

func extractQueryParam(rawURL, key string) string {
	cleaned := strings.ReplaceAll(rawURL, "/#/", "/")
	u, err := url.Parse(cleaned)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.Query().Get(key))
}

// resolveAlbumOrTrackURL 解析各音乐平台专辑或单曲链接的元数据。
func resolveAlbumOrTrackURL(ctx context.Context, rawURL, kind, platform string) resolvedMediaMeta {
	meta := resolvedMediaMeta{}
	switch platform {
	case "deezer":
		if kind == "album" {
			if id := extractTrailingID(rawURL, "/album/"); id != "" {
				var d struct {
					Title       string `json:"title"`
					ReleaseDate string `json:"release_date"`
					Artist      struct {
						Name string `json:"name"`
					} `json:"artist"`
				}
				if httpGetJSON(ctx, "https://api.deezer.com/album/"+url.PathEscape(id), &d) == nil && d.Title != "" {
					meta.Artist = strings.TrimSpace(d.Artist.Name)
					meta.Album = strings.TrimSpace(d.Title)
					if len(d.ReleaseDate) >= 4 {
						meta.Year = d.ReleaseDate[:4]
					}
					return meta
				}
			}
		} else {
			if id := extractTrailingID(rawURL, "/track/"); id != "" {
				var d struct {
					Title  string `json:"title"`
					Artist struct {
						Name string `json:"name"`
					} `json:"artist"`
					Album struct {
						Title string `json:"title"`
					} `json:"album"`
				}
				if httpGetJSON(ctx, "https://api.deezer.com/track/"+url.PathEscape(id), &d) == nil && d.Title != "" {
					meta.Artist = strings.TrimSpace(d.Artist.Name)
					meta.Title = strings.TrimSpace(d.Title)
					meta.Album = strings.TrimSpace(d.Album.Title)
					return meta
				}
			}
		}
	case "apple":
		id := extractQueryParam(rawURL, "i")
		if id == "" {
			cleaned := strings.Split(strings.Split(rawURL, "?")[0], "#")[0]
			parts := strings.Split(strings.TrimRight(cleaned, "/"), "/")
			if len(parts) > 0 {
				id = parts[len(parts)-1]
			}
		}
		if id != "" {
			var d struct {
				Results []struct {
					ArtistName     string `json:"artistName"`
					CollectionName string `json:"collectionName"`
					TrackName      string `json:"trackName"`
					ReleaseDate    string `json:"releaseDate"`
				} `json:"results"`
			}
			if httpGetJSON(ctx, "https://itunes.apple.com/lookup?id="+url.QueryEscape(id), &d) == nil && len(d.Results) > 0 {
				r := d.Results[0]
				meta.Artist = strings.TrimSpace(r.ArtistName)
				meta.Album = strings.TrimSpace(r.CollectionName)
				meta.Title = strings.TrimSpace(r.TrackName)
				if len(r.ReleaseDate) >= 4 {
					meta.Year = r.ReleaseDate[:4]
				}
				return meta
			}
		}
	case "netease":
		id := extractQueryParam(rawURL, "id")
		if id != "" {
			if kind == "album" {
				var d struct {
					Album struct {
						Name   string `json:"name"`
						Artist struct {
							Name string `json:"name"`
						} `json:"artist"`
					} `json:"album"`
				}
				if httpGetJSON(ctx, "https://music.163.com/api/v1/album/"+url.PathEscape(id), &d) == nil && d.Album.Name != "" {
					meta.Artist = strings.TrimSpace(d.Album.Artist.Name)
					meta.Album = strings.TrimSpace(d.Album.Name)
					return meta
				}
			} else {
				var d struct {
					Songs []struct {
						Name    string `json:"name"`
						Artists []struct {
							Name string `json:"name"`
						} `json:"artists"`
						Album struct {
							Name string `json:"name"`
						} `json:"album"`
					} `json:"songs"`
				}
				if httpGetJSON(ctx, "https://music.163.com/api/song/detail/?ids=["+url.QueryEscape(id)+"]", &d) == nil && len(d.Songs) > 0 {
					s := d.Songs[0]
					meta.Title = strings.TrimSpace(s.Name)
					meta.Album = strings.TrimSpace(s.Album.Name)
					if len(s.Artists) > 0 {
						meta.Artist = strings.TrimSpace(s.Artists[0].Name)
					}
					return meta
				}
			}
		}
	case "spotify":
		var d struct {
			Title string `json:"title"`
		}
		if httpGetJSON(ctx, "https://open.spotify.com/oembed?url="+url.QueryEscape(rawURL), &d) == nil && d.Title != "" {
			if kind == "album" {
				meta.Album = strings.TrimSpace(d.Title)
			} else {
				meta.Title = strings.TrimSpace(d.Title)
			}
			return meta
		}
	case "qobuz":
		// Qobuz 网页端为 SPA，优先尝试抓标题，拿不到则保留 Qobuz ID 作为检索词
		ogTitle, _ := fetchHTMLOGMeta(ctx, rawURL)
		if ogTitle != "" && !strings.EqualFold(ogTitle, "Open Qobuz") {
			if kind == "album" {
				meta.Album = ogTitle
			} else {
				meta.Title = ogTitle
			}
			return meta
		}
		marker := "/album/"
		if kind == "track" {
			marker = "/track/"
		}
		if qid := extractTrailingID(rawURL, marker); qid != "" {
			if kind == "album" {
				meta.Album = qid
			} else {
				meta.Title = qid
			}
			return meta
		}
	}

	// 通用 HTML OG 兜底
	ogTitle, ogDesc := fetchHTMLOGMeta(ctx, rawURL)
	if ogTitle != "" {
		if kind == "album" {
			meta.Album = ogTitle
		} else {
			meta.Title = ogTitle
		}
		if meta.Artist == "" && strings.Contains(ogDesc, " - ") {
			meta.Artist = strings.TrimSpace(strings.SplitN(ogDesc, " - ", 2)[0])
		}
	}
	return meta
}

type mbArtistCandidate struct {
	MBID           string `json:"mbid"`
	Name           string `json:"name"`
	Country        string `json:"country"`
	Disambiguation string `json:"disambiguation"`
	Score          int    `json:"score"`
}

// itunesCountriesFor 按语种选择海外无审查 iTunes 区域（中文优先 TW+HK 绕过大陆平台屏蔽，日文优先 JP）。
func itunesCountriesFor(text string) []string {
	hasKana, hasHan := false, false
	for _, r := range text {
		if (r >= 0x3040 && r <= 0x30FF) {
			hasKana = true
		} else if (r >= 0x4E00 && r <= 0x9FFF) {
			hasHan = true
		}
	}
	if hasKana {
		return []string{"JP", "US"}
	}
	if hasHan {
		return []string{"TW", "HK", "US"}
	}
	return []string{"US"}
}

func mbSearchArtists(ctx context.Context, query string) ([]mbArtistCandidate, error) {
	out := make([]mbArtistCandidate, 0, 10)
	seen := map[string]bool{}

	// 1. MusicBrainz（宽松查询，兼容简繁别名）
	endpoint := "https://musicbrainz.org/ws/2/artist/?query=" + url.QueryEscape(query) + "&fmt=json&limit=6"
	var resp struct {
		Artists []struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			Country        string `json:"country"`
			Disambiguation string `json:"disambiguation"`
			Score          int    `json:"score"`
		} `json:"artists"`
	}
	if err := httpGetJSON(ctx, endpoint, &resp); err == nil {
		for _, item := range resp.Artists {
			if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.Name) == "" {
				continue
			}
			if seen["mb:"+item.ID] {
				continue
			}
			seen["mb:"+item.ID] = true
			out = append(out, mbArtistCandidate{
				MBID:           item.ID,
				Name:           item.Name,
				Country:        item.Country,
				Disambiguation: item.Disambiguation,
				Score:          item.Score,
			})
		}
	}

	// 2. 海外 iTunes（中文自动查 TW/HK 港台区，收录被大陆屏蔽的独立/敏感歌手）
	countries := itunesCountriesFor(query)
	if len(countries) > 2 {
		countries = countries[:2]
	}
	for _, cc := range countries {
		u := "https://itunes.apple.com/search?term=" + url.QueryEscape(query) + "&entity=musicArtist&country=" + cc + "&limit=5"
		var ir struct {
			Results []struct {
				ArtistID         int64  `json:"artistId"`
				ArtistName       string `json:"artistName"`
				PrimaryGenreName string `json:"primaryGenreName"`
			} `json:"results"`
		}
		if httpGetJSON(ctx, u, &ir) != nil {
			continue
		}
		for _, a := range ir.Results {
			name := strings.TrimSpace(a.ArtistName)
			if a.ArtistID <= 0 || name == "" {
				continue
			}
			k := "itunes:" + strings.ToLower(name)
			if seen[k] {
				continue
			}
			seen[k] = true
			disamb := strings.TrimSpace(a.PrimaryGenreName)
			if disamb == "" {
				disamb = "Apple Music " + cc
			}
			out = append(out, mbArtistCandidate{
				MBID:           fmt.Sprintf("itunes-artist:%d", a.ArtistID),
				Name:           name,
				Country:        cc,
				Disambiguation: disamb,
				Score:          90,
			})
		}
	}

	if len(out) > 8 {
		out = out[:8]
	}
	return out, nil
}

type mbReleaseGroup struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	PrimaryType      string   `json:"primary-type"`
	SecondaryTypes   []string `json:"secondary-types"`
	FirstReleaseDate string   `json:"first-release-date"`
}

func fetchITunesArtistReleases(ctx context.Context, artistName, itunesArtistID string) []mbReleaseGroup {
	var out []mbReleaseGroup
	seen := map[string]bool{}
	countries := itunesCountriesFor(artistName)
	if itunesArtistID != "" {
		countries = []string{"TW", "HK", "US"}
	}
	if len(countries) > 2 {
		countries = countries[:2]
	}
	for _, cc := range countries {
		var u string
		if itunesArtistID != "" {
			u = "https://itunes.apple.com/lookup?id=" + url.QueryEscape(itunesArtistID) + "&entity=album&country=" + cc + "&limit=40"
		} else {
			u = "https://itunes.apple.com/search?term=" + url.QueryEscape(artistName) + "&entity=album&country=" + cc + "&limit=25"
		}
		var d struct {
			Results []struct {
				WrapperType    string `json:"wrapperType"`
				CollectionID   int64  `json:"collectionId"`
				ArtistName     string `json:"artistName"`
				CollectionName string `json:"collectionName"`
				ReleaseDate    string `json:"releaseDate"`
			} `json:"results"`
		}
		if httpGetJSON(ctx, u, &d) != nil {
			continue
		}
		for _, it := range d.Results {
			if it.WrapperType != "collection" {
				continue
			}
			title := strings.TrimSpace(it.CollectionName)
			if title == "" {
				continue
			}
			if itunesArtistID == "" && artistName != "" {
				an := strings.ToLower(strings.TrimSpace(it.ArtistName))
				qa := strings.ToLower(strings.TrimSpace(artistName))
				if an != qa && !strings.Contains(an, qa) && !strings.Contains(qa, an) {
					continue
				}
			}
			key := strings.ToLower(title)
			if seen[key] {
				continue
			}
			seen[key] = true
			yr := ""
			if len(it.ReleaseDate) >= 4 {
				yr = it.ReleaseDate[:4]
			}
			out = append(out, mbReleaseGroup{
				ID:               fmt.Sprintf("itunes-%d", it.CollectionID),
				Title:            title,
				PrimaryType:      "Album",
				FirstReleaseDate: yr,
			})
		}
	}
	return out
}

// mbArtistOfficialReleases 拉取歌手权威发行目录：优先 MusicBrainz Album/EP；若不足 3 张自动补齐 Single 及海外 iTunes 港台发行。
func mbArtistOfficialReleases(ctx context.Context, mbid, artistName string) ([]mbReleaseGroup, error) {
	if strings.HasPrefix(mbid, "itunes-artist:") {
		aid := strings.TrimPrefix(mbid, "itunes-artist:")
		all := fetchITunesArtistReleases(ctx, artistName, aid)
		sort.Slice(all, func(i, j int) bool { return all[i].FirstReleaseDate > all[j].FirstReleaseDate })
		return all, nil
	}
	excludedSecondary := map[string]bool{
		"Compilation": true, "Remix": true, "DJ-mix": true,
		"Mixtape/Street": true, "Live": true, "Interview": true,
		"Spokenword": true, "Audiobook": true, "Demo": true,
	}
	var all []mbReleaseGroup
	seen := map[string]bool{}
	collect := func(rtypes []string) error {
		var lastErr error
		for _, rtype := range rtypes {
			endpoint := fmt.Sprintf("https://musicbrainz.org/ws/2/release-group?artist=%s&type=%s&fmt=json&limit=100", url.QueryEscape(mbid), rtype)
			var resp struct {
				ReleaseGroups []mbReleaseGroup `json:"release-groups"`
			}
			if err := httpGetJSON(ctx, endpoint, &resp); err != nil {
				lastErr = err
				continue
			}
			for _, rg := range resp.ReleaseGroups {
				skip := false
				for _, st := range rg.SecondaryTypes {
					if excludedSecondary[st] {
						skip = true
						break
					}
				}
				if skip {
					continue
				}
				key := strings.ToLower(strings.TrimSpace(rg.Title))
				if key == "" || seen[key] {
					continue
				}
				seen[key] = true
				all = append(all, rg)
			}
		}
		if len(all) == 0 && lastErr != nil {
			return lastErr
		}
		return nil
	}
	if err := collect([]string{"album", "ep"}); err != nil {
		return nil, err
	}
	// 若正规专辑/EP 少于 3 张（例如网络/独立/被封禁歌手以单曲为主），自动补充 Single 及海外 iTunes 港台区发行
	if len(all) < 3 {
		_ = collect([]string{"single"})
		if strings.TrimSpace(artistName) != "" {
			for _, it := range fetchITunesArtistReleases(ctx, artistName, "") {
				key := strings.ToLower(strings.TrimSpace(it.Title))
				if key != "" && !seen[key] {
					seen[key] = true
					all = append(all, it)
				}
			}
		}
	}
	sort.Slice(all, func(i, j int) bool {
		return all[i].FirstReleaseDate > all[j].FirstReleaseDate
	})
	return all, nil
}

func shortHash(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])[:10]
}

// intakeURLHandler 处理 POST /v1/intake/url：支持全平台歌单 / 专辑 / 单曲链接的单次入库或周期订阅。
// clampedIntervalHours keeps a caller-supplied check interval inside the
// 1-168 hour range the subscription API documents. An unbounded value would
// overflow time.Duration when multiplied by time.Hour and put NextCheck in
// the past forever.
func clampedIntervalHours(hours, fallback int) int {
	if hours <= 0 {
		return fallback
	}
	if hours > 168 {
		return 168
	}
	return hours
}

func (a *App) intakeURLHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL           string `json:"url"`
		Subscribe     bool   `json:"subscribe"`
		IntervalHours int    `json:"interval_hours"`
		CompleteAlbum *bool  `json:"complete_album"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式不正确"})
		return
	}
	completeAlbum := false
	if body.CompleteAlbum != nil {
		completeAlbum = *body.CompleteAlbum
	}
	rawURL := strings.TrimSpace(body.URL)
	if rawURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请粘贴音乐平台链接"})
		return
	}
	kind, platform := detectMediaURLKind(rawURL)
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()

	// 专辑或单曲链接：解析元数据并直接入队
	if kind == "album" || kind == "track" {
		meta := resolveAlbumOrTrackURL(ctx, rawURL, kind, platform)
		label := strings.TrimSpace(meta.Album)
		if kind == "track" && strings.TrimSpace(meta.Title) != "" {
			label = strings.TrimSpace(meta.Title)
		}
		if label == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "未能从该链接解析出专辑或歌曲信息，请尝试使用「搜专辑」或「搜歌手」"})
			return
		}
		artist := strings.TrimSpace(meta.Artist)
		albumName := strings.TrimSpace(meta.Album)
		if albumName == "" {
			albumName = label
		}
		trackTitle := strings.TrimSpace(meta.Title)
		if trackTitle == "" {
			trackTitle = albumName
		}
		pid := fmt.Sprintf("intake-%s-%s", kind, shortHash(rawURL))
		// Nanoseconds, not seconds: two submissions of the same link in one
		// second must not share a job id, or the second Start fails and its
		// cleanup deletes the playlist file the first job still needs.
		jobID := fmt.Sprintf("intake-%s-%d", shortHash(rawURL), time.Now().UnixNano())
		tracks := []playlistTrack{{
			Artist: artist,
			Title:  trackTitle,
			Album:  albumName,
		}}
		if err := a.queueSubscriptionAlbum(jobID, pid, albumName, tracks, true); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"media_kind": kind,
			"platform":   platform,
			"artist":     artist,
			"album":      albumName,
			"title":      trackTitle,
			"year":       meta.Year,
			"job_id":     jobID,
			"queued":     1,
			"subscribed": false,
		})
		return
	}

	// 歌单链接：复用现有 locate + fetch + (enqueue 或 subscribe)
	locs, err := parsePlaylistLocator(rawURL, "auto")
	if err != nil || len(locs) == 0 {
		msg := "歌单链接解析失败"
		if err != nil {
			msg += "：" + err.Error()
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": msg})
		return
	}
	loc := locs[0]
	remote, err := a.fetchRemotePlaylist(ctx, loc.Platform, loc.PlaylistID, a.playlistBase(loc.Platform))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "歌单拉取失败：" + err.Error()})
		return
	}
	playlistID := fmt.Sprintf("%s-%s", loc.Platform, loc.PlaylistID)
	name := strings.TrimSpace(remote.Name)
	if name == "" {
		name = playlistID
	}
	if body.Subscribe {
		hours := clampedIntervalHours(body.IntervalHours, 6)
		sub := playlistSubscription{
			PlaylistID:      playlistID,
			Name:            name,
			Platform:        loc.Platform,
			RemoteID:        loc.PlaylistID,
			IntervalHours:   hours,
			IncludeExisting: true,
			NextCheck:       time.Now().UTC().Format(time.RFC3339),
		}
		if err := a.updateStoredSubscription(sub); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		go a.runSubscriptionCheck(playlistID, true)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"media_kind":  "playlist",
			"platform":    loc.Platform,
			"playlist_id": playlistID,
			"name":        name,
			"tracks":      len(remote.Tracks),
			"subscribed":  true,
		})
		return
	}

	// 单次入库歌单：按专辑分组入队
	grouped := map[string][]playlistTrack{}
	order := []string{}
	for _, tr := range remote.Tracks {
		key, label := subscriptionTrackGroup(tr)
		if _, exists := grouped[key]; !exists {
			order = append(order, key)
		}
		if tr.Album == "" {
			tr.Album = label
		}
		grouped[key] = append(grouped[key], tr)
	}
	queued := 0
	now := time.Now()
	for i, key := range order {
		trList := grouped[key]
		if len(trList) == 0 {
			continue
		}
		_, label := subscriptionTrackGroup(trList[0])
		jobID := subscriptionJobID(playlistID, label, now, i)
		if err := a.queueSubscriptionAlbum(jobID, playlistID, label, trList, completeAlbum); err == nil {
			queued++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"media_kind":     "playlist",
		"platform":       loc.Platform,
		"playlist_id":    playlistID,
		"name":           name,
		"tracks":         len(remote.Tracks),
		"queued":         queued,
		"subscribed":     false,
		"complete_album": completeAlbum,
	})
}

// intakeArtistSearchHandler 处理 POST /v1/intake/artist/search：MusicBrainz 搜索歌手。
func (a *App) intakeArtistSearchHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query string `json:"query"`
	}
	if err := decode(r, &body); err != nil || strings.TrimSpace(body.Query) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请输入歌手名称"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	artists, err := mbSearchArtists(ctx, strings.TrimSpace(body.Query))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "MusicBrainz 查询失败：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artists": artists})
}

// intakeArtistApplyHandler 处理 POST /v1/intake/artist/apply：按 MusicBrainz 正规专辑/EP 目录单次入库或订阅歌手。
func (a *App) intakeArtistApplyHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MBID          string `json:"mbid"`
		Name          string `json:"name"`
		Subscribe     bool   `json:"subscribe"`
		IntervalHours int    `json:"interval_hours"`
	}
	if err := decode(r, &body); err != nil || strings.TrimSpace(body.MBID) == "" || strings.TrimSpace(body.Name) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少歌手 MBID 或名称"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	releases, err := mbArtistOfficialReleases(ctx, strings.TrimSpace(body.MBID), strings.TrimSpace(body.Name))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "获取歌手专辑目录失败：" + err.Error()})
		return
	}
	pid := "mb-artist-" + strings.TrimSpace(body.MBID)
	queued := 0
	now := time.Now()
	for i, rg := range releases {
		albumTitle := strings.TrimSpace(rg.Title)
		if albumTitle == "" {
			continue
		}
		jobID := subscriptionJobID(pid, albumTitle, now, i)
		tracks := []playlistTrack{{
			Artist: strings.TrimSpace(body.Name),
			Title:  albumTitle,
			Album:  albumTitle,
		}}
		if err := a.queueSubscriptionAlbum(jobID, pid, albumTitle, tracks, true); err == nil {
			queued++
		}
	}
	if body.Subscribe {
		hours := clampedIntervalHours(body.IntervalHours, 24)
		sub := playlistSubscription{
			PlaylistID:      pid,
			Name:            "歌手：" + strings.TrimSpace(body.Name),
			Platform:        "musicbrainz",
			RemoteID:        strings.TrimSpace(body.MBID),
			IntervalHours:   hours,
			IncludeExisting: true,
			LastChecked:     now.UTC().Format(time.RFC3339),
			NextCheck:       now.Add(time.Duration(hours) * time.Hour).UTC().Format(time.RFC3339),
			LastResult:      fmt.Sprintf("已入队 %d 张正规专辑/EP", queued),
		}
		_ = a.updateStoredSubscription(sub)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"artist":     body.Name,
		"mbid":       body.MBID,
		"releases":   len(releases),
		"queued":     queued,
		"subscribed": body.Subscribe,
	})
}

// intakeAlbumHandler 处理 POST /v1/intake/album：按歌手名 + 专辑名 + 可选年份直接入库整张专辑。
func (a *App) intakeAlbumHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Artist string `json:"artist"`
		Album  string `json:"album"`
		Year   string `json:"year"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式不正确"})
		return
	}
	artist := strings.TrimSpace(body.Artist)
	album := strings.TrimSpace(body.Album)
	year := strings.TrimSpace(body.Year)
	if artist == "" || album == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请填写歌手名和专辑名"})
		return
	}
	label := album
	if year != "" {
		label = fmt.Sprintf("%s (%s)", album, year)
	}
	pid := "intake-album-" + shortHash(artist+"|"+label)
	jobID := fmt.Sprintf("intake-album-%s-%d", shortHash(artist+"|"+label), time.Now().UnixNano())
	tracks := []playlistTrack{{
		Artist: artist,
		Title:  album,
		Album:  album,
	}}
	if err := a.queueSubscriptionAlbum(jobID, pid, label, tracks, true); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"artist": artist,
		"album":  label,
		"job_id": jobID,
		"queued": 1,
	})
}
