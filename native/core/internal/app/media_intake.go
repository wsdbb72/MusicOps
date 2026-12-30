package app

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/netproxy"
)

const intakeUserAgent = "MusicOps/1.0 (https://github.com/wsdbb72/MusicOps)"

var (
	reOGTitle   = regexp.MustCompile(`(?i)<meta[^>]+property=["']og:title["'][^>]+content=["']([^"']+)["']`)
	reOGDesc    = regexp.MustCompile(`(?i)<meta[^>]+property=["']og:description["'][^>]+content=["']([^"']+)["']`)
	reHTMLTitle = regexp.MustCompile(`(?i)<title[^>]*>([^<]+)</title>`)
	reValidMBID = regexp.MustCompile(`^(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|itunes-artist:[0-9]{1,20}|netease-artist:[0-9]{1,20})$`)
)

// intakeAllowedDomains 列出了媒体链接解析允许访问的外部音乐平台与元数据域名白名单，
// 防止认证用户通过恶意 URL 触发 SSRF 访问内网或本机服务。
var intakeAllowedDomains = []string{
	"qobuz.com",
	"deezer.com",
	"music.apple.com",
	"itunes.apple.com",
	"open.spotify.com",
	"spotify.com",
	"music.163.com",
	"163cn.tv",
	"y.qq.com",
	"qq.com",
	"qishui.douyin.com",
	"luna.music",
	"kuwo.cn",
	"kugou.com",
	"youtube.com",
	"youtu.be",
	"musicbrainz.org",
	"song.link",
	"odesli.co",
}

func intakeHostMatches(host, domain string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if host == "" || domain == "" {
		return false
	}
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func isIntakePublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		// 拒绝 CGNAT 100.64.0.0/10 与 0.0.0.0/8
		if v4[0] == 0 || (v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127) {
			return false
		}
	}
	return true
}

// validateIntakeFetchURL 严格校验外部抓取 URL：仅允许 http/https、无 userinfo、
// 非 IP 字面量且域名位于白名单音乐平台内。
func validateIntakeFetchURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.User != nil {
		return nil, errors.New("unsupported media URL scheme")
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if host == "" || net.ParseIP(host) != nil {
		return nil, errors.New("media URL host is not an allowed domain")
	}
	for _, domain := range intakeAllowedDomains {
		if intakeHostMatches(host, domain) {
			return parsed, nil
		}
	}
	return nil, fmt.Errorf("media URL host %q is not in allowed platforms", host)
}

func isConfiguredProxyDialAddr(addr string) bool {
	proxyRaw, ok := netproxy.Current()
	if !ok || strings.TrimSpace(proxyRaw) == "" {
		return false
	}
	parsed, err := url.Parse(proxyRaw)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	proxyPort := parsed.Port()
	if proxyPort == "" {
		switch strings.ToLower(parsed.Scheme) {
		case "https":
			proxyPort = "443"
		case "socks5", "socks5h":
			proxyPort = "1080"
		default:
			proxyPort = "80"
		}
	}
	return strings.EqualFold(strings.Trim(host, "[]"), strings.Trim(parsed.Hostname(), "[]")) && port == proxyPort
}

func newSafeIntakeHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	base := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			// 允许拨号到用户显式配置的应用内出站代理，直连目标站点则强制公网 IP 校验防 SSRF。
			if isConfiguredProxyDialAddr(addr) {
				return dialer.DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if !isIntakePublicIP(ip) {
					return nil, fmt.Errorf("blocked non-public IP %s for host %s", ip.String(), host)
				}
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IP resolved for host %s", host)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
		},
	}
	transport := netproxy.Transport(base)
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if _, err := validateIntakeFetchURL(req.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}
}

// detectMediaURLKind 基于解析后的合法 URL 主机名与路径识别音乐链接类型：playlist / album / track。
func detectMediaURLKind(raw string) (kind string, platform string) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "playlist", "auto"
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "playlist", "auto"
	}
	host := strings.ToLower(parsed.Hostname())
	path := strings.ToLower(parsed.Path)
	query := strings.ToLower(parsed.RawQuery)
	frag := strings.ToLower(parsed.Fragment)
	pathAndFrag := path + "#" + frag
	switch {
	case intakeHostMatches(host, "qobuz.com"):
		platform = "qobuz"
		if strings.Contains(path, "/album/") {
			return "album", platform
		}
		if strings.Contains(path, "/track/") {
			return "track", platform
		}
		return "playlist", platform
	case intakeHostMatches(host, "deezer.com"):
		platform = "deezer"
		if strings.Contains(path, "/album/") {
			return "album", platform
		}
		if strings.Contains(path, "/track/") {
			return "track", platform
		}
		return "playlist", platform
	case intakeHostMatches(host, "music.apple.com"):
		platform = "apple"
		if strings.Contains(path, "/album/") {
			if parsed.Query().Get("i") != "" {
				return "track", platform
			}
			return "album", platform
		}
		if strings.Contains(path, "/song/") {
			return "track", platform
		}
		return "playlist", platform
	case intakeHostMatches(host, "open.spotify.com"):
		platform = "spotify"
		if strings.Contains(path, "/album/") {
			return "album", platform
		}
		if strings.Contains(path, "/track/") {
			return "track", platform
		}
		return "playlist", platform
	case intakeHostMatches(host, "music.163.com"):
		platform = "netease"
		if strings.Contains(pathAndFrag, "/album") {
			return "album", platform
		}
		if strings.Contains(pathAndFrag, "/song") {
			return "track", platform
		}
		return "playlist", platform
	case intakeHostMatches(host, "y.qq.com"):
		platform = "qq"
		if strings.Contains(pathAndFrag, "/album") {
			return "album", platform
		}
		if strings.Contains(pathAndFrag, "/song") {
			return "track", platform
		}
		return "playlist", platform
	case intakeHostMatches(host, "qishui.douyin.com") || intakeHostMatches(host, "luna.music"):
		platform = "qishui"
		if strings.Contains(query, "track_id=") || strings.Contains(path, "/track") {
			return "track", platform
		}
		return "playlist", platform
	case intakeHostMatches(host, "kuwo.cn"):
		platform = "kuwo"
		if strings.Contains(path, "/album_detail") {
			return "album", platform
		}
		if strings.Contains(path, "/play_detail") {
			return "track", platform
		}
		return "playlist", platform
	case intakeHostMatches(host, "kugou.com"):
		platform = "kugou"
		if strings.Contains(path, "/album") {
			return "album", platform
		}
		if strings.Contains(path, "/song") || strings.Contains(path, "/mixsong") {
			return "track", platform
		}
		return "playlist", platform
	case intakeHostMatches(host, "youtube.com") || intakeHostMatches(host, "youtu.be"):
		platform = "youtube"
		if parsed.Query().Get("list") != "" {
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
	safeURL, err := validateIntakeFetchURL(rawURL)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, safeURL.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", intakeUserAgent)
	req.Header.Set("Accept", "application/json")
	client := newSafeIntakeHTTPClient(15 * time.Second)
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
	safeURL, err := validateIntakeFetchURL(rawURL)
	if err != nil {
		return "", ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, safeURL.String(), nil)
	if err != nil {
		return "", ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	client := newSafeIntakeHTTPClient(12 * time.Second)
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

// extractReleaseYear 仅当发行日期前缀为 4 位 ASCII 数字时提取年份，避免异常字符串被误截断。
func extractReleaseYear(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) < 4 {
		return ""
	}
	for i := 0; i < 4; i++ {
		if s[i] < '0' || s[i] > '9' {
			return ""
		}
	}
	return s[:4]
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
					meta.Year = extractReleaseYear(d.ReleaseDate)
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
				meta.Year = extractReleaseYear(r.ReleaseDate)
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
	// 以下是自描述的摘要字段：前端无需了解各数据源细节即可展示确信度、来源、地区与作品概况。
	ExactMatch  bool     `json:"exact_match"`
	Sources     []string `json:"sources,omitempty"`
	Region      string   `json:"region,omitempty"`
	Genres      []string `json:"genres,omitempty"`
	ActiveYears string   `json:"active_years,omitempty"`
	AlbumCount  int      `json:"album_count,omitempty"`
	TopSongs    []string `json:"top_songs,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
	NeteaseID   string   `json:"netease_id,omitempty"`

	// source 是候选的主要来源，仅内部排序与去重使用，不参与 JSON 序列化。
	source string
}

// itunesCountriesFor 按语种选择海外无审查 iTunes 区域（中文优先 TW+HK 绕过大陆平台屏蔽，日文优先 JP）。
func itunesCountriesFor(text string) []string {
	hasKana, hasHan := false, false
	for _, r := range text {
		if r >= 0x3040 && r <= 0x30FF {
			hasKana = true
		} else if r >= 0x4E00 && r <= 0x9FFF {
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
	return (&App{}).searchIntakeArtists(ctx, query)
}

// fetchMusicBrainzArtistCandidatesWith 拉取 MusicBrainz 歌手候选；limit 保持为 6 与原行为一致。
func fetchMusicBrainzArtistCandidatesWith(ctx context.Context, query string, getJSON intakeJSONGetter) ([]mbArtistCandidate, error) {
	if getJSON == nil {
		return nil, nil
	}
	endpoint := "https://musicbrainz.org/ws/2/artist/?query=" + url.QueryEscape(strings.TrimSpace(query)) + "&fmt=json&limit=6"
	var resp struct {
		Artists []struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			Country        string `json:"country"`
			Disambiguation string `json:"disambiguation"`
			Score          int    `json:"score"`
		} `json:"artists"`
	}
	if err := getJSON(ctx, endpoint, &resp); err != nil {
		return nil, err
	}
	out := make([]mbArtistCandidate, 0, len(resp.Artists))
	for _, item := range resp.Artists {
		id := strings.TrimSpace(item.ID)
		name := strings.TrimSpace(item.Name)
		if id == "" || name == "" {
			continue
		}
		out = append(out, mbArtistCandidate{
			MBID:           id,
			Name:           name,
			Country:        strings.TrimSpace(item.Country),
			Region:         strings.TrimSpace(item.Country),
			Disambiguation: strings.TrimSpace(item.Disambiguation),
			Score:          item.Score,
			Sources:        []string{artistSourceMusicBrainz},
			source:         artistSourceMusicBrainz,
		})
	}
	return out, nil
}

// fetchITunesArtistCandidatesWith 拉取海外 iTunes 歌手候选；中文自动查 TW/HK 港台区，
// 收录被大陆屏蔽的独立/敏感歌手。
func fetchITunesArtistCandidatesWith(ctx context.Context, query string, getJSON intakeJSONGetter) ([]mbArtistCandidate, error) {
	if getJSON == nil {
		return nil, nil
	}
	query = strings.TrimSpace(query)
	countries := itunesCountriesFor(query)
	if len(countries) > 2 {
		countries = countries[:2]
	}
	out := make([]mbArtistCandidate, 0, len(countries)*5)
	seen := map[string]bool{}
	for _, cc := range countries {
		u := "https://itunes.apple.com/search?term=" + url.QueryEscape(query) + "&entity=musicArtist&country=" + cc + "&limit=5"
		var ir struct {
			Results []struct {
				ArtistID         int64  `json:"artistId"`
				ArtistName       string `json:"artistName"`
				PrimaryGenreName string `json:"primaryGenreName"`
			} `json:"results"`
		}
		if getJSON(ctx, u, &ir) != nil {
			continue
		}
		for _, a := range ir.Results {
			name := strings.TrimSpace(a.ArtistName)
			if a.ArtistID <= 0 || name == "" {
				continue
			}
			// 同一艺人在 TW/HK 两个区域返回相同 artistId，按 ID 去重（名称归一化在合并阶段处理）。
			k := fmt.Sprintf("itunes:%d", a.ArtistID)
			if seen[k] {
				continue
			}
			seen[k] = true
			disamb := strings.TrimSpace(a.PrimaryGenreName)
			if disamb == "" {
				disamb = "Apple Music " + cc
			}
			var genres []string
			if genre := strings.TrimSpace(a.PrimaryGenreName); genre != "" {
				genres = []string{genre}
			}
			out = append(out, mbArtistCandidate{
				MBID:           fmt.Sprintf("itunes-artist:%d", a.ArtistID),
				Name:           name,
				Country:        cc,
				Region:         cc,
				Disambiguation: disamb,
				Score:          90,
				Genres:         genres,
				Sources:        []string{artistSourceITunes},
				source:         artistSourceITunes,
			})
		}
	}
	return out, nil
}

type mbReleaseGroup struct {
	ID               string   `json:"id"`
	UPC              string   `json:"upc,omitempty"`
	Title            string   `json:"title"`
	PrimaryType      string   `json:"primary-type"`
	SecondaryTypes   []string `json:"secondary-types"`
	FirstReleaseDate string   `json:"first-release-date"`
}

func fetchITunesArtistReleases(ctx context.Context, artistName, itunesArtistID string) []mbReleaseGroup {
	return fetchITunesArtistReleasesWith(ctx, artistName, itunesArtistID, httpGetJSON)
}

// itunesArtistCreditMatches 判断 iTunes 搜索返回的合集署名是否属于查询歌手。
// 旧实现使用裸子串包含（strings.Contains），会把查询 "HoneyWorks" 的专辑结果
// 误收 "CHiCO with HoneyWorks" 的作品。新规则：
//  1. 精确大小写折叠相等或 artistnorm 归一化身份相等（Same）直接接受；
//  2. 候选名包含查询作为整词后缀时（例如 "The Beatles" 对 "Beatles"），只有
//     在 artistnorm.Key/Same 证明两者是同一艺人时才接受；缺少同一性证据时
//     拒绝（"CHiCO with HoneyWorks" 与 "HoneyWorks" 的归一化键不同，因此拒绝）。
func itunesArtistCreditMatches(query, candidate string) bool {
	q := strings.TrimSpace(query)
	c := strings.TrimSpace(candidate)
	if q == "" || c == "" {
		return false
	}
	if strings.EqualFold(q, c) {
		return true
	}
	if artistnorm.Same(q, c) {
		return true
	}
	if containsWholeTokenSuffix(c, q) {
		// 整词后缀命中仍须同一性证据；artistnorm.Same 已在上方判断，这里显式记录规则
		// 并在未来增加更多已审核别名时继续复用同一个判定。
		return artistnorm.Same(q, c)
	}
	return false
}

func containsWholeTokenSuffix(candidate, query string) bool {
	candidateTokens := artistNameTokens(candidate)
	queryTokens := artistNameTokens(query)
	if len(queryTokens) == 0 || len(candidateTokens) <= len(queryTokens) {
		return false
	}
	return tokensSuffixEqual(candidateTokens, queryTokens)
}

// releaseGroupIdentityKey 优先使用 MBID/来源 ID，其次 UPC，最后才回退到“标题+发行日期”。
// 只有缺少稳定 ID 时才按标题+日期去重，避免把同名但不同发行（不同 MBID/不同日期）误合并。
func releaseGroupIdentityKey(rg mbReleaseGroup) string {
	if id := strings.ToLower(strings.TrimSpace(rg.ID)); id != "" {
		return "id:" + id
	}
	if upc := strings.ToLower(strings.TrimSpace(rg.UPC)); upc != "" {
		return "upc:" + upc
	}
	title := strings.ToLower(strings.TrimSpace(rg.Title))
	date := strings.TrimSpace(rg.FirstReleaseDate)
	return "title:" + title + "|date:" + date
}

func sortReleaseGroups(all []mbReleaseGroup) {
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].FirstReleaseDate != all[j].FirstReleaseDate {
			return all[i].FirstReleaseDate > all[j].FirstReleaseDate
		}
		ti := strings.ToLower(strings.TrimSpace(all[i].Title))
		tj := strings.ToLower(strings.TrimSpace(all[j].Title))
		if ti != tj {
			return ti < tj
		}
		return strings.ToLower(strings.TrimSpace(all[i].ID)) < strings.ToLower(strings.TrimSpace(all[j].ID))
	})
}

func fetchITunesArtistReleasesWith(ctx context.Context, artistName, itunesArtistID string, getJSON intakeJSONGetter) []mbReleaseGroup {
	if getJSON == nil {
		return nil
	}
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
		if getJSON(ctx, u, &d) != nil {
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
			if itunesArtistID == "" && artistName != "" && !itunesArtistCreditMatches(artistName, it.ArtistName) {
				continue
			}
			yr := extractReleaseYear(it.ReleaseDate)
			rg := mbReleaseGroup{
				ID:               fmt.Sprintf("itunes-%d", it.CollectionID),
				Title:            title,
				PrimaryType:      "Album",
				FirstReleaseDate: yr,
			}
			key := releaseGroupIdentityKey(rg)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, rg)
		}
	}
	return out
}

const (
	// mbReleasePageLimit 是 MusicBrainz release-group 每页条数。
	mbReleasePageLimit = 100
	// mbMaxReleasePages 是每种发行类型最多翻页数（50 × 100 = 5000 组），
	// 达到上限时通过 Truncated 标记显式告知调用方，绝不静默截断。
	mbMaxReleasePages = 50
)

// mbArtistOfficialReleases 保留旧签名供兼容调用；截断状态由
// mbArtistOfficialReleasesReport 返回。
func mbArtistOfficialReleases(ctx context.Context, mbid, artistName string) ([]mbReleaseGroup, error) {
	all, _, err := mbArtistOfficialReleasesReport(ctx, mbid, artistName, httpGetJSON)
	return all, err
}

// mbArtistOfficialReleasesReport 拉取歌手权威发行目录：优先 MusicBrainz Album/EP；
// 若不足 3 张自动补齐 Single 及海外 iTunes 港台发行。返回的 truncated 表示目录在
// 分页上限（mbMaxReleasePages）或中途失败处停止，调用方必须向用户展示该标记。
func mbArtistOfficialReleasesReport(ctx context.Context, mbid, artistName string, getJSON intakeJSONGetter) ([]mbReleaseGroup, bool, error) {
	if strings.HasPrefix(mbid, "itunes-artist:") {
		aid := strings.TrimPrefix(mbid, "itunes-artist:")
		all := fetchITunesArtistReleasesWith(ctx, artistName, aid, getJSON)
		sortReleaseGroups(all)
		return all, false, nil
	}
	if getJSON == nil {
		return nil, false, errors.New("缺少 JSON 抓取器")
	}
	excludedSecondary := map[string]bool{
		"Compilation": true, "Remix": true, "DJ-mix": true,
		"Mixtape/Street": true, "Live": true, "Interview": true,
		"Spokenword": true, "Audiobook": true, "Demo": true,
	}
	all := make([]mbReleaseGroup, 0, 32)
	seen := map[string]bool{}
	truncated := false
	addRelease := func(rg mbReleaseGroup) {
		title := strings.TrimSpace(rg.Title)
		if title == "" {
			return
		}
		rg.Title = title
		key := releaseGroupIdentityKey(rg)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		all = append(all, rg)
	}
	collect := func(rtypes []string) error {
		var lastErr error
		for _, rtype := range rtypes {
			previousShortPage := false
			for page := 0; page < mbMaxReleasePages; page++ {
				if ctx.Err() != nil {
					if len(all) == 0 {
						return ctx.Err()
					}
					truncated = true
					return nil
				}
				offset := page * mbReleasePageLimit
				endpoint := fmt.Sprintf("https://musicbrainz.org/ws/2/release-group?artist=%s&type=%s&fmt=json&limit=%d", url.QueryEscape(mbid), rtype, mbReleasePageLimit)
				if offset > 0 {
					endpoint += fmt.Sprintf("&offset=%d", offset)
				}
				var resp struct {
					ReleaseGroups     []mbReleaseGroup `json:"release-groups"`
					ReleaseGroupCount int              `json:"release-group-count"`
				}
				if err := getJSON(ctx, endpoint, &resp); err != nil {
					if page == 0 {
						lastErr = err
					}
					// 上一页已经不足一页说明已到末尾，后续页请求失败不视为截断。
					if !previousShortPage && (page > 0 || len(all) > 0) {
						truncated = true
					}
					break
				}
				if len(resp.ReleaseGroups) == 0 {
					break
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
					addRelease(rg)
				}
				previousShortPage = len(resp.ReleaseGroups) < mbReleasePageLimit
				if page == mbMaxReleasePages-1 {
					truncated = true
				}
			}
		}
		if len(all) == 0 && lastErr != nil {
			return lastErr
		}
		return nil
	}
	if err := collect([]string{"album", "ep"}); err != nil {
		return nil, truncated, err
	}
	// 若正规专辑/EP 少于 3 张（例如网络/独立/被封禁歌手以单曲为主），自动补充 Single 及海外 iTunes 港台区发行
	if len(all) < 3 {
		_ = collect([]string{"single"})
		if strings.TrimSpace(artistName) != "" {
			for _, it := range fetchITunesArtistReleasesWith(ctx, artistName, "", getJSON) {
				addRelease(it)
			}
		}
	}
	sortReleaseGroups(all)
	return all, truncated, nil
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
		if err := a.queueSubscriptionAlbumWithPriority(jobID, pid, albumName, tracks, true, workflowPrioritySubscriptionSync); err != nil {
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
	storefront := ""
	if loc.Platform == "applemusic" {
		storefront = loc.Storefront
		if strings.TrimSpace(storefront) == "" {
			storefront = appleMusicStorefrontFromURL(rawURL)
		}
	}
	remote, err := a.fetchRemotePlaylistWithStorefront(ctx, loc.Platform, loc.PlaylistID, storefront, a.playlistBase(loc.Platform), true)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "歌单拉取失败：" + err.Error()})
		return
	}
	// 统一使用 playlistSlug，避免 YouTube 等含大写的远程 ID 无法写入 .m3u
	// 并让订阅永久卡在写盘失败。
	playlistID := playlistSlug(fmt.Sprintf("%s-%s", loc.Platform, loc.PlaylistID))
	name := strings.TrimSpace(remote.Name)
	if name == "" {
		name = playlistID
	}
	if body.Subscribe {
		hours := clampedIntervalHours(body.IntervalHours, 6)
		remoteStorefront := ""
		if loc.Platform == "applemusic" {
			remoteStorefront = normalizeAppleMusicStorefront(firstNonEmpty(remote.Storefront, storefront))
		}
		sub := playlistSubscription{
			PlaylistID:      playlistID,
			Name:            name,
			Platform:        loc.Platform,
			RemoteID:        loc.PlaylistID,
			Storefront:      remoteStorefront,
			IntervalHours:   hours,
			IncludeExisting: true,
			NextCheck:       time.Now().UTC().Format(time.RFC3339),
		}
		if err := a.upsertStoredSubscription(sub); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		a.startBackground("subscription-check", func() {
			_, _ = a.runSubscriptionCheck(playlistID, true)
		})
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
		if err := a.queueSubscriptionAlbumWithPriority(jobID, playlistID, label, trList, completeAlbum, workflowPrioritySubscriptionSync); err == nil {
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
	artists, err := a.searchIntakeArtists(ctx, strings.TrimSpace(body.Query))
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
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少歌手 MBID 或名称"})
		return
	}
	mbid := strings.TrimSpace(body.MBID)
	artistName := strings.TrimSpace(body.Name)
	if mbid == "" || artistName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少歌手 MBID 或名称"})
		return
	}
	if !reValidMBID.MatchString(mbid) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "歌手 MBID 格式无效"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	var releases []mbReleaseGroup
	var truncated bool
	artistPlatform := "musicbrainz"
	artistRemoteID := mbid
	if strings.HasPrefix(mbid, "netease-artist:") {
		// 网易云歌手候选：复用现有网易云歌手订阅拉取与分页逻辑，把艺人 ID 一并写入订阅行，
		// 后续周期刷新由 subscriptions.go 通过 ArtistID 调用 fetchNeteaseSubscriptionArtist。
		artistID, idErr := neteaseSubscriptionArtistID(strings.TrimPrefix(mbid, "netease-artist:"))
		if idErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "网易云歌手 ID 无效"})
			return
		}
		remote, fetchErr := a.fetchNeteaseSubscriptionArtist(ctx, artistID)
		if fetchErr != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "获取歌手专辑目录失败：" + fetchErr.Error()})
			return
		}
		releases = neteaseArtistAlbumReleases(remote.Tracks)
		truncated = remote.Truncated
		if strings.TrimSpace(remote.Name) != "" {
			artistName = strings.TrimSpace(remote.Name)
		}
		artistPlatform = "netease"
		artistRemoteID = artistID
	} else {
		var err error
		releases, truncated, err = mbArtistOfficialReleasesReport(ctx, mbid, artistName, httpGetJSON)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "获取歌手专辑目录失败：" + err.Error()})
			return
		}
	}
	pid := "mb-artist-" + strings.ReplaceAll(mbid, ":", "-")
	artistID := ""
	if artistPlatform == "netease" {
		pid = "netease-artist-" + artistRemoteID
		artistID = artistRemoteID
	}
	queued := 0
	now := time.Now()
	for i, rg := range releases {
		albumTitle := strings.TrimSpace(rg.Title)
		if albumTitle == "" {
			continue
		}
		jobID := subscriptionJobID(pid, albumTitle, now, i)
		tracks := []playlistTrack{{
			Artist: artistName,
			Title:  albumTitle,
			Album:  albumTitle,
		}}
		if err := a.queueSubscriptionAlbumWithPriority(jobID, pid, albumTitle, tracks, true, workflowPrioritySubscriptionSync); err == nil {
			queued++
		}
	}
	subscribed := false
	if body.Subscribe {
		hours := clampedIntervalHours(body.IntervalHours, 24)
		lastResult := fmt.Sprintf("已入队 %d 张正规专辑/EP", queued)
		if truncated {
			lastResult += "（专辑目录达到分页上限，结果已截断）"
		}
		sub := playlistSubscription{
			PlaylistID:      pid,
			ArtistID:        artistID,
			Name:            "歌手：" + strings.TrimSpace(artistName),
			Platform:        artistPlatform,
			RemoteID:        artistRemoteID,
			IntervalHours:   hours,
			IncludeExisting: true,
			LastChecked:     now.UTC().Format(time.RFC3339),
			NextCheck:       now.Add(time.Duration(hours) * time.Hour).UTC().Format(time.RFC3339),
			LastResult:      lastResult,
		}
		if err := a.upsertStoredSubscription(sub); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"ok":         false,
				"artist":     body.Name,
				"mbid":       body.MBID,
				"releases":   len(releases),
				"queued":     queued,
				"subscribed": false,
				"error":      "订阅保存失败：" + err.Error(),
			})
			return
		}
		subscribed = true
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"artist":     artistName,
		"mbid":       body.MBID,
		"releases":   len(releases),
		"queued":     queued,
		"subscribed": subscribed,
		"truncated":  truncated,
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
	if err := a.queueSubscriptionAlbumWithPriority(jobID, pid, label, tracks, true, workflowPrioritySubscriptionSync); err != nil {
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
