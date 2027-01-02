package app

// Native NetEase streaming: search the catalogue, resolve one song's media
// URL and keep it only when the service hands back lossless FLAC. This is the
// built-in replacement for asking an external engine for the netease source;
// the other platforms stay engine-only, and nothing here pretends a lossy
// file is an album.
//
// The account cookie is required for anything above 320 kbps: an anonymous
// request answers with an mp3 even when lossless is asked for, so the native
// path reports "只有有损音频" instead of downloading a lossy file into a
// library that is FLAC-only by design.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/cookies"
	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/netproxy"
)

const (
	// neteaseHost is the site the cookie is bound to.
	neteaseHost = "music.163.com"
	// neteaseMediaMaxBytes bounds one download. A long lossless track is
	// well under this; anything larger is not the file that was asked for.
	neteaseMediaMaxBytes = 300 << 20
)

// neteaseStreamingRef is the Vault reference for the NetEase cookie. The
// playlist fetcher reads the same value through playlist-sources, so one
// cookie serves both reading a playlist and falling back to one track.
const neteaseStreamingRef = "vault://streaming/netease"

var (
	errNeteaseUnexpectedHTML = errors.New("netease: 返回了网页而不是 JSON")
	errNeteaseUnexpectedJSON = errors.New("netease: 返回的 JSON 为空、截断或结构不符合预期")
)

func neteaseContractError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errNeteaseUnexpectedJSON, fmt.Sprintf(format, args...))
}

// neteaseBases lets a test point the client at a local server. Production
// leaves it nil and uses the official origin.
func (a *App) neteaseBase() string {
	if a != nil && a.neteaseBases != nil {
		if base := strings.TrimRight(a.neteaseBases["api"], "/"); base != "" {
			return base
		}
	}
	return "https://" + neteaseHost
}

const (
	neteaseDesktopOS     = "pc"
	neteaseDesktopAppver = "8.10.35"
)

// neteaseHTTPClient 复用共享连接池并继承运行时代理，保留 15s 超时与禁重定向策略。
var neteaseHTTPClient = &http.Client{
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

func withNeteaseDesktopCookieHints(header string) string {
	header = strings.TrimSpace(header)
	if header == "" {
		return ""
	}
	hasOS := false
	hasAppver := false
	for _, part := range strings.Split(header, ";") {
		name, _, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "os":
			hasOS = true
		case "appver":
			hasAppver = true
		}
	}
	if !hasOS {
		header += "; os=" + neteaseDesktopOS
		if !hasAppver {
			header += "; appver=" + neteaseDesktopAppver
		}
	}
	return header
}

// neteaseCookie returns the saved Cookie header for NetEase, or "".
func (a *App) neteaseCookie() string {
	if a == nil || a.vault == nil {
		return ""
	}
	raw, found, err := a.vault.Get(neteaseStreamingRef, neteaseHost)
	if err != nil || !found || raw == "" {
		return ""
	}
	parsed, err := cookies.Unmarshal(raw)
	if err != nil {
		return ""
	}
	now := time.Now()
	if a.now != nil {
		now = a.now()
	}
	header, err := cookies.Header(parsed, "/", now)
	if err != nil {
		return ""
	}
	return withNeteaseDesktopCookieHints(header)
}

func neteaseCookieDomainAllowed(domain string) (string, bool) {
	normalized := strings.ToLower(strings.TrimLeft(strings.TrimSpace(domain), "."))
	if normalized == "" {
		return neteaseHost, true
	}
	if normalized == neteaseHost || normalized == "163.com" || strings.HasSuffix(normalized, ".163.com") {
		return normalized, true
	}
	return "", false
}

func neteaseHTTPToVaultCookie(c *http.Cookie, now time.Time) (cookies.Cookie, bool) {
	if c == nil || c.MaxAge < 0 {
		return cookies.Cookie{}, false
	}
	name := strings.TrimSpace(c.Name)
	value := c.Value
	if name == "" || strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n;\x00") {
		return cookies.Cookie{}, false
	}
	domain, ok := neteaseCookieDomainAllowed(c.Domain)
	if !ok {
		return cookies.Cookie{}, false
	}
	var exp *float64
	if c.MaxAge > 0 {
		v := float64(now.Add(time.Duration(c.MaxAge) * time.Second).Unix())
		exp = &v
	} else if !c.Expires.IsZero() {
		if !c.Expires.After(now) {
			return cookies.Cookie{}, false
		}
		v := float64(c.Expires.Unix())
		exp = &v
	}
	path := strings.TrimSpace(c.Path)
	if path == "" || !strings.HasPrefix(path, "/") {
		path = "/"
	}
	sameSite := ""
	switch c.SameSite {
	case http.SameSiteLaxMode:
		sameSite = "lax"
	case http.SameSiteStrictMode:
		sameSite = "strict"
	case http.SameSiteNoneMode:
		sameSite = "no_restriction"
	}
	return cookies.Cookie{
		Name:           name,
		Value:          value,
		Domain:         domain,
		Path:           path,
		Secure:         c.Secure,
		ExpirationDate: exp,
		HTTPOnly:       c.HttpOnly,
		SameSite:       sameSite,
		HostOnly:       strings.TrimSpace(c.Domain) == "",
	}, true
}

// mergeNeteaseSetCookies 将网易云响应下发的新 MUSIC_U / __csrf / NMTID 安全合并回写 Vault，
// 防止长期运行过程中服务端轮换会话凭证后本地仍携带旧值导致掉线。
func (a *App) mergeNeteaseSetCookies(respCookies []*http.Cookie) {
	if a == nil || a.vault == nil || len(respCookies) == 0 {
		return
	}
	now := time.Now()
	if a.now != nil {
		now = a.now()
	}
	updates := map[string]cookies.Cookie{}
	for _, c := range respCookies {
		if c == nil {
			continue
		}
		switch c.Name {
		case "MUSIC_U", "__csrf", "NMTID":
		default:
			continue
		}
		converted, ok := neteaseHTTPToVaultCookie(c, now)
		if !ok {
			continue
		}
		// 统一使用根路径，确保 cookies.Header(parsed, "/", now) 对所有 API 路径生效。
		converted.Path = "/"
		updates[converted.Name] = converted
	}
	if len(updates) == 0 {
		return
	}
	a.neteaseCookieMu.Lock()
	defer a.neteaseCookieMu.Unlock()
	raw, found, err := a.vault.Get(neteaseStreamingRef, neteaseHost)
	if err != nil || !found || raw == "" {
		return
	}
	existing, err := cookies.Unmarshal(raw)
	if err != nil {
		return
	}
	indexByName := make(map[string]int, len(existing))
	for i, item := range existing {
		indexByName[item.Name] = i
	}
	changed := false
	criticalChanged := false
	for _, name := range []string{"MUSIC_U", "__csrf", "NMTID"} {
		updated, ok := updates[name]
		if !ok {
			continue
		}
		if idx, exists := indexByName[name]; exists {
			if existing[idx].Value == updated.Value {
				continue
			}
			existing[idx] = updated
		} else {
			existing = append(existing, updated)
		}
		changed = true
		if name == "MUSIC_U" {
			criticalChanged = true
		}
	}
	if !changed {
		return
	}
	if !criticalChanged && !a.neteaseCookieSavedAt.IsZero() && now.Sub(a.neteaseCookieSavedAt) < 10*time.Second {
		return
	}
	encoded, err := cookies.Marshal(existing)
	if err != nil {
		return
	}
	if _, err := a.vault.Set(neteaseStreamingRef, encoded, neteaseHost); err == nil {
		a.neteaseCookieSavedAt = now
	}
}

// neteaseSaved reports whether a cookie is stored, without reading it.
func (a *App) neteaseSaved() bool {
	_, found, err := a.vault.Get(neteaseStreamingRef, neteaseHost)
	return err == nil && found
}

type neteaseHTTPError struct {
	operation string
	status    int
}

func (e *neteaseHTTPError) Error() string {
	return "netease: " + e.operation + "返回 " + strconv.Itoa(e.status)
}

func classifyNeteaseFailure(err error) string {
	if err == nil {
		return downloadpolicy.ClassNoResult
	}
	// Cancellation is not a terminal no-result. acquireFallback rechecks the
	// context after every source and propagates it before committing a skip.
	if errors.Is(err, context.Canceled) {
		return downloadpolicy.ClassNetwork
	}
	if errors.Is(err, errNeteaseUnexpectedHTML) || errors.Is(err, errNeteaseUnexpectedJSON) {
		return downloadpolicy.ClassNetwork
	}
	var syntaxError *json.SyntaxError
	var typeError *json.UnmarshalTypeError
	if errors.As(err, &syntaxError) || errors.As(err, &typeError) {
		return downloadpolicy.ClassNetwork
	}
	var httpErr *neteaseHTTPError
	if errors.As(err, &httpErr) {
		if httpErr.status == http.StatusTooManyRequests || httpErr.status == http.StatusMethodNotAllowed {
			return downloadpolicy.ClassRateLimited
		}
		if httpErr.status == http.StatusUnauthorized || httpErr.status == http.StatusForbidden {
			return downloadpolicy.ClassAuth
		}
		if httpErr.status == http.StatusRequestTimeout || httpErr.status >= 500 {
			return downloadpolicy.ClassNetwork
		}
		return downloadpolicy.ClassNoResult
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return downloadpolicy.ClassNetwork
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return downloadpolicy.ClassNetwork
	}
	return downloadpolicy.ClassNoResult
}

// neteaseGet performs one read against the API with the headers the web
// client sends. Without them the service answers HTML instead of JSON.
func (a *App) neteaseGet(ctx context.Context, endpoint, cookie string) ([]byte, error) {
	body, respCookies, err := a.neteaseGetWithCookies(ctx, endpoint, cookie)
	if err != nil {
		return nil, err
	}
	if len(respCookies) > 0 {
		a.mergeNeteaseSetCookies(respCookies)
	}
	return body, nil
}

func (a *App) neteaseGetWithCookies(ctx context.Context, endpoint, cookie string) ([]byte, []*http.Cookie, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Referer", "https://"+neteaseHost+"/")
	request.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36")
	if cookie != "" {
		request.Header.Set("Cookie", cookie)
	}
	response, err := neteaseHTTPClient.Do(request)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, nil, &neteaseHTTPError{operation: "服务", status: response.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return nil, nil, err
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil, nil, errNeteaseUnexpectedJSON
	}
	if body[0] == '<' {
		return nil, nil, errNeteaseUnexpectedHTML
	}
	if !json.Valid(body) {
		return nil, nil, errNeteaseUnexpectedJSON
	}
	if body[0] != '{' {
		return nil, nil, neteaseContractError("顶层必须是 JSON 对象")
	}
	return body, response.Cookies(), nil
}

// neteaseSong is one search hit.
type neteaseSong struct {
	ID              int64
	Name            string
	Artists         []string
	Album           string
	DurationMS      int
	AlbumID         int64
	TrackNumber     int
	PublishTime     int64
	CoverURL        string
	CatalogVerified bool
}

// neteaseSearchItem is the search shape shared by direct-song lookup and
// original-release artwork lookup.
type neteaseSearchItem struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	No      int    `json:"no"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
	Album struct {
		Name        string `json:"name"`
		ID          int64  `json:"id"`
		Size        int    `json:"size"`
		PicURL      string `json:"picUrl"`
		PublishTime int64  `json:"publishTime"`
	} `json:"album"`
	Duration int `json:"duration"`
}

// requiredNeteaseField separates a missing/null JSON member from a valid empty
// value. A malformed contract is retryable; an explicit empty songs array is a
// genuine no-result answer.
func requiredNeteaseField(raw []byte, field, operation string) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, neteaseContractError("%s响应不是 JSON 对象：%v", operation, err)
	}
	value, ok := object[field]
	if !ok {
		return nil, neteaseContractError("%s响应缺少 %s 字段", operation, field)
	}
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return nil, neteaseContractError("%s响应的 %s 字段为 null", operation, field)
	}
	return value, nil
}

func decodeNeteaseSearch(body []byte) (int, []neteaseSearchItem, error) {
	var envelope struct {
		Code *int `json:"code"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return 0, nil, neteaseContractError("搜索响应结构异常：%v", err)
	}
	code := 0
	if envelope.Code != nil {
		code = *envelope.Code
	}
	if code != 0 && code != 200 {
		// Surface NetEase's embedded application code (notably 405 rate limiting)
		// before looking for fields that such a response omits.
		return code, nil, &neteaseHTTPError{operation: "搜索", status: code}
	}
	resultRaw, err := requiredNeteaseField(body, "result", "搜索")
	if err != nil {
		return 0, nil, err
	}
	songsRaw, err := requiredNeteaseField(resultRaw, "songs", "搜索")
	if err != nil {
		return 0, nil, err
	}
	var songs []neteaseSearchItem
	if err := json.Unmarshal(songsRaw, &songs); err != nil {
		return 0, nil, neteaseContractError("搜索 songs 结构异常：%v", err)
	}
	return code, songs, nil
}

// neteaseSearchSong finds the best match for a query. A hit counts only when
// the folded title equals the query's expected title and every credited
// source artist matches; otherwise nothing is returned and the caller records
// "no result".
func (a *App) neteaseSearchSong(ctx context.Context, plan SearchPlan) (*neteaseSong, error) {
	query := strings.TrimSpace(plan.Query)
	if plan.PlaylistTrack != "" {
		query = strings.TrimSpace(plan.ExpectedArtist + " " + plan.PlaylistTrack)
	}
	if query == "" {
		query = strings.TrimSpace(plan.ExpectedArtist + " " + plan.ExpectedTitle)
	}
	if query == "" {
		return nil, nil
	}
	_, songs, err := a.neteaseSearchSongs(ctx, query, 10)
	if err != nil {
		return nil, err
	}
	wantTitle := foldTagText(firstNonEmpty(plan.PlaylistTrack, plan.ExpectedTitle))
	if wantTitle == "" {
		wantTitle = foldTagText(plan.Query)
	}
	wantParts := splitPlaylistArtists(plan.ExpectedArtist)
	best := (*neteaseSong)(nil)
	var durable *neteaseSong
	preferred := make([]*neteaseSong, 0, 2)
	ambiguous := false
	for _, item := range songs {
		if item.ID <= 0 || strings.TrimSpace(item.Name) == "" {
			continue
		}
		if plan.NeteaseSongID > 0 && item.ID != plan.NeteaseSongID {
			continue
		}
		if wantTitle != "" && foldTagText(item.Name) != wantTitle {
			continue
		}
		if plan.ExpectedDuration > 0 && item.Duration > 0 &&
			!neteaseDurationAccepted(int64(item.Duration)-int64(plan.ExpectedDuration)*1000, true) {
			continue
		}
		// Reject recording-version or language variants whether the qualifier is
		// on the track title or only on the release/album name. Single-track
		// searches have no expected album, so the requested title is the anchor.
		expectedVersionText := strings.TrimSpace(firstNonEmpty(plan.PlaylistTrack, plan.ExpectedTitle))
		if plan.PlaylistTrack != "" {
			if album := strings.TrimSpace(plan.ExpectedTitle); album != "" && normalizeKey(album) != normalizeKey(expectedVersionText) {
				expectedVersionText += " " + album
			}
		}
		if streamVersionConflict(firstNonEmpty(plan.PlaylistTrack, plan.ExpectedTitle), item.Name) ||
			streamAlbumVersionConflict(expectedVersionText, item.Album.Name) {
			continue
		}
		artists := make([]string, 0, len(item.Artists))
		for _, artist := range item.Artists {
			if name := strings.TrimSpace(artist.Name); name != "" {
				artists = append(artists, name)
			}
		}
		artistMatch := len(wantParts) == 0 || streamCatalogArtistsMatch(plan.ExpectedArtist, strings.Join(artists, " / "))
		if plan.PlaylistTrack != "" && !(plan.NeteaseSongID > 0 && item.ID == plan.NeteaseSongID) {
			artistMatch = artistMatch && normalizeKey(item.Album.Name) == normalizeKey(plan.ExpectedTitle)
		}
		if !artistMatch || len(artists) == 0 {
			continue
		}
		candidate := &neteaseSong{ID: item.ID, Name: item.Name, Artists: artists, Album: item.Album.Name, DurationMS: item.Duration, AlbumID: item.Album.ID, TrackNumber: item.No, PublishTime: item.Album.PublishTime, CoverURL: item.Album.PicURL, CatalogVerified: true}
		if plan.NeteaseSongID > 0 && item.ID == plan.NeteaseSongID {
			durable = candidate
			continue
		}
		// Prefer the first exact match: the catalogue ranks by relevance and
		// the title/artist check above already rejected the rest.
		if plan.PlaylistTrack != "" && best != nil && (best.AlbumID != candidate.AlbumID || best.ID != candidate.ID) {
			ambiguous = true
			continue
		}
		if best == nil {
			best = candidate
		}
		if plan.PlaylistTrack == "" {
			preferred = append(preferred, candidate)
		}
	}
	if durable != nil {
		// A durable id from the playlist is stronger evidence than duplicate
		// album labels, which NetEase often shares across reissues.
		return durable, nil
	}
	if plan.NeteaseSongID > 0 {
		// The requested recording id is not in this result set; never replace
		// it with another same-title version.
		return nil, nil
	}
	if plan.PlaylistTrack == "" && len(preferred) > 0 {
		chosen := preferred[0]
		if plan.ExpectedDuration > 0 {
			target := plan.ExpectedDuration * 1000
			distance := func(song *neteaseSong) int {
				delta := song.DurationMS - target
				if delta < 0 {
					return -delta
				}
				return delta
			}
			bestDistance := distance(chosen)
			for _, candidate := range preferred[1:] {
				if d := distance(candidate); d < bestDistance {
					chosen, bestDistance = candidate, d
				}
			}
		}
		return chosen, nil
	}
	if ambiguous {
		return nil, errors.New("网易云返回多个同名录音，无法唯一确认发行版")
	}
	return best, nil
}

type neteaseMediaEndpoint struct {
	URL   string
	Type  string
	Level string
	BR    int
}

// neteaseLosslessLevels 是网易云无损音质探测顺序：先请求 Hi-Res 层，再回退 CD 无损层。
var neteaseLosslessLevels = []string{"hires", "lossless"}

// neteaseV1URLAtLevel queries exactly one quality tier. The caller decides
// whether the returned audio is genuine Hi-Res or should fall back to 44.1k.
func (a *App) neteaseV1URLAtLevel(ctx context.Context, song *neteaseSong, level string) (neteaseMediaEndpoint, bool, error) {
	cookie := a.neteaseCookie()
	ids := "[" + strconv.FormatInt(song.ID, 10) + "]"
	values := "ids=" + url.QueryEscape(ids) + "&level=" + url.QueryEscape(level) + "&encodeType=flac"
	body, err := a.neteaseGet(ctx, a.neteaseBase()+"/api/song/enhance/player/url/v1?"+values, cookie)
	if err != nil {
		return neteaseMediaEndpoint{}, false, err
	}
	dataRaw, contractErr := requiredNeteaseField(body, "data", "音源地址")
	if contractErr != nil {
		return neteaseMediaEndpoint{}, false, contractErr
	}
	var data []struct {
		URL   string `json:"url"`
		Type  string `json:"type"`
		Code  int    `json:"code"`
		Level string `json:"level"`
		BR    int    `json:"br"`
	}
	if contractErr := json.Unmarshal(dataRaw, &data); contractErr != nil {
		return neteaseMediaEndpoint{}, false, neteaseContractError("音源地址 data 结构异常：%v", contractErr)
	}
	if len(data) == 0 {
		return neteaseMediaEndpoint{}, false, nil
	}
	item := data[0]
	if item.Code != 0 && item.Code != 200 {
		return neteaseMediaEndpoint{}, false, nil
	}
	if strings.TrimSpace(item.URL) == "" {
		return neteaseMediaEndpoint{}, false, nil
	}
	return neteaseMediaEndpoint{
		URL: item.URL, Type: strings.ToLower(strings.TrimSpace(item.Type)),
		Level: strings.ToLower(strings.TrimSpace(item.Level)), BR: item.BR,
	}, true, nil
}

func neteaseEndpointLossless(ep neteaseMediaEndpoint) (string, bool) {
	actualType, actualLevel := ep.Type, ep.Level
	lossless := actualType == "flac" || actualType == "alac" || actualLevel == "hires" || actualLevel == "lossless"
	if !lossless {
		if actualType == "" {
			actualType = "mp3"
		}
		return actualType, false
	}
	if actualType == "" {
		actualType = "flac"
	}
	return actualType, true
}

// neteaseLossyURL walks the lossy quality ladder and the legacy outer redirect.
func (a *App) neteaseLossyURL(ctx context.Context, song *neteaseSong) (string, string, error) {
	cookie := a.neteaseCookie()
	ids := "[" + strconv.FormatInt(song.ID, 10) + "]"
	attempts := []struct{ path, values string }{
		{"/api/song/enhance/player/url/v1", "ids=" + url.QueryEscape(ids) + "&level=exhigh&encodeType=mp3"},
		{"/api/song/enhance/player/url/v1", "ids=" + url.QueryEscape(ids) + "&level=higher&encodeType=mp3"},
		{"/api/song/enhance/player/url/v1", "ids=" + url.QueryEscape(ids) + "&level=standard&encodeType=mp3"},
		{"/api/song/enhance/player/url", "ids=" + url.QueryEscape(ids) + "&br=999000"},
		{"/api/song/enhance/player/url", "ids=" + url.QueryEscape(ids) + "&br=320000"},
	}
	var lastErr error
	sawResponse := false
	for _, attempt := range attempts {
		body, err := a.neteaseGet(ctx, a.neteaseBase()+attempt.path+"?"+attempt.values, cookie)
		if err != nil {
			lastErr = err
			if classifyNeteaseFailure(err) != downloadpolicy.ClassNoResult {
				return "", "", err
			}
			continue
		}
		sawResponse = true
		dataRaw, contractErr := requiredNeteaseField(body, "data", "音源地址")
		if contractErr != nil {
			return "", "", contractErr
		}
		var data []struct {
			URL   string `json:"url"`
			Type  string `json:"type"`
			Code  int    `json:"code"`
			Level string `json:"level"`
			BR    int    `json:"br"`
		}
		if contractErr := json.Unmarshal(dataRaw, &data); contractErr != nil {
			return "", "", neteaseContractError("音源地址 data 结构异常：%v", contractErr)
		}
		if len(data) == 0 {
			continue
		}
		item := data[0]
		if item.Code != 0 && item.Code != 200 {
			continue
		}
		if strings.TrimSpace(item.URL) == "" {
			continue
		}
		actualType := strings.ToLower(strings.TrimSpace(item.Type))
		if actualType == "" {
			actualType = "mp3"
		}
		return item.URL, actualType, nil
	}
	if outerURL, outerErr := a.neteaseOuterMediaURL(ctx, song.ID); outerErr == nil && outerURL != "" {
		return outerURL, "mp3", nil
	} else if outerErr != nil {
		if classifyNeteaseFailure(outerErr) != downloadpolicy.ClassNoResult {
			return "", "", outerErr
		}
		if lastErr == nil {
			lastErr = outerErr
		}
	}
	if lastErr != nil && !sawResponse {
		return "", "", lastErr
	}
	return "", "", errors.New("netease: 没有取到音源地址")
}

// neteaseURLFor asks for one song's media URL, lossless first and the highest
// bitrate as a fallback. Only the FLAC answer is usable here.
func (a *App) neteaseURLFor(ctx context.Context, song *neteaseSong) (string, string, error) {
	bestLossyURL, bestLossyType := "", ""
	bestLossyScore := -1
	for _, level := range neteaseLosslessLevels {
		ep, found, err := a.neteaseV1URLAtLevel(ctx, song, level)
		if err != nil {
			if classifyNeteaseFailure(err) != downloadpolicy.ClassNoResult {
				return "", "", err
			}
			continue
		}
		if !found {
			continue
		}
		actualType, lossless := neteaseEndpointLossless(ep)
		if lossless {
			return ep.URL, actualType, nil
		}
		score := ep.BR
		if score <= 0 {
			score = neteaseLossyLevelScore(ep.Level)
		}
		if score > bestLossyScore {
			bestLossyScore = score
			bestLossyURL, bestLossyType = ep.URL, actualType
		}
	}
	mediaURL, mediaType, err := a.neteaseLossyURL(ctx, song)
	if err != nil {
		return "", "", err
	}
	if mediaURL != "" {
		return mediaURL, mediaType, nil
	}
	if bestLossyURL != "" {
		return bestLossyURL, bestLossyType, nil
	}
	return "", "", errors.New("netease: 没有取到音源地址")
}

func neteaseLossyLevelScore(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "exhigh", "high":
		return 320000
	case "higher", "medium":
		return 192000
	case "standard", "low":
		return 128000
	default:
		return 0
	}
}

// isFLACBytes 判断音频字节是否为 FLAC，兼容标准 fLaC 头与常见 ID3v2 前缀。
func isFLACBytes(body []byte) bool {
	if len(body) >= 4 && string(body[:4]) == "fLaC" {
		return true
	}
	if len(body) >= 10 && string(body[:3]) == "ID3" {
		size := int(body[6]&0x7f)<<21 | int(body[7]&0x7f)<<14 | int(body[8]&0x7f)<<7 | int(body[9]&0x7f)
		offset := 10 + size
		if body[5]&0x10 != 0 {
			offset += 10
		}
		if offset+4 <= len(body) && string(body[offset:offset+4]) == "fLaC" {
			return true
		}
	}
	return false
}

// neteaseOuterMediaURL is the official legacy playback redirect used by the
// web player. Some free catalogue rows expose a 302 here even when the JSON
// player endpoint returns an empty url. Only NetEase's own hosts (or the
// explicit test origin) are accepted before the media download follows it.
func (a *App) neteaseOuterMediaURL(ctx context.Context, songID int64) (string, error) {
	if songID <= 0 {
		return "", nil
	}
	endpoint := a.neteaseBase() + "/song/media/outer/url?id=" + strconv.FormatInt(songID, 10) + ".mp3"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "audio/*,application/json;q=0.8,*/*;q=0.5")
	request.Header.Set("Referer", "https://"+neteaseHost+"/")
	request.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36")
	if cookie := a.neteaseCookie(); cookie != "" {
		request.Header.Set("Cookie", cookie)
	}
	response, err := neteaseHTTPClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		location, parseErr := url.Parse(strings.TrimSpace(response.Header.Get("Location")))
		if parseErr != nil || location == nil {
			return "", neteaseContractError("outer 跳转地址无效")
		}
		location = request.URL.ResolveReference(location)
		if !a.neteaseMediaURLAllowed(location) || strings.TrimSpace(location.Path) == "/404" {
			return "", nil
		}
		return location.String(), nil
	case http.StatusOK:
		if strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "audio/") {
			return endpoint, nil
		}
		return "", nil
	case http.StatusNotFound:
		return "", nil
	case http.StatusTooManyRequests, http.StatusMethodNotAllowed, http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout:
		return "", &neteaseHTTPError{operation: "outer", status: response.StatusCode}
	default:
		if response.StatusCode >= 500 {
			return "", &neteaseHTTPError{operation: "outer", status: response.StatusCode}
		}
		return "", nil
	}
}

func (a *App) neteaseMediaURLAllowed(target *url.URL) bool {
	if target == nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return false
	}
	host := strings.ToLower(target.Hostname())
	if host == neteaseHost || host == "www."+neteaseHost || strings.HasSuffix(host, ".music.126.net") || strings.HasSuffix(host, ".126.net") {
		return true
	}
	if rawBase := strings.TrimSpace(a.neteaseBases["api"]); rawBase != "" {
		base, err := url.Parse(rawBase)
		return err == nil && base != nil && strings.EqualFold(target.Scheme, base.Scheme) && strings.EqualFold(target.Host, base.Host)
	}
	return false
}

// neteasePreferredCoverBytes prefers the original release artwork for a
// compilation track. NetEase often exposes only the compilation cover on the
// selected track; an exact title/artist search can still identify the source
// release whose duration matches this recording.
func (a *App) neteasePreferredCoverBytes(ctx context.Context, song *neteaseSong) ([]byte, error) {
	if isHotSlowCompilationAlbum(song.Album) {
		if source, err := a.neteaseOriginalCoverSong(ctx, song); err == nil && source != nil {
			if cover, fetchErr := a.neteaseCoverBytes(ctx, source); fetchErr == nil {
				return cover, nil
			}
		}
		// Local fixtures must not fall through to public artwork catalogues.
		if a.neteaseBases != nil {
			return a.neteaseCoverBytes(ctx, song)
		}
		if cover, err := a.appleOriginalCoverBytes(ctx, song); err == nil {
			return cover, nil
		}
		if cover, err := a.deezerOriginalCoverBytes(ctx, song); err == nil {
			return cover, nil
		}
	}
	return a.neteaseCoverBytes(ctx, song)
}

func (a *App) neteaseOriginalCoverSong(ctx context.Context, song *neteaseSong) (*neteaseSong, error) {
	if song == nil || strings.TrimSpace(song.Name) == "" || len(song.Artists) == 0 {
		return nil, errors.New("网易云歌曲缺少原发行版检索信息")
	}
	_, songs, err := a.neteaseSearchSongs(ctx, strings.Join(song.Artists, " ")+" "+song.Name, 30)
	if err != nil {
		return nil, err
	}
	var best *neteaseSong
	bestDelta := 5001
	for _, item := range songs {
		if item.ID <= 0 || item.Album.ID <= 0 || normalizeKey(item.Name) != normalizeKey(song.Name) || isHotSlowCompilationAlbum(item.Album.Name) {
			continue
		}
		artists := make([]string, 0, len(item.Artists))
		for _, artist := range item.Artists {
			if n := strings.TrimSpace(artist.Name); n != "" {
				artists = append(artists, n)
			}
		}
		if !playlistArtistsOverlap(song.Artists, artists) {
			continue
		}
		delta := 5001
		if item.Duration > 0 && song.DurationMS > 0 {
			delta = item.Duration - song.DurationMS
			if delta < 0 {
				delta = -delta
			}
		}
		if delta > 5000 || (best != nil && delta >= bestDelta) {
			continue
		}
		bestDelta = delta
		best = &neteaseSong{ID: item.ID, Name: item.Name, Artists: artists, Album: item.Album.Name, AlbumID: item.Album.ID, DurationMS: item.Duration, TrackNumber: item.No, PublishTime: item.Album.PublishTime, CoverURL: item.Album.PicURL, CatalogVerified: true}
	}
	return best, nil
}

func playlistArtistsOverlap(want, got []string) bool {
	want = flattenPlaylistArtists(want)
	got = flattenPlaylistArtists(got)
	for _, expected := range want {
		for _, actual := range got {
			if normalizeNeteaseArtist(expected) != "" && normalizeNeteaseArtist(expected) == normalizeNeteaseArtist(actual) {
				return true
			}
		}
	}
	return false
}

// neteaseCoverURLFor resolves the selected song's album artwork. Album
// tracks carry the release cover from the album document; direct song
// fallbacks recover it from the same album id.
func (a *App) neteaseCoverURLFor(ctx context.Context, song *neteaseSong) (string, error) {
	if song == nil {
		return "", nil
	}
	if strings.TrimSpace(song.CoverURL) != "" {
		return strings.TrimSpace(song.CoverURL), nil
	}
	if song.AlbumID <= 0 {
		return "", nil
	}
	raw, err := a.neteaseGet(ctx, a.neteaseBase()+"/api/v1/album/"+strconv.FormatInt(song.AlbumID, 10), a.neteaseCookie())
	if err != nil {
		return "", err
	}
	albumRaw, err := requiredNeteaseField(raw, "album", "专辑封面")
	if err != nil {
		return "", err
	}
	picRaw, err := requiredNeteaseField(albumRaw, "picUrl", "专辑封面")
	if err != nil {
		return "", err
	}
	var picURL string
	if err := json.Unmarshal(picRaw, &picURL); err != nil {
		return "", neteaseContractError("专辑封面 picUrl 结构异常：%v", err)
	}
	song.CoverURL = strings.TrimSpace(picURL)
	return song.CoverURL, nil
}

// neteaseCoverBytes downloads and fully decodes the selected track's artwork.
// A valid image header is not enough: truncated CDN responses produced half
// covers in older releases.
func (a *App) neteaseCoverBytes(ctx context.Context, song *neteaseSong) ([]byte, error) {
	rawURL, err := a.neteaseCoverURLFor(ctx, song)
	if err != nil {
		return nil, err
	}
	if rawURL == "" || !a.neteaseMediaAllowed(rawURL) {
		return nil, errors.New("网易云歌曲封面地址为空或不在网易云域名下")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Referer", "https://"+neteaseHost+"/")
	request.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36")
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: a.neteaseMediaRedirectCheck}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("网易云歌曲封面返回失败")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (10<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > 10<<20 || !imageBytes(body) {
		return nil, errors.New("网易云歌曲封面不完整")
	}
	return body, nil
}

// neteaseMediaAllowed keeps the download on NetEase's own CDN: the URL comes
// from a remote document, so the host is checked before any byte is fetched.
// The loopback branch exists only when a test has replaced the API origin.
func (a *App) neteaseMediaAllowed(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	if a != nil && a.neteaseBases != nil && loopbackURL(raw) {
		return true
	}
	host := strings.ToLower(parsed.Hostname())
	return host == neteaseHost || strings.HasSuffix(host, ".music.126.net") || strings.HasSuffix(host, ".126.net")
}

// neteaseMediaRedirectCheck 逐跳校验封面/音频下载的重定向目标仍在网易云白名单域名下。
func (a *App) neteaseMediaRedirectCheck(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("netease: 重定向次数过多")
	}
	if req == nil || req.URL == nil || !a.neteaseMediaAllowed(req.URL.String()) {
		return errors.New("netease: 重定向目标不在网易云域名下")
	}
	return nil
}

// neteaseDownload reads the media file. The size is bounded and the caller
// still checks the FLAC header before treating it as audio.
func (a *App) neteaseDownload(ctx context.Context, mediaURL string) ([]byte, error) {
	if !a.neteaseMediaAllowed(mediaURL) {
		return nil, errors.New("netease: 音源地址不在网易云域名下")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Referer", "https://"+neteaseHost+"/")
	request.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36")
	client := &http.Client{Timeout: 90 * time.Second, CheckRedirect: a.neteaseMediaRedirectCheck}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, &neteaseHTTPError{operation: "音频", status: response.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, neteaseMediaMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > neteaseMediaMaxBytes {
		return nil, errors.New("netease: 音频超过大小上限")
	}
	return body, nil
}

// tryNeteaseStream is the built-in NetEase step of the fallback walk. handled
// is false when no cookie is saved, so the caller keeps the historical engine
// path instead of reporting a failure for a source that was never configured.
func (a *App) tryNeteaseStream(ctx context.Context, plan SearchPlan) (string, string, string, bool) {
	if a.neteaseCookie() == "" {
		return "", "", "", false
	}
	song, err := a.neteaseSearchSong(ctx, plan)
	if err != nil {
		note := "netease 没有连上（" + err.Error() + "）"
		return a.stageNeteaseEngineFallback(ctx, plan, note, classifyNeteaseFailure(err))
	}
	if song == nil {
		return a.stageNeteaseEngineFallback(ctx, plan, "netease 没有找到标题与艺人同时对得上的曲目", downloadpolicy.ClassNoResult)
	}
	return a.stageNeteaseSongWithEngine(ctx, plan, song)
}

type neteaseFetchFailure struct {
	note  string
	class string
}

// fetchNeteaseBestAudio prefers genuine Hi-Res (real spectrum above 22.05kHz),
// rejects AI/upscaled Hi-Res, and falls back to 44.1kHz lossless when no
// genuine Hi-Res is available. Only after that falls back to the lossy ladder.
func (a *App) fetchNeteaseBestAudio(ctx context.Context, song *neteaseSong) ([]byte, string, *neteaseFetchFailure) {
	fakeSkipped := ""
	var pendingLossy []byte
	var pendingLossless []byte
	var pendingLosslessRate uint32
	var pendingLosslessBits int
	var layerFailure *neteaseFetchFailure
	for _, level := range neteaseLosslessLevels {
		ep, found, err := a.neteaseV1URLAtLevel(ctx, song, level)
		if err != nil {
			class := classifyNeteaseFailure(err)
			if class == downloadpolicy.ClassAuth || class == downloadpolicy.ClassRateLimited {
				return nil, "", &neteaseFetchFailure{note: "netease 取不到音源地址（" + err.Error() + "）", class: class}
			}
			if class != downloadpolicy.ClassNoResult {
				layerFailure = &neteaseFetchFailure{note: "netease 取不到音源地址（" + err.Error() + "）", class: class}
			}
			continue
		}
		if !found {
			continue
		}
		if _, lossless := neteaseEndpointLossless(ep); !lossless {
			continue
		}
		body, err := a.neteaseDownload(ctx, ep.URL)
		if err != nil {
			class := classifyNeteaseFailure(err)
			if class == downloadpolicy.ClassAuth || class == downloadpolicy.ClassRateLimited {
				return nil, "", &neteaseFetchFailure{note: "netease 没有取到音频（" + err.Error() + "）", class: class}
			}
			// 单层 CDN 抖动不应让整首歌直接降级：记录失败并继续下一无损层。
			layerFailure = &neteaseFetchFailure{note: "netease 没有取到音频（" + err.Error() + "）", class: class}
			continue
		}
		if len(body) < 1024 || !isKnownAudio(body) {
			layerFailure = &neteaseFetchFailure{note: "netease 返回的内容不是可识别音频", class: downloadpolicy.ClassNoResult}
			continue
		}
		if !isFLACBytes(body) {
			if pendingLossy == nil {
				pendingLossy = body
			}
			continue
		}
		fake, reason, sampleRate, bits := classifyNeteaseFLACQuality(withManagedTempDir(ctx, a.managedTempDir()), body)
		if fake {
			if ctx.Err() != nil {
				return nil, "", &neteaseFetchFailure{note: "netease 音源核验已取消", class: downloadpolicy.ClassNetwork}
			}
			fakeSkipped = reason
			continue
		}
		if level == "hires" && sampleRate <= 44100 {
			// 请求 Hi-Res 层却被服务端降级为普通 CD 无损：先保留有效音频，
			// 继续探测 lossless 层后再决定最终回退结果。
			if pendingLossless == nil {
				pendingLossless, pendingLosslessRate, pendingLosslessBits = body, sampleRate, bits
			}
			continue
		}
		return body, neteaseLosslessQualityNote(sampleRate, bits, fakeSkipped), nil
	}
	if pendingLossless != nil {
		return pendingLossless, neteaseLosslessQualityNote(pendingLosslessRate, pendingLosslessBits, fakeSkipped), nil
	}
	if pendingLossy != nil {
		note := "仅提供有损音源（待转换）"
		if fakeSkipped != "" {
			note = "已跳过" + fakeSkipped + "，" + note
		}
		return pendingLossy, note, nil
	}
	mediaURL, _, err := a.neteaseLossyURL(ctx, song)
	if err != nil {
		if layerFailure != nil {
			return nil, "", layerFailure
		}
		return nil, "", &neteaseFetchFailure{note: "netease 取不到音源地址（" + err.Error() + "）", class: classifyNeteaseFailure(err)}
	}
	body, err := a.neteaseDownload(ctx, mediaURL)
	if err != nil {
		if layerFailure != nil {
			return nil, "", layerFailure
		}
		return nil, "", &neteaseFetchFailure{note: "netease 没有取到音频（" + err.Error() + "）", class: classifyNeteaseFailure(err)}
	}
	if len(body) < 1024 || !isKnownAudio(body) {
		return nil, "", &neteaseFetchFailure{note: "netease 返回的内容不是可识别音频", class: downloadpolicy.ClassNoResult}
	}
	note := "仅提供有损音源（待转换）"
	if fakeSkipped != "" {
		note = "已跳过" + fakeSkipped + "，" + note
	}
	return body, note, nil
}

func neteaseLosslessQualityNote(sampleRate uint32, bits int, fakeSkipped string) string {
	qualityNote := "已取到 44.1kHz 无损音频并通过校验"
	if sampleRate > 44100 {
		qualityNote = fmt.Sprintf("已取到 Hi-Res 无损音频（%dHz/%dbit）并通过校验", sampleRate, bits)
	} else if sampleRate != 44100 {
		qualityNote = fmt.Sprintf("已取到 %s 无损音频并通过校验", neteaseRateLabel(sampleRate))
	}
	if fakeSkipped != "" {
		qualityNote = "已跳过" + fakeSkipped + "，回退 " + neteaseRateLabel(sampleRate) + " 无损音频并通过校验"
	}
	return qualityNote
}

// neteaseRateLabel 把采样率格式化成入库说明里易读的标签。
func neteaseRateLabel(rate uint32) string {
	switch rate {
	case 44100:
		return "44.1kHz"
	case 48000:
		return "48kHz"
	case 88200:
		return "88.2kHz"
	case 96000:
		return "96kHz"
	case 176400:
		return "176.4kHz"
	case 192000:
		return "192kHz"
	}
	if rate > 0 && rate%1000 == 0 {
		return fmt.Sprintf("%dkHz", rate/1000)
	}
	return fmt.Sprintf("%.1fkHz", float64(rate)/1000)
}

func (a *App) stageNeteaseSong(ctx context.Context, plan SearchPlan, song *neteaseSong) (string, string, string, bool) {
	body, qualityNote, failure := a.fetchNeteaseBestAudio(ctx, song)
	if failure != nil {
		return "", failure.note, failure.class, true
	}
	lossySource := !isFLACBytes(body)
	if lossySource {
		// NetEase is the last-resort source for NetEase playlists. Accounts
		// without lossless access receive a decodable MP3. Convert that source
		// to the library's FLAC container while retaining the explicit lossy
		// provenance, so the playlist can finish and a later quality-upgrade
		// pass can still recognise the original as lossy.
		converted, convErr := a.transcodeEngineAudio(ctx, body, "netease", plan)
		if convErr != nil {
			return "", "netease 有损源转换 FLAC 失败：" + convErr.Error(), downloadpolicy.ClassNetwork, true
		}
		body = converted
	}
	tags, err := flactags.ReadBytes(body)
	if err != nil || tags.StreamInfo.SampleRate == 0 || tags.StreamInfo.TotalSamples == 0 {
		return "", "netease 返回的 FLAC 没有可用时长", downloadpolicy.ClassNoResult, true
	}
	if cover := flactags.FrontCover(body); len(cover) > 0 && !imageBytes(cover) {
		body, err = flactags.RemoveFrontCover(body)
		if err != nil {
			return "", "netease 封面损坏且无法清理", downloadpolicy.ClassNoResult, true
		}
		tags, err = flactags.ReadBytes(body)
		if err != nil {
			return "", "netease 清理损坏封面后无法读取音频", downloadpolicy.ClassNoResult, true
		}
	}
	if isHotSlowCompilationAlbum(song.Album) {
		cover, coverErr := a.neteasePreferredCoverBytes(ctx, song)
		if coverErr != nil {
			return "", "网易云歌曲封面不可用：" + coverErr.Error(), classifyNeteaseFailure(coverErr), true
		}
		body, err = flactags.EmbedFrontCover(body, cover)
		if err != nil {
			return "", "网易云歌曲封面写入失败", downloadpolicy.ClassNoResult, true
		}
		tags, err = flactags.ReadBytes(body)
		if err != nil {
			return "", "网易云歌曲封面写入后无法读取音频", downloadpolicy.ClassNoResult, true
		}
	} else if !imageBytes(flactags.FrontCover(body)) {
		var cover []byte
		if strings.TrimSpace(song.CoverURL) != "" || song.AlbumID > 0 {
			if fetched, fetchErr := a.neteaseCoverBytes(ctx, song); fetchErr == nil && imageBytes(fetched) {
				cover = fetched
			}
		}
		// 仅在真实线上模式且网易云未提供封面时，尝试苹果/Deezer 公开目录回退，避免单元测试访问公网。
		if len(cover) == 0 && a.neteaseBases == nil {
			coverCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if fetched, fetchErr := a.appleOriginalCoverBytes(coverCtx, song); fetchErr == nil && imageBytes(fetched) {
				cover = fetched
			} else if fetched, fetchErr := a.deezerOriginalCoverBytes(coverCtx, song); fetchErr == nil && imageBytes(fetched) {
				cover = fetched
			}
			cancel()
		}
		if len(cover) > 0 {
			if embedded, embedErr := flactags.EmbedFrontCover(body, cover); embedErr == nil {
				if refreshedTags, readErr := flactags.ReadBytes(embedded); readErr == nil {
					body = embedded
					tags = refreshedTags
				}
			}
		}
	}
	referenceMS := int64(0)
	if plan.ExpectedDuration > 0 {
		referenceMS = int64(plan.ExpectedDuration) * 1000
	} else if song.DurationMS > 0 {
		referenceMS = int64(song.DurationMS)
	}
	if referenceMS > 0 {
		actual := int64(tags.StreamInfo.TotalSamples) * 1000 / int64(tags.StreamInfo.SampleRate)
		if !neteaseDurationAccepted(actual-referenceMS, song.CatalogVerified) {
			return "", "网易云音频时长与请求目标差异过大，未保存", downloadpolicy.ClassNoResult, true
		}
	}
	if err := os.MkdirAll(a.workPath("incoming"), 0o700); err != nil {
		return "", "netease 校验通过但没有写入：" + err.Error(), downloadpolicy.ClassNetwork, true
	}
	dir, err := resolveInDir(a.workDir(), "incoming")
	if err != nil {
		return "", "netease 校验通过但没有写入：" + err.Error(), downloadpolicy.ClassNetwork, true
	}
	quality := ""
	if lossySource {
		quality = "lossy-"
	}
	name := fmt.Sprintf("netease-%s%s-%x-%d.flac", quality, safeStreamID(plan.RootJobID), streamStagingDigest(body, plan.RootJobID, song.Name, song.Album, strings.Join(song.Artists, " / ")), song.ID)
	path := filepath.Join(dir, name)
	release, err := a.reserveAudioCacheContext(ctx, dir, 2*int64(len(body))+65536)
	if err != nil {
		return "", err.Error(), downloadpolicy.ClassNetwork, true
	}
	defer release()
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return "", "netease 校验通过但没有写入：" + err.Error(), downloadpolicy.ClassNetwork, true
	}
	// The media file carries NetEase's own tags; write the identity the
	// search confirmed so the rest of the pipeline sees a known track. The
	// marker survives scraping and lets a later quality-upgrade pass treat a
	// FLAC container made from an MP3 as lossy while still allowing playback.
	albumTitle := song.Album
	albumArtist := primaryAlbumArtistValue(song.Artists...)
	artists := normalizedArtistValues(song.Artists)
	if isHotSlowCompilationAlbum(song.Album) {
		albumTitle = hotSlowCompilationAlbum
		albumArtist = hotSlowCompilationArtist
	}
	var raw map[string][]string
	if lossySource {
		raw = mergedRawWithMusicOpsSource(path, "MusicOps source=netease-lossy")
	} else {
		raw = readFLACRawTags(path)
	}
	if !isHotSlowCompilationAlbum(song.Album) {
		albumArtist = sanitizeNonCompilationAlbumArtist(raw, albumArtist, strings.Join(artists, " / "), plan.ExpectedArtist)
	}
	if song.TrackNumber > 0 {
		setRawTagIfMissing(raw, "TRACKNUMBER", strconv.Itoa(song.TrackNumber))
	}
	if song.PublishTime > 0 && len(raw["DATE"]) == 0 && len(raw["YEAR"]) == 0 {
		setRawTagIfMissing(raw, "DATE", time.UnixMilli(song.PublishTime).UTC().Format("2006-01-02"))
	}
	syncArtistTagAliases(raw, artists, albumArtist)
	writeTags := flactags.Tags{
		Title: song.Name, Album: albumTitle, AlbumArtist: albumArtist,
		Raw: raw,
	}
	if err := flactags.Write(path, writeTags); err != nil {
		_ = os.Remove(path)
		return "", "netease 写入标签失败，文件已删除：" + err.Error(), downloadpolicy.ClassNetwork, true
	}
	if lossySource {
		return path, "netease " + qualityNote + "；已转换并校验为 FLAC（来源仍有损：" + song.Name + "）", downloadpolicy.ClassDownload, true
	}
	return path, "netease " + qualityNote + "（" + song.Name + "）", downloadpolicy.ClassDownload, true
}

func playlistArtistsMatch(want, got []string) bool {
	want = flattenPlaylistArtists(want)
	got = flattenPlaylistArtists(got)
	if len(want) == 0 || len(got) == 0 {
		return false
	}
	used := make(map[string]bool, len(got))
	for _, expected := range want {
		found := false
		expectedKey := normalizeNeteaseArtist(expected)
		if expectedKey == "" {
			return false
		}
		for _, actual := range got {
			key := normalizeNeteaseArtist(actual)
			if key == "" || used[key] {
				continue
			}
			if key == expectedKey {
				used[key], found = true, true
				break
			}
		}
		if !found {
			return false
		}
	}
	seenGot := map[string]bool{}
	for _, actual := range got {
		key := normalizeNeteaseArtist(actual)
		if key == "" {
			return false
		}
		if seenGot[key] {
			continue
		}
		seenGot[key] = true
		if !used[key] {
			return false
		}
	}
	return true
}

// A catalog-verified NetEase song id is stronger identity evidence than a
// duration rounded by an album or compilation listing. Several legitimate
// lossless files differ by a few seconds because of silence trimming, while a
// 30-second preview remains unmistakably outside this window.
func neteaseDurationAccepted(drift int64, catalogVerified bool) bool {
	if drift < 0 {
		drift = -drift
	}
	if catalogVerified {
		return drift <= 10000
	}
	return drift <= 1500
}
func (a *App) stageNeteaseSongWithEngine(ctx context.Context, plan SearchPlan, song *neteaseSong) (string, string, string, bool) {
	path, note, class, handled := a.stageNeteaseSong(ctx, plan, song)
	if path != "" || !handled {
		return path, note, class, handled
	}
	primaryNote, primaryClass := note, class
	if song.CatalogVerified && song.ID > 0 && song.ID == plan.NeteaseSongID {
		// The playlist already supplied the identity. Text search can omit the
		// exact ID even when the engine's download endpoint can serve it.
		exact := &streamSong{
			ID: strconv.FormatInt(song.ID, 10), Source: "netease", Name: song.Name,
			Artist: strings.Join(song.Artists, " / "), Album: song.Album, Duration: (song.DurationMS + 500) / 1000,
		}
		if enginePath, engineNote, engineClass := a.tryConfiguredStreamSong(ctx, "netease", plan, exact); enginePath != "" {
			coverErr := a.ensureNeteaseAlternateCover(ctx, enginePath, song, song)
			if tagErr := a.rewriteNeteaseRecoveredPlaylistTags(enginePath, plan); tagErr != nil {
				_ = os.Remove(enginePath)
				primaryNote += "；网易云内置下载引擎：" + engineNote + "；恢复歌单歌手和专辑失败：" + tagErr.Error()
				primaryClass = preferStreamFailure(primaryClass, downloadpolicy.ClassNetwork)
			} else {
				detail := "；已恢复歌单中的分离歌手和专辑"
				if coverErr == nil {
					detail += "及歌曲封面"
				} else {
					detail += "；封面暂由后续刮削补齐：" + coverErr.Error()
				}
				return enginePath, primaryNote + "；网易云内置下载引擎：" + engineNote + detail, downloadpolicy.ClassDownload, true
			}
		} else {
			primaryNote += "；网易云内置下载引擎：" + engineNote
			primaryClass = preferStreamFailure(primaryClass, engineClass)
		}
	} else if enginePath, engineNote, engineClass := a.tryConfiguredStreamSong(ctx, "netease", plan, nil); enginePath != "" {
		return enginePath, primaryNote + "；网易云内置下载引擎：" + engineNote, downloadpolicy.ClassDownload, true
	} else {
		primaryNote += "；网易云内置下载引擎：" + engineNote
		primaryClass = preferStreamFailure(primaryClass, engineClass)
	}

	if strings.TrimSpace(plan.PlaylistTrack) == "" {
		return "", primaryNote, primaryClass, true
	}
	if plan.NeteaseSongID > 0 && plan.NeteaseAlbumID > 0 {
		if recovered, recoveredNote, recoveredClass := a.recoverNeteaseFromSecondaryStreams(ctx, plan, song); recovered != "" {
			return recovered, primaryNote + "；" + recoveredNote, downloadpolicy.ClassDownload, true
		} else {
			primaryNote += "；" + recoveredNote
			primaryClass = preferStreamFailure(primaryClass, recoveredClass)
		}
	}
	alternates, alternateErr := a.neteaseAlternateSongs(ctx, plan, song)
	if alternateErr != nil {
		return "", primaryNote + "；网易云替代录音检索失败：" + alternateErr.Error(), preferStreamFailure(primaryClass, classifyNeteaseFailure(alternateErr)), true
	}
	if len(alternates) == 0 {
		return "", primaryNote + "；没有找到曲名、歌手和时长都匹配的安全替代录音", primaryClass, true
	}
	const maxAlternateDownloadAttempts = 6
	attempts := 0
	notes := make([]string, 0, len(alternates))
	for _, alternate := range alternates {
		if ctx.Err() != nil || attempts >= maxAlternateDownloadAttempts {
			break
		}
		attempts++
		if recovered, recoveredNote, _, _ := a.stageNeteaseSong(ctx, plan, &alternate); recovered != "" {
			if err := a.finalizeNeteaseAlternate(ctx, recovered, plan, &alternate, song, song.DurationMS); err != nil {
				_ = os.Remove(recovered)
				notes = append(notes, "ID "+strconv.FormatInt(alternate.ID, 10)+"："+err.Error())
				continue
			}
			return recovered, primaryNote + "；网易云精确录音没有可用音源，已自动选用同曲同艺人的替代发行版 ID " + strconv.FormatInt(alternate.ID, 10) + "（" + alternate.Album + "）；" + recoveredNote, downloadpolicy.ClassDownload, true
		} else {
			notes = append(notes, "ID "+strconv.FormatInt(alternate.ID, 10)+"："+recoveredNote)
		}
		if ctx.Err() != nil || attempts >= maxAlternateDownloadAttempts {
			break
		}
		attempts++
		exact := &streamSong{
			ID: strconv.FormatInt(alternate.ID, 10), Source: "netease", Name: alternate.Name,
			Artist: strings.Join(alternate.Artists, " / "), Album: alternate.Album, Duration: (alternate.DurationMS + 500) / 1000,
		}
		if enginePath, engineNote, _ := a.tryConfiguredStreamSong(ctx, "netease", plan, exact); enginePath != "" {
			if err := a.finalizeNeteaseAlternate(ctx, enginePath, plan, &alternate, song, song.DurationMS); err != nil {
				_ = os.Remove(enginePath)
				notes = append(notes, "ID "+strconv.FormatInt(alternate.ID, 10)+" 引擎："+err.Error())
				continue
			}
			return enginePath, primaryNote + "；网易云精确录音没有可用音源，已自动选用同曲同艺人的替代发行版 ID " + strconv.FormatInt(alternate.ID, 10) + "（" + alternate.Album + "）；" + engineNote, downloadpolicy.ClassDownload, true
		} else {
			notes = append(notes, "ID "+strconv.FormatInt(alternate.ID, 10)+" 引擎："+engineNote)
		}
	}
	return "", primaryNote + "；安全替代录音均未取得可用音频：" + strings.Join(notes, "；"), primaryClass, true
}

// recoverNeteaseFromSecondaryStreams is the final source fallback after the
// exact NetEase recording and its own download engine returned no playable
// audio. QQ Music, Kuwo and Kugou are different licensed catalogues; a hit is accepted
// only when title and an overlapping credited artist match, then the file is
// duration-checked and rewritten with the NetEase row's album, artists and
// artwork before it can enter the library.
//
// neteaseSecondaryStreamSources is the shared secondary-source order for both
// recovery paths. QQ Music (netease-adjacent catalogue, lossless capable) and
// Kuwo come first; Kugou stays last as the final backstop because its lossy
// catalogue produced the kugou-lossy wrong-version batch.
var neteaseSecondaryStreamSources = []string{"qqmusic", "kuwo", "kugou"}
func (a *App) recoverNeteaseFromSecondaryStreams(ctx context.Context, plan SearchPlan, anchor *neteaseSong) (string, string, string) {
	if anchor == nil || strings.TrimSpace(anchor.Name) == "" {
		return "", "备用流媒体无法恢复：缺少网易云目标曲目", downloadpolicy.ClassNoResult
	}
	artists := append([]string(nil), splitPlaylistArtists(plan.ExpectedArtist)...)
	artists = append(artists, anchor.Artists...)
	artists = neteaseRecoveryArtistAliases(artists...)
	seenArtists := map[string]bool{}
	notes := []string{}
	class := downloadpolicy.ClassNoResult
	const (
		maxSecondaryStreamAttemptsTotal     = 6
		maxSecondaryStreamAttemptsPerSource = 3
	)
	attempts := 0
	for _, source := range neteaseSecondaryStreamSources {
		if ctx.Err() != nil || attempts >= maxSecondaryStreamAttemptsTotal {
			break
		}
		perSource := 0
		for _, artist := range artists {
			if ctx.Err() != nil || attempts >= maxSecondaryStreamAttemptsTotal || perSource >= maxSecondaryStreamAttemptsPerSource {
				break
			}
			artist = strings.TrimSpace(artist)
			key := normalizeNeteaseArtist(artist)
			if artist == "" || key == "" || seenArtists[source+"\x00"+key] {
				continue
			}
			seenArtists[source+"\x00"+key] = true
			attempts++
			perSource++
			recoveryPlan := plan
			recoveryPlan.ExpectedTitle = anchor.Name
			recoveryPlan.ExpectedArtist = artist
			recoveryPlan.PlaylistTrack = ""
			recoveryPlan.Query = anchor.Name + " " + artist
			// The anchor duration is the reviewed evidence; carry it so the
			// cover-risk sources cannot download without a duration match.
			recoveryPlan.ExpectedDuration = int((anchor.DurationMS + 500) / 1000)
			path, note, stepClass := a.tryConfiguredStreamSong(ctx, source, recoveryPlan, nil)
			if path == "" {
				if len(notes) < 6 {
					notes = append(notes, source+" / "+artist+"："+note)
				}
				class = preferStreamFailure(class, stepClass)
				continue
			}
			if err := a.finalizeNeteaseAlternate(ctx, path, plan, nil, anchor, anchor.DurationMS); err != nil {
				_ = os.Remove(path)
				if len(notes) < 6 {
					notes = append(notes, source+" / "+artist+"："+err.Error())
				}
				class = preferStreamFailure(class, downloadpolicy.ClassNoResult)
				continue
			}
			return path, "网易云原曲无可用音频，已由 " + source + " 取得同曲同艺人录音，并恢复网易云专辑、歌手和封面；" + note, downloadpolicy.ClassDownload
		}
	}
	if recovered, recoveredNote, recoveredClass := a.recoverNeteaseByTitleDuration(ctx, plan, anchor); recovered != "" {
		return recovered, recoveredNote, downloadpolicy.ClassDownload
	} else {
		if len(notes) < 8 {
			notes = append(notes, recoveredNote)
		}
		class = preferStreamFailure(class, recoveredClass)
	}
	if len(notes) == 0 {
		notes = append(notes, "没有可用的备用流媒体检索词")
	}
	return "", "备用流媒体均未取得可安全发布的原曲：" + strings.Join(notes, "；"), class
}

// neteaseRecoveryArtistAliases adds only spelling variants that describe the
// same credited act, such as a trailing "Official" account suffix or a DJ
// prefix on a Chinese stage name. Each alias is still followed by the normal
// title, artist and duration checks before bytes can enter the library.
func neteaseRecoveryArtistAliases(values ...string) []string {
	out := make([]string, 0, len(values)*2)
	seen := map[string]bool{}
	add := func(value string) {
		value = strings.TrimSpace(value)
		key := normalizeNeteaseArtist(value)
		if value == "" || key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, value)
	}
	for _, value := range values {
		add(value)
		trimmed := strings.TrimSpace(value)
		lower := strings.ToLower(trimmed)
		runes := []rune(trimmed)
		if len(runes) > 2 && strings.HasPrefix(lower, "dj") && unicode.Is(unicode.Han, runes[2]) {
			add(strings.TrimSpace(string(runes[2:])))
		}
		const officialSuffixLen = len("official")
		if len(runes) >= officialSuffixLen && strings.EqualFold(string(runes[len(runes)-officialSuffixLen:]), "official") {
			add(strings.TrimSpace(string(runes[:len(runes)-officialSuffixLen])))
		}
	}
	return out
}
func (a *App) stageNeteaseEngineFallback(ctx context.Context, plan SearchPlan, primaryNote, primaryClass string) (string, string, string, bool) {
	return a.finishNeteaseEngineFallback(ctx, plan, primaryNote, primaryClass, nil)
}

func (a *App) finishNeteaseEngineFallback(ctx context.Context, plan SearchPlan, primaryNote, primaryClass string, exact *streamSong) (string, string, string, bool) {
	enginePath, engineNote, engineClass := a.tryConfiguredStreamSong(ctx, "netease", plan, exact)
	if enginePath != "" {
		return enginePath, primaryNote + "；网易云内置下载引擎：" + engineNote, downloadpolicy.ClassDownload, true
	}
	return "", primaryNote + "；" + engineNote, preferStreamFailure(primaryClass, engineClass), true
}

func preferStreamFailure(primary, fallback string) string {
	if isTemporaryStreamFailure(primary) {
		return primary
	}
	if isTemporaryStreamFailure(fallback) {
		return fallback
	}
	if primary != "" && primary != downloadpolicy.ClassNoResult {
		return primary
	}
	return fallback
}
