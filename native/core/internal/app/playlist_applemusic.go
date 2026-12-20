package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const appleMusicWebUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"

var appleMusicLDJSONScript = regexp.MustCompile(`(?is)<script[^>]*type=["']application/ld\+json["'][^>]*>(.*?)</script>`)
var appleMusicISODuration = regexp.MustCompile(`(?i)^P(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?)?$`)

func isLoopbackHostname(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// fetchAppleMusicWeb 读取无需 Developer Token 的 Apple Music 公开歌单页面。
// 生产环境只访问 music.apple.com；测试可传入 loopback origin，并只允许该
// 本机 host/port 内的重定向。所有重定向逐跳校验，严格限制最多 5 次。
func (a *App) fetchAppleMusicWeb(ctx context.Context, origin string, args ...string) (remotePlaylist, error) {
	storefront, id := "", ""
	switch len(args) {
	case 1:
		id = args[0]
	case 2:
		storefront, id = args[0], args[1]
	default:
		return remotePlaylist{}, errors.New("Apple Music 公开页面参数无效")
	}
	base := "https://music.apple.com"
	testOrigin := false
	if loopbackURL(origin) {
		base = strings.TrimRight(strings.TrimSpace(origin), "/")
		testOrigin = true
	}
	parsedBase, err := url.Parse(base)
	if err != nil || parsedBase.Hostname() == "" {
		return remotePlaylist{}, errors.New("Apple Music 公开页面地址无效")
	}
	if !remoteIDOK("applemusic", id) {
		return remotePlaylist{}, errors.New("Apple Music 歌单 ID 无效")
	}
	normalizedStorefront := normalizeAppleMusicStorefront(storefront)
	endpoint := base + "/" + normalizedStorefront + "/playlist/" + url.PathEscape(id)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return remotePlaylist{}, errors.New("Apple Music 公开页面地址无效")
	}
	request.Header.Set("Accept", "text/html,application/xhtml+xml")
	request.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	request.Header.Set("User-Agent", appleMusicWebUserAgent)
	client := &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: appleMusicWebRedirectCheck(parsedBase, testOrigin),
	}
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return remotePlaylist{}, err
		}
		return remotePlaylist{}, errors.New("Apple Music 公开页面读取失败：" + err.Error())
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return remotePlaylist{}, &playlistHTTPStatusError{name: "Apple Music", status: response.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, playlistResponseLimit+1))
	if err != nil {
		return remotePlaylist{}, errors.New("Apple Music 公开页面响应不完整")
	}
	if len(body) > playlistResponseLimit {
		return remotePlaylist{}, errors.New("Apple Music 公开页面响应超过 8MB 上限")
	}
	return parseAppleMusicWebPage(body, id, normalizedStorefront)
}

func appleMusicWebRedirectCheck(initial *url.URL, testOrigin bool) func(*http.Request, []*http.Request) error {
	allowedHost := strings.ToLower(initial.Hostname())
	allowedPort := initial.Port()
	return func(next *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("Apple Music 公开页面重定向次数超过上限")
		}
		if next == nil || next.URL == nil {
			return errors.New("Apple Music 公开页面重定向地址无效")
		}
		if next.URL.User != nil || next.URL.Opaque != "" {
			return errors.New("Apple Music 公开页面拒绝异常重定向")
		}
		scheme := strings.ToLower(next.URL.Scheme)
		host := strings.ToLower(next.URL.Hostname())
		port := next.URL.Port()
		if testOrigin {
			if scheme != "http" || host != allowedHost || port != allowedPort || !isLoopbackHostname(host) {
				return errors.New("Apple Music 公开页面拒绝跨域或非本机重定向")
			}
		} else {
			if scheme != "https" || host != "music.apple.com" || (port != "" && port != "443") {
				return errors.New("Apple Music 公开页面拒绝跨域或非 HTTPS 重定向")
			}
		}
		next.Header.Set("Accept", "text/html,application/xhtml+xml")
		next.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
		next.Header.Set("User-Agent", appleMusicWebUserAgent)
		next.Header.Del("Cookie")
		next.Header.Del("Authorization")
		return nil
	}
}

func parseAppleMusicWebPage(body []byte, id, storefront string) (remotePlaylist, error) {
	text := string(body)
	name := ""
	var rows []playlistTrack
	if raw := scriptJSON(text, "serialized-server-data"); len(raw) > 0 {
		var decoded any
		if json.Unmarshal(raw, &decoded) == nil {
			name = appleMusicSerializedName(decoded, id)
			if strings.TrimSpace(name) == "" {
				name = "Apple Music"
			}
			rows = appleMusicSerializedRows(decoded, id, name)
		}
	}
	if len(rows) == 0 {
		ldName, ldRows := appleMusicLDJSONRows(text, id)
		if ldName != "" {
			name = ldName
		}
		rows = ldRows
	}
	if len(rows) == 0 {
		return remotePlaylist{}, errors.New("Apple Music 公开页面没有可读曲目")
	}
	if strings.TrimSpace(name) == "" {
		name = "Apple Music"
	}
	return remotePlaylist{
		Platform: "applemusic", ID: id, Name: name, Tracks: rows,
		Storefront: normalizeAppleMusicStorefront(storefront),
	}, nil
}

func appleMusicLookup(node map[string]any, key string) any {
	if node == nil {
		return nil
	}
	if value, ok := node[key]; ok && value != nil {
		return value
	}
	if attrs, _ := node["attributes"].(map[string]any); attrs != nil {
		if value, ok := attrs[key]; ok && value != nil {
			return value
		}
	}
	return nil
}

func appleMusicNodeType(node map[string]any) string {
	value := strings.ToLower(strings.TrimSpace(textField(appleMusicLookup(node, "type"))))
	if value == "" {
		value = strings.ToLower(strings.TrimSpace(textField(appleMusicLookup(node, "kind"))))
	}
	return value
}

func appleMusicNodeID(node map[string]any) string {
	for _, key := range []string{"id", "playlistId", "playlistID"} {
		if value := textField(appleMusicLookup(node, key)); value != "" {
			return value
		}
	}
	return ""
}

func appleMusicNodeName(node map[string]any) string {
	for _, key := range []string{"name", "title"} {
		if value := textField(appleMusicLookup(node, key)); value != "" {
			return value
		}
	}
	return ""
}

func appleMusicLinkTitles(raw any) string {
	items, _ := raw.([]any)
	var names []string
	for _, item := range items {
		switch value := item.(type) {
		case string:
			if title := textField(value); title != "" {
				names = append(names, title)
			}
		case map[string]any:
			if title := firstNonEmpty(textField(value["title"]), textField(value["name"])); title != "" {
				names = append(names, title)
			}
		}
	}
	return strings.Join(names, " / ")
}

func appleMusicNodeKind(node map[string]any) string {
	return appleMusicNodeType(node)
}

func appleMusicPlaylistLike(node map[string]any) bool {
	kind := appleMusicNodeKind(node)
	switch kind {
	case "playlist", "playlists", "album", "artist", "section", "shelf", "header":
		return true
	}
	if attrs, _ := node["playlist"].(map[string]any); attrs != nil && appleMusicNodeName(attrs) != "" {
		return true
	}
	return false
}

func appleMusicSerializedName(root any, playlistID string) string {
	best := ""
	var walk func(any)
	walk = func(value any) {
		if best != "" {
			return
		}
		switch node := value.(type) {
		case []any:
			for _, item := range node {
				walk(item)
				if best != "" {
					return
				}
			}
		case map[string]any:
			kind := appleMusicNodeKind(node)
			id := appleMusicNodeID(node)
			name := appleMusicNodeName(node)
			if name != "" {
				if id != "" && id == playlistID && (kind == "playlist" || kind == "") {
					best = name
					return
				}
				if kind == "playlist" && id == "" {
					best = name
					return
				}
			}
			if nested, _ := node["playlist"].(map[string]any); nested != nil {
				if id == "" || appleMusicNodeID(nested) == playlistID {
					if name := appleMusicNodeName(nested); name != "" {
						best = name
						return
					}
				}
			}
			keys := make([]string, 0, len(node))
			for key := range node {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				lower := strings.ToLower(key)
				if strings.Contains(lower, "related") || strings.Contains(lower, "recommend") {
					continue
				}
				walk(node[key])
				if best != "" {
					return
				}
			}
		}
	}
	walk(root)
	return best
}

func appleMusicTrackFromNode(node map[string]any) (playlistTrack, string, bool) {
	if node == nil || appleMusicPlaylistLike(node) {
		return playlistTrack{}, "", false
	}
	kind := appleMusicNodeKind(node)
	switch kind {
	case "playlist", "playlists", "album", "artist", "section", "shelf", "header":
		return playlistTrack{}, "", false
	}
	title := firstNonEmpty(textField(appleMusicLookup(node, "title")), textField(appleMusicLookup(node, "name")))
	if title == "" {
		return playlistTrack{}, "", false
	}
	artist := firstNonEmpty(
		textField(appleMusicLookup(node, "artistName")),
		appleMusicLinkTitles(appleMusicLookup(node, "subtitleLinks")),
		artistField(appleMusicLookup(node, "artists")),
	)
	album := firstNonEmpty(
		textField(appleMusicLookup(node, "albumName")),
		appleMusicLinkTitles(appleMusicLookup(node, "tertiaryLinks")),
		textField(appleMusicLookup(node, "album")),
	)
	duration := firstNonEmpty(
		millisField(appleMusicLookup(node, "duration")),
		millisField(appleMusicLookup(node, "durationInMillis")),
		millisField(appleMusicLookup(node, "durationMs")),
	)
	isTrackType := kind == "song" || kind == "music-video" || kind == "track" || kind == "audio"
	if artist == "" && duration == "" && !isTrackType {
		return playlistTrack{}, "", false
	}
	trackID := appleMusicNodeID(node)
	if trackID == "" {
		if playParams, _ := appleMusicLookup(node, "playParams").(map[string]any); playParams != nil {
			trackID = textField(playParams["id"])
		}
	}
	return playlistTrack{Title: title, Artist: artist, Album: album, Duration: duration}, trackID, true
}

func appendAppleMusicTrack(out *[]playlistTrack, seenIDs, seenKeys map[string]bool, row playlistTrack, trackID string) {
	tuple := strings.ToLower(strings.TrimSpace(row.Title)) + "\x00" +
		strings.ToLower(strings.TrimSpace(row.Artist)) + "\x00" +
		strings.TrimSpace(row.Duration)
	if trackID != "" {
		if seenIDs[trackID] || seenKeys[tuple] {
			return
		}
		seenIDs[trackID] = true
	} else if seenKeys[tuple] {
		return
	}
	seenKeys[tuple] = true
	*out = append(*out, row)
}

func appleMusicSerializedRows(root any, playlistID, playlistName string) []playlistTrack {
	out := make([]playlistTrack, 0)
	seenIDs := map[string]bool{}
	seenKeys := map[string]bool{}
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case []any:
			for _, item := range node {
				walk(item)
			}
		case map[string]any:
			kind := appleMusicNodeKind(node)
			id := appleMusicNodeID(node)
			isPlaylistKind := kind == "playlist" || kind == "playlists"
			if isPlaylistKind {
				if id != "" && id != playlistID {
					return
				}
				name := appleMusicNodeName(node)
				if id == "" && playlistName != "" && name != "" && name != playlistName {
					// 无 ID 的相关/推荐歌单包装对象同样跳过，避免混入其曲目。
					if _, hasItems := node["items"]; hasItems {
						return
					}
					if _, hasSections := node["sections"]; hasSections {
						return
					}
				}
			}
			if !appleMusicPlaylistLike(node) {
				if row, trackID, ok := appleMusicTrackFromNode(node); ok {
					appendAppleMusicTrack(&out, seenIDs, seenKeys, row, trackID)
				}
			}
			keys := make([]string, 0, len(node))
			for key := range node {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				lower := strings.ToLower(key)
				if strings.Contains(lower, "related") || strings.Contains(lower, "recommend") {
					continue
				}
				walk(node[key])
			}
		}
	}
	walk(root)
	return out
}

func appleMusicLDJSONRows(text, playlistID string) (string, []playlistTrack) {
	for _, match := range appleMusicLDJSONScript.FindAllStringSubmatch(text, -1) {
		if len(match) < 2 {
			continue
		}
		var decoded any
		if json.Unmarshal([]byte(strings.TrimSpace(match[1])), &decoded) != nil {
			continue
		}
		name, rows := appleMusicLDJSONNode(decoded)
		if len(rows) > 0 {
			return name, rows
		}
	}
	return "", nil
}

func appleMusicLDJSONType(value any, want string) bool {
	switch typed := value.(type) {
	case string:
		return strings.EqualFold(strings.TrimSpace(typed), want)
	case []any:
		for _, item := range typed {
			if appleMusicLDJSONType(item, want) {
				return true
			}
		}
	}
	return false
}

func appleMusicLDJSONName(value any) string {
	switch typed := value.(type) {
	case string:
		return textField(typed)
	case map[string]any:
		return firstNonEmpty(textField(typed["name"]), textField(typed["@name"]))
	case []any:
		var names []string
		for _, item := range typed {
			if name := appleMusicLDJSONName(item); name != "" {
				names = append(names, name)
			}
		}
		return strings.Join(names, " / ")
	}
	return ""
}

func appleMusicLDJSONNode(root any) (string, []playlistTrack) {
	var foundName string
	var rawTracks []any
	var walk func(any) bool
	walk = func(value any) bool {
		switch node := value.(type) {
		case []any:
			for _, item := range node {
				if walk(item) {
					return true
				}
			}
		case map[string]any:
			if appleMusicLDJSONType(node["@type"], "MusicPlaylist") {
				foundName = textField(node["name"])
				switch tracks := node["track"].(type) {
				case []any:
					rawTracks = append(rawTracks, tracks...)
				case map[string]any:
					rawTracks = append(rawTracks, tracks)
				}
				return len(rawTracks) > 0
			}
			keys := make([]string, 0, len(node))
			for key := range node {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if walk(node[key]) {
					return true
				}
			}
		}
		return false
	}
	walk(root)
	if len(rawTracks) == 0 {
		return foundName, nil
	}
	rows := make([]playlistTrack, 0, len(rawTracks))
	seenIDs := map[string]bool{}
	seenKeys := map[string]bool{}
	for _, item := range rawTracks {
		track, _ := item.(map[string]any)
		if track == nil {
			continue
		}
		title := textField(track["name"])
		if title == "" {
			continue
		}
		artist := firstNonEmpty(appleMusicLDJSONName(track["byArtist"]), appleMusicLDJSONName(track["artist"]))
		album := firstNonEmpty(appleMusicLDJSONName(track["inAlbum"]), appleMusicLDJSONName(track["album"]))
		duration := appleMusicISODurationText(textField(track["duration"]))
		if duration == "" {
			duration = secondsText(track["duration"])
		}
		trackID := firstNonEmpty(textField(track["@id"]), textField(track["url"]), textField(track["identifier"]))
		appendAppleMusicTrack(&rows, seenIDs, seenKeys, playlistTrack{Title: title, Artist: artist, Album: album, Duration: duration}, trackID)
	}
	return foundName, rows
}

func appleMusicISODurationText(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	matches := appleMusicISODuration.FindStringSubmatch(raw)
	if len(matches) == 0 {
		return ""
	}
	total := int64(0)
	units := []int64{3600 * 24, 3600, 60, 1}
	for i := 1; i < len(matches); i++ {
		if matches[i] == "" {
			continue
		}
		value, err := strconv.ParseInt(matches[i], 10, 64)
		if err != nil {
			return ""
		}
		total += value * units[i-1]
	}
	if total <= 0 || total > 24*3600 {
		return ""
	}
	return strconv.FormatInt(total, 10)
}
