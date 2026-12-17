package app

// The NetEase account cookie is what makes the built-in streaming source
// usable: an anonymous request is answered with a 320k mp3, which this
// library refuses. The cookie lives in the Vault and is also written as the
// netease playlist credential, so one paste serves playlist reading and the
// fallback download.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/cookies"
)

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
	if _, err := a.vault.Set(neteaseStreamingRef, encoded, neteaseHost); err != nil {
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
	var decoded struct {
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
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, err
	}
	out["code"] = decoded.Code
	loggedIn := decoded.Profile != nil && decoded.Profile.UserID != 0
	if loggedIn {
		out["logged_in"] = true
		out["vip_type"] = decoded.Profile.VipType
		out["nickname"] = decoded.Profile.Nickname
		return out, nil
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
