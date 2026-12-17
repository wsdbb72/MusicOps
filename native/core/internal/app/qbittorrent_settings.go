// Saved qBittorrent settings.
//
// Python SetupWizard page 4 carries the qBittorrent block (base_url,
// username + password, test-saved-connection) and config/schema.py stores
// it as qbt {base_url, credential_ref, category, tag_prefix,
// poll_seconds}. The Go download lane until now took the login per call
// (POST /v1/jobs/{id}/download) and kept it in memory for one attempt
// only. That per-attempt rule stays: the handler still remembers whatever
// login the download runs with in memory and drops it when the attempt
// ends. What changes is where the login may come from — the saved settings
// below — so a download no longer needs the password re-typed every time.
//
// The password lives in the Vault as JSON {"username","password"} under
// vault://user/qbt/<sha256(host)[:12]>, the ref Python's setup.py secret()
// builds, bound to the qBittorrent host. The Pebble document holds only
// the address, category and tags, plus whether a login is saved.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/qbittorrent"
)

// qbittorrentSettingsKey is the persisted qBittorrent address and defaults.
var qbittorrentSettingsKey = []byte("app/settings/qbittorrent")

// qbittorrentSettings is the persisted qBittorrent configuration. The
// login itself is in the Vault; LoginSaved only says one is stored.
type qbittorrentSettings struct {
	BaseURL   string `json:"base_url"`
	Category  string `json:"category"`
	Tags      string `json:"tags"`
	UpdatedNS int64  `json:"updated_ns"`
}

func (a *App) loadQBittorrentSettings() (qbittorrentSettings, error) {
	var out qbittorrentSettings
	found, err := a.loadJSONSetting(qbittorrentSettingsKey, &out)
	if err != nil {
		return qbittorrentSettings{}, err
	}
	if !found {
		return qbittorrentSettings{}, nil
	}
	if out.Category == "" {
		out.Category = qbittorrent.DefaultCategory
	}
	if out.Tags == "" {
		out.Tags = qbittorrent.ProjectTag
	}
	return out, nil
}

func decodeQBittorrentSettings(found bool, raw []byte) (qbittorrentSettings, error) {
	var out qbittorrentSettings
	if !found || len(raw) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return qbittorrentSettings{}, err
	}
	if out.Category == "" {
		out.Category = qbittorrent.DefaultCategory
	}
	if out.Tags == "" {
		out.Tags = qbittorrent.ProjectTag
	}
	return out, nil
}

// updateQBittorrentSettings 在 CAS 重试中基于最新文档应用修改；与 saveQBittorrent
// 共用设置 key 锁，保证 Vault 主机选择与最终设置一致。
func (a *App) updateQBittorrentSettings(mutate func(*qbittorrentSettings) error) (qbittorrentSettings, error) {
	unlock := a.lockKey("settings:" + string(qbittorrentSettingsKey))
	defer unlock()
	return a.updateQBittorrentSettingsLocked(mutate)
}

func (a *App) updateQBittorrentSettingsLocked(mutate func(*qbittorrentSettings) error) (qbittorrentSettings, error) {
	var saved qbittorrentSettings
	_, err := updateTypedSetting(a, qbittorrentSettingsKey, decodeQBittorrentSettings, func(v *qbittorrentSettings) error {
		if err := mutate(v); err != nil {
			return err
		}
		if v.Category == "" {
			v.Category = qbittorrent.DefaultCategory
		}
		if v.Tags == "" {
			v.Tags = qbittorrent.ProjectTag
		}
		v.UpdatedNS = a.now().UnixNano()
		saved = *v
		return nil
	})
	return saved, err
}

func (a *App) saveQBittorrentSettings(in qbittorrentSettings) (qbittorrentSettings, error) {
	return a.updateQBittorrentSettings(func(cur *qbittorrentSettings) error {
		*cur = in
		return nil
	})
}

// qbtLogin is the Vault JSON for a saved qBittorrent login.
type qbtLogin struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// qbtLoginRef 生成含端口的 qBittorrent 凭据键，防止同主机不同端口实例复用同一登录凭据。
func qbtLoginRef(baseURL string) (string, string, error) {
	origin, host, err := cleanOrigin(baseURL)
	if err != nil {
		return "", "", err
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return "", "", errors.New("invalid qBittorrent origin")
	}
	return vaultUserRef("qbt", strings.ToLower(parsed.Host)), host, nil
}

// savedQBittorrentLogin reads the saved login for the saved address. The
// login is bound to that address's host and port: it is never applied to a
// different address.
func (a *App) savedQBittorrentLogin() (qbtLogin, string, bool) {
	if a.vault == nil {
		return qbtLogin{}, "", false
	}
	settings, err := a.loadQBittorrentSettings()
	if err != nil || settings.BaseURL == "" {
		return qbtLogin{}, "", false
	}
	ref, host, err := qbtLoginRef(settings.BaseURL)
	if err != nil {
		return qbtLogin{}, "", false
	}
	raw, found, err := a.vault.Get(ref, host)
	migratedFromLegacy := false
	if err != nil || !found || raw == "" {
		legacyRef := vaultUserRef("qbt", strings.ToLower(host))
		if legacyRef != ref {
			if legacyRaw, legacyFound, legacyErr := a.vault.Get(legacyRef, host); legacyErr == nil && legacyFound && legacyRaw != "" {
				raw, found, err = legacyRaw, true, nil
				migratedFromLegacy = true
			}
		}
	}
	if err != nil || !found || raw == "" {
		return qbtLogin{}, "", false
	}
	var login qbtLogin
	if err := json.Unmarshal([]byte(raw), &login); err != nil || login.Username == "" || login.Password == "" {
		return qbtLogin{}, "", false
	}
	if migratedFromLegacy {
		_, _ = a.vault.Set(ref, raw, host)
	}
	return login, settings.BaseURL, true
}

// qbtLoginSaved reports whether a login is stored for the saved address.
func (a *App) qbtLoginSaved() (bool, int) {
	login, baseURL, ok := a.savedQBittorrentLogin()
	if !ok || login.Username == "" {
		return false, 0
	}
	ref, _, err := qbtLoginRef(baseURL)
	if err != nil {
		return false, 0
	}
	return true, a.vault.Revision(ref)
}

// qbtSettingsView renders the saved qBittorrent settings without secrets.
func qbtSettingsView(settings qbittorrentSettings, loginSaved bool, loginRevision int) map[string]any {
	return map[string]any{
		"base_url": settings.BaseURL, "category": settings.Category, "tags": settings.Tags,
		"login_saved": loginSaved, "login_revision": loginRevision,
	}
}

// qbtSettingsHandler returns the saved qBittorrent settings and login state.
func (a *App) qbtSettingsHandler(w http.ResponseWriter, r *http.Request) {
	settings, err := a.loadQBittorrentSettings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	saved, revision := a.qbtLoginSaved()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "qbittorrent": qbtSettingsView(settings, saved, revision)})
}

// saveQBittorrent stores the qBittorrent address and defaults. The login
// follows the Python wizard's rule: username and password are required
// together, and a blank password keeps the saved login. Changing the
// address does not carry the old host's login over.
func (a *App) saveQBittorrent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BaseURL  string `json:"base_url"`
		Username string `json:"username"`
		Password string `json:"password"`
		Category string `json:"category"`
		Tags     string `json:"tags"`
	}
	if err := decode(r, &body); err != nil || strings.ContainsAny(body.Username+body.Password+body.Category+body.Tags, "\r\n") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	unlock := a.lockKey("settings:" + string(qbittorrentSettingsKey))
	defer unlock()
	previous, err := a.loadQBittorrentSettings()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	next := previous
	if body.BaseURL != "" {
		origin, err := qbittorrent.ValidateBaseURL(body.BaseURL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "qBittorrent 地址无效"})
			return
		}
		next.BaseURL = origin
	}
	if body.Category != "" {
		next.Category = strings.TrimSpace(body.Category)
	}
	if body.Tags != "" {
		next.Tags = strings.TrimSpace(body.Tags)
	}
	if next.Category == "" {
		next.Category = qbittorrent.DefaultCategory
	}
	if next.Tags == "" {
		next.Tags = qbittorrent.ProjectTag
	}
	if (body.Username == "") != (body.Password == "") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "qBittorrent 用户名与密码须同时填写"})
		return
	}
	for _, tag := range strings.Split(next.Tags, ",") {
		if strings.TrimSpace(tag) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "tags 不能含空项"})
			return
		}
	}
	if a.vault == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	var loginRef, loginHost, prevLoginRaw string
	var prevLoginFound, loginUpdated bool
	if body.Username != "" {
		ref, host, err := qbtLoginRef(next.BaseURL)
		if err != nil || host == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "保存登录需要先填 qBittorrent 地址"})
			return
		}
		loginRef, loginHost = ref, host
		encoded, err := json.Marshal(qbtLogin{Username: body.Username, Password: body.Password})
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		prevLoginRaw, prevLoginFound, _ = a.vault.Get(loginRef, loginHost)
		if _, err := a.vault.Set(loginRef, string(encoded), loginHost); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		loginUpdated = true
	}
	saved, err := a.updateQBittorrentSettingsLocked(func(cur *qbittorrentSettings) error {
		if body.BaseURL != "" {
			origin, err := qbittorrent.ValidateBaseURL(body.BaseURL)
			if err != nil {
				return settingsInvalid("qBittorrent 地址无效")
			}
			cur.BaseURL = origin
		}
		if body.Category != "" {
			cur.Category = strings.TrimSpace(body.Category)
		}
		if body.Tags != "" {
			cur.Tags = strings.TrimSpace(body.Tags)
		}
		if cur.Category == "" {
			cur.Category = qbittorrent.DefaultCategory
		}
		if cur.Tags == "" {
			cur.Tags = qbittorrent.ProjectTag
		}
		for _, tag := range strings.Split(cur.Tags, ",") {
			if strings.TrimSpace(tag) == "" {
				return settingsInvalid("tags 不能含空项")
			}
		}
		return nil
	})
	if err != nil {
		if loginUpdated {
			if prevLoginFound {
				_, _ = a.vault.Set(loginRef, prevLoginRaw, loginHost)
			} else {
				_, _ = a.vault.Delete(loginRef)
			}
		}
		if message, invalid := settingsValidationMessage(err); invalid {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": message})
			return
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	loginSaved, revision := a.qbtLoginSaved()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "qbittorrent": qbtSettingsView(saved, loginSaved, revision)})
}

// testQBittorrent checks the qBittorrent connection read-only, mirroring
// Python's qbt_preflight: login, then app/version, app/webapiVersion,
// app/preferences and torrents/info, all read without changing anything.
// Body fields override the saved settings for this one test only;
// changing the address without supplying a login is refused.
func (a *App) testQBittorrent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BaseURL  string `json:"base_url"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(r, &body); err != nil || strings.ContainsAny(body.Username+body.Password, "\r\n") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	saved, err := a.loadQBittorrentSettings()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	baseURL := saved.BaseURL
	if body.BaseURL != "" {
		origin, err := qbittorrent.ValidateBaseURL(body.BaseURL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "qBittorrent 地址无效"})
			return
		}
		baseURL = origin
	}
	username, password := body.Username, body.Password
	if (username == "") != (password == "") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "qBittorrent 用户名与密码须同时填写"})
		return
	}
	if username == "" {
		if body.BaseURL != "" && body.BaseURL != saved.BaseURL {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "地址已改变，请填写登录"})
			return
		}
		login, _, ok := a.savedQBittorrentLogin()
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "QBITTORRENT_NOT_CONFIGURED", "error": "尚未保存该地址的登录"})
			return
		}
		username, password = login.Username, login.Password
	}
	if baseURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "qBittorrent 地址不能为空"})
		return
	}
	client, err := qbittorrent.NewClient(qbittorrent.Config{BaseURL: baseURL, Username: username, Password: password})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "qBittorrent 地址无效"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	result, err := qbtPreflight(ctx, client)
	if err != nil {
		code := "QBITTORRENT_UNAVAILABLE"
		message := "连不上 qBittorrent：确认它正在运行，且地址就是它的 WebUI 端口"
		switch {
		case errors.Is(err, qbittorrent.ErrAuthFailed):
			code = "AUTH_FAILED"
			message = "已经连上 qBittorrent，但用户名或密码不对（qB 默认用户名是 admin）"
		case errors.Is(err, qbittorrent.ErrBanned):
			code = "BANNED"
			message = "qBittorrent 暂时封禁了本机 IP，等封禁时间过去再试（" + err.Error() + "）"
		case errors.Is(err, qbittorrent.ErrUnsupportedVersion):
			code = "UNSUPPORTED_VERSION"
			message = "已连上 qBittorrent，但版本不受支持（仅支持 4.6.0–5.x）"
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": code, "error": message})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "qbittorrent": result})
}

// qbtPreflightResult is the read-only qBittorrent check result.
type qbtPreflightResult struct {
	Version       string         `json:"version"`
	WebAPIVersion string         `json:"webapi_version"`
	Paths         map[string]any `json:"paths"`
	TorrentCount  int            `json:"torrent_count"`
	StateCounts   map[string]int `json:"state_counts"`
}

// qbtPreflight runs the read-only check: login, versions, preferences and
// the torrent list. It changes nothing on the server.
func qbtPreflight(ctx context.Context, client *qbittorrent.Client) (qbtPreflightResult, error) {
	if err := client.Login(ctx); err != nil {
		return qbtPreflightResult{}, err
	}
	version, webAPI, err := client.Version(ctx)
	if err != nil {
		return qbtPreflightResult{}, err
	}
	if _, err := client.Capabilities(ctx); err != nil {
		return qbtPreflightResult{}, err
	}
	preferences, err := client.Preferences(ctx)
	if err != nil {
		return qbtPreflightResult{}, err
	}
	rows, err := client.Info(ctx)
	if err != nil {
		return qbtPreflightResult{}, err
	}
	paths := map[string]any{}
	for _, key := range []string{"save_path", "temp_path", "temp_path_enabled", "auto_tmm_enabled"} {
		if value, ok := preferences[key]; ok {
			paths[key] = value
		}
	}
	counts := map[string]int{}
	for _, row := range rows {
		counts[row.State]++
	}
	return qbtPreflightResult{
		Version: version.String(), WebAPIVersion: webAPI,
		Paths: paths, TorrentCount: len(rows), StateCounts: counts,
	}, nil
}

// effectiveDownloadRequest fills a download request from the saved
// qBittorrent settings wherever the call left a field blank. A half-filled
// login stays invalid, and a saved login is only applied when the call
// uses the saved address (or names no address at all): a login bound to
// one host is never sent to another.
func (a *App) effectiveDownloadRequest(body downloadRequest) (downloadRequest, bool) {
	if (body.Username == "") != (body.Password == "") {
		return body, false
	}
	saved, err := a.loadQBittorrentSettings()
	if err != nil {
		return body, false
	}
	if body.BaseURL == "" {
		body.BaseURL = saved.BaseURL
	}
	if body.Username == "" && body.Password == "" {
		if body.BaseURL != "" && body.BaseURL != saved.BaseURL {
			return body, false
		}
		login, _, ok := a.savedQBittorrentLogin()
		if !ok {
			return body, false
		}
		body.Username, body.Password = login.Username, login.Password
	}
	if body.Category == "" {
		body.Category = saved.Category
	}
	if body.Tags == "" {
		body.Tags = saved.Tags
	}
	return body, true
}

func (a *App) unifyQBittorrentTags(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BaseURL  string `json:"base_url"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(r, &body); err != nil || body.BaseURL == "" || body.Username == "" || body.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	client, err := qbittorrent.NewClient(qbittorrent.Config{BaseURL: body.BaseURL, Username: body.Username, Password: body.Password})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	changed, err := client.UnifyLegacyTags(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "QBITTORRENT_UNAVAILABLE", "error": "旧标签没有改完"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed, "note": "旧的 musicops-task 标签已并入 MusicOps。没有开始下载。"})
}
