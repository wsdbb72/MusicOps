package app

// The NetEase account cookie is what makes the built-in streaming source
// usable: an anonymous request is answered with a 320k mp3, which this
// library refuses. The cookie lives in the Vault and is also written as the
// netease playlist credential, so one paste serves playlist reading and the
// fallback download.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/cookies"
)

var neteaseQRKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,256}$`)

// neteaseCookieView reports whether a cookie is saved. The value never leaves
// the Vault.
func (a *App) neteaseCookieView(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "saved": a.neteaseSaved(),
		"note": "保存后，内置网易云歌单会优先取无损音源；只有 320k mp3 时，作为网易云歌单最后兜底转换为带“有损来源”标记的 FLAC，后续可继续音质升级。",
	})
}

// saveNeteaseCookie imports a Cookie-Editor export for music.163.com.
func (a *App) saveNeteaseCookie(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CookieJSON string `json:"cookie_json"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if strings.TrimSpace(body.CookieJSON) == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "saved": a.neteaseSaved()})
		return
	}
	if a.vault == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	parsed, err := cookies.ParseEditor(body.CookieJSON, neteaseHost)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	encoded, err := cookies.Marshal(parsed)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	a.neteaseCookieMu.Lock()
	_, err = a.vault.Set(neteaseStreamingRef, encoded, neteaseHost)
	if err == nil {
		a.neteaseCookieSavedAt = a.now()
	}
	a.neteaseCookieMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	// The playlist reader looks the cookie up by platform, not by this
	// reference, so record it there too rather than asking for a second paste.
	if err := a.casSaveJSONIfAbsentOrPatch([]byte("app/settings/playlist-sources"), "netease", neteaseStreamingRef); err != nil {
		// The streaming path already works; a playlist-ref failure is a
		// degraded convenience, not a reason to fail the save.
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "saved": true, "playlist_ref": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "saved": true, "playlist_ref": true})
}

type neteaseAccountResponse struct {
	Code    int `json:"code"`
	Profile *struct {
		UserID   int64  `json:"userId"`
		Nickname string `json:"nickname"`
		VipType  int    `json:"vipType"`
	} `json:"profile"`
	Account *struct {
		ID int64 `json:"id"`
	} `json:"account"`
}

// neteaseCookieStatus checks the saved cookie against NetEase's account API.
// It never returns the cookie itself; callers get only whether the login is
// still valid, the VIP tier and the account nickname.
func (a *App) neteaseCookieStatus(ctx context.Context) (map[string]any, error) {
	saved := a.neteaseSaved()
	out := map[string]any{"ok": true, "saved": saved, "logged_in": false}
	if !saved {
		out["code"] = "NETEASE_COOKIE_MISSING"
		return out, nil
	}
	cookie := a.neteaseCookie()
	if cookie == "" {
		out["code"] = "NETEASE_COOKIE_EXPIRED"
		out["expired"] = true
		return out, nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	body, err := a.neteaseGet(checkCtx, a.neteaseBase()+"/api/w/nuser/account/get", cookie)
	if err != nil {
		return nil, err
	}
	var decoded neteaseAccountResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, err
	}
	out["code"] = decoded.Code
	if decoded.Profile != nil && decoded.Profile.UserID != 0 {
		out["logged_in"] = true
		out["vip_type"] = decoded.Profile.VipType
		out["nickname"] = decoded.Profile.Nickname
		return out, nil
	}
	// 首次返回 code==200 且 profile==nil 时可能是边缘节点抖动，不立即判失效：
	// 短暂等待后改用 /api/nuser/account/get 二次复核，两次均未登录才判定过期。
	if decoded.Code == 200 && decoded.Profile == nil {
		wait := a.neteaseStatusRetryWait
		if wait == 0 {
			wait = 300 * time.Millisecond
		}
		if wait > 0 {
			if err := playlistSleep(checkCtx, wait); err != nil {
				return nil, err
			}
		}
		refreshedCookie := a.neteaseCookie()
		if refreshedCookie == "" {
			refreshedCookie = cookie
		}
		retryBody, retryErr := a.neteaseGet(checkCtx, a.neteaseBase()+"/api/nuser/account/get", refreshedCookie)
		if retryErr == nil {
			var retryDecoded neteaseAccountResponse
			if json.Unmarshal(retryBody, &retryDecoded) == nil && retryDecoded.Profile != nil && retryDecoded.Profile.UserID != 0 {
				out["code"] = retryDecoded.Code
				out["logged_in"] = true
				out["vip_type"] = retryDecoded.Profile.VipType
				out["nickname"] = retryDecoded.Profile.Nickname
				return out, nil
			}
		}
	}
	out["expired"] = true
	return out, nil
}

func (a *App) neteaseCookieStatusView(w http.ResponseWriter, r *http.Request) {
	status, err := a.neteaseCookieStatus(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "NETEASE_UNAVAILABLE", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, status)
}

// neteaseQRStart 通过 weapi 申请二维码登录 unikey，并缓存本次设备 Cookie
// （含 NMTID）供后续 qr/poll 原样携带，避免扫码确认后被风控拒绝。
func (a *App) neteaseQRStart(w http.ResponseWriter, r *http.Request) {
	checkCtx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	deviceCookie := neteaseQRDefaultDeviceCookie()
	body, respCookies, err := a.neteaseWeapiPost(checkCtx, "/login/qrcode/unikey", map[string]any{
		"type":       1,
		"csrf_token": "",
	}, deviceCookie)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "NETEASE_UNAVAILABLE", "error": err.Error()})
		return
	}
	var decoded struct {
		Code   int    `json:"code"`
		Unikey string `json:"unikey"`
		Data   *struct {
			Unikey string `json:"unikey"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "NETEASE_UNAVAILABLE", "error": "网易云二维码响应无法解析"})
		return
	}
	unikey := strings.TrimSpace(decoded.Unikey)
	if unikey == "" && decoded.Data != nil {
		unikey = strings.TrimSpace(decoded.Data.Unikey)
	}
	if decoded.Code != 200 || !neteaseQRKeyPattern.MatchString(unikey) {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "NETEASE_UNAVAILABLE", "error": "网易云未返回有效二维码 key"})
		return
	}
	sessionCookie := neteaseMergeCookieHeader(deviceCookie, respCookies)
	a.neteaseQRPutSession(unikey, sessionCookie)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"key":    unikey,
		"qr_url": "https://" + neteaseHost + "/login?codekey=" + unikey,
	})
}

func (a *App) neteaseQRCookieList(sessionCookie string, respCookies []*http.Cookie, now time.Time) []cookies.Cookie {
	merged := neteaseMergeCookieHeader(sessionCookie, respCookies)
	pairs := neteaseCookieHeaderValues(merged)
	if len(pairs) == 0 {
		return nil
	}
	list := make([]cookies.Cookie, 0, len(pairs)+2)
	indexByName := make(map[string]int, len(pairs)+2)
	put := func(c cookies.Cookie) {
		if idx, exists := indexByName[c.Name]; exists {
			list[idx] = c
			return
		}
		indexByName[c.Name] = len(list)
		list = append(list, c)
	}
	for _, pair := range pairs {
		put(cookies.Cookie{
			Name:   pair[0],
			Value:  pair[1],
			Domain: neteaseHost,
			Path:   "/",
		})
	}
	for _, c := range respCookies {
		converted, ok := neteaseHTTPToVaultCookie(c, now)
		if !ok {
			continue
		}
		converted.Path = "/"
		put(converted)
	}
	hasOS := false
	hasAppver := false
	for _, item := range list {
		switch strings.ToLower(item.Name) {
		case "os":
			hasOS = true
		case "appver":
			hasAppver = true
		}
	}
	if !hasOS {
		put(cookies.Cookie{Name: "os", Value: neteaseDesktopOS, Domain: neteaseHost, Path: "/"})
	}
	if !hasAppver {
		put(cookies.Cookie{Name: "appver", Value: neteaseQRDesktopAppver, Domain: neteaseHost, Path: "/"})
	}
	return list
}

// neteaseQRPoll 轮询网易云扫码状态；走 weapi 并原样透传 qr/start 缓存的
// NMTID 等设备 Cookie，授权成功（803）时合并保存 Set-Cookie 并绑定歌单源。
func (a *App) neteaseQRPoll(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	key := strings.TrimSpace(body.Key)
	if !neteaseQRKeyPattern.MatchString(key) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "二维码 key 无效"})
		return
	}
	checkCtx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	sessionCookie, hasSession := a.neteaseQRGetSession(key)
	if !hasSession || sessionCookie == "" {
		sessionCookie = neteaseQRDefaultDeviceCookie()
	}
	raw, respCookies, err := a.neteaseWeapiPost(checkCtx, "/login/qrcode/client/login", map[string]any{
		"key":          key,
		"type":         1,
		"noCheckToken": true,
		"csrf_token":   "",
	}, sessionCookie)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "NETEASE_UNAVAILABLE", "error": err.Error()})
		return
	}
	var decoded struct {
		Code      int    `json:"code"`
		Message   string `json:"message"`
		Nickname  string `json:"nickname"`
		AvatarURL string `json:"avatarUrl"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "NETEASE_UNAVAILABLE", "error": "网易云扫码状态响应无法解析"})
		return
	}
	switch decoded.Code {
	case 800:
		a.neteaseQRDeleteSession(key)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "code": 800, "status": "expired", "message": decoded.Message})
	case 801:
		a.neteaseQRPutSession(key, neteaseMergeCookieHeader(sessionCookie, respCookies))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "code": 801, "status": "waiting", "message": decoded.Message})
	case 802:
		a.neteaseQRPutSession(key, neteaseMergeCookieHeader(sessionCookie, respCookies))
		resp := map[string]any{"ok": true, "code": 802, "status": "scanned", "message": decoded.Message}
		if nick := strings.TrimSpace(decoded.Nickname); nick != "" {
			resp["nickname"] = nick
		}
		if avatar := strings.TrimSpace(decoded.AvatarURL); avatar != "" {
			resp["avatar_url"] = avatar
		}
		writeJSON(w, http.StatusOK, resp)
	case 803:
		if a.vault == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		parsed := a.neteaseQRCookieList(sessionCookie, respCookies, a.neteaseNow())
		if len(parsed) == 0 {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "NETEASE_UNAVAILABLE", "error": "网易云授权成功但未返回有效 Cookie"})
			return
		}
		encoded, err := cookies.Marshal(parsed)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "NETEASE_UNAVAILABLE", "error": err.Error()})
			return
		}
		a.neteaseCookieMu.Lock()
		_, err = a.vault.Set(neteaseStreamingRef, encoded, neteaseHost)
		if err == nil {
			a.neteaseCookieSavedAt = a.neteaseNow()
		}
		a.neteaseCookieMu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		a.neteaseQRDeleteSession(key)
		playlistRef := a.casSaveJSONIfAbsentOrPatch([]byte("app/settings/playlist-sources"), "netease", neteaseStreamingRef) == nil
		resp := map[string]any{
			"ok":           true,
			"code":         803,
			"status":       "authorized",
			"saved":        true,
			"playlist_ref": playlistRef,
			"logged_in":    false,
		}
		if nick := strings.TrimSpace(decoded.Nickname); nick != "" {
			resp["nickname"] = nick
		}
		if status, statusErr := a.neteaseCookieStatus(r.Context()); statusErr == nil {
			if v, ok := status["logged_in"]; ok {
				resp["logged_in"] = v
			}
			if v, ok := status["vip_type"]; ok {
				resp["vip_type"] = v
			}
			if v, ok := status["nickname"]; ok && strings.TrimSpace(fmt.Sprint(v)) != "" {
				resp["nickname"] = v
			}
			if v, ok := status["expired"]; ok {
				resp["expired"] = v
			}
		}
		writeJSON(w, http.StatusOK, resp)
	default:
		// 8821 / -462 / 400 等风控拒绝是终态，显式返回 rejected 让下游停止轮询。
		a.neteaseQRDeleteSession(key)
		message := firstNonEmpty(strings.TrimSpace(decoded.Message), "网易云拒绝扫码登录")
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"status":  "rejected",
			"code":    decoded.Code,
			"message": message,
			"error":   message,
		})
	}
}

// casSaveJSONIfAbsentOrPatch writes {"<platform>": {"credential_ref": ref}}
// into a settings map, keeping every other platform's entry.
func (a *App) casSaveJSONIfAbsentOrPatch(key []byte, platform, ref string) error {
	return a.casMutateJSON(key, func(found bool, rawBytes []byte) ([]byte, error) {
		current := map[string]playlistSourceEntry{}
		if found && len(rawBytes) > 0 {
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(rawBytes, &raw); err != nil {
				return nil, err
			}
			for k, v := range raw {
				var entry playlistSourceEntry
				if json.Unmarshal(v, &entry) == nil {
					current[k] = entry
				}
			}
		}
		entry := current[platform]
		entry.CredentialRef = ref
		current[platform] = entry
		return json.Marshal(current)
	})
}
