package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/cookies"
	"github.com/wsdbb72/MusicOps/native/core/internal/gamdl"
)

type appleMusicCookieStatusCache struct {
	Valid              bool
	Storefront         string
	SubscriptionActive bool
	Error              string
	CheckedNS          int64
}

func (a *App) clearAppleMusicCookieStatusCache() {
	if a == nil {
		return
	}
	a.appleMusicCookieStatusMu.Lock()
	a.appleMusicCookieStatus = nil
	a.appleMusicCookieStatusMu.Unlock()
}

func (a *App) recordAppleMusicCookieStatusCache(status appleMusicCookieStatusCache) {
	if a == nil {
		return
	}
	status.CheckedNS = a.currentNow().UnixNano()
	a.appleMusicCookieStatusMu.Lock()
	copied := status
	a.appleMusicCookieStatus = &copied
	a.appleMusicCookieStatusMu.Unlock()
}

func (a *App) recordAppleMusicCookieStatusFromProbe(result appleMusicProbeResult) {
	storefront := result.Storefront
	if storefront == "" {
		storefront = a.appleMusicStorefront()
	}
	valid := result.Saved && result.LoggedIn && !result.Expired
	message := ""
	if !valid {
		message = sanitizeAppleMusicMessage(result.Message)
		if message == "" {
			if result.Expired {
				message = "Apple Music Cookie 登录态已失效"
			} else {
				message = "Apple Music Cookie 无效"
			}
		}
	}
	a.recordAppleMusicCookieStatusCache(appleMusicCookieStatusCache{
		Valid:              valid,
		Storefront:         storefront,
		SubscriptionActive: valid && result.SubscriptionActive,
		Error:              message,
	})
}

func (a *App) appleMusicCookieStatusForStatus() appleMusicCookieStatusPayload {
	storefront := a.appleMusicStorefront()
	payload := appleMusicCookieStatusPayload{Storefront: storefront}
	if a == nil {
		payload.Error = "未保存 Apple Music Cookie"
		return payload
	}
	if a.appleMusicCookieSource() == "" {
		payload.Error = "未保存 Apple Music Cookie"
		return payload
	}
	health, _ := a.appleMusicHealthSnapshot()
	a.appleMusicCookieStatusMu.RLock()
	cache := a.appleMusicCookieStatus
	var cached appleMusicCookieStatusCache
	hasCache := cache != nil
	if hasCache {
		cached = *cache
	}
	a.appleMusicCookieStatusMu.RUnlock()
	if hasCache && cached.Storefront != "" {
		payload.Storefront = cached.Storefront
	}
	if health.State.Invalid {
		payload.Valid = false
		payload.SubscriptionActive = false
		payload.Error = sanitizeAppleMusicMessage(health.State.Reason)
		if payload.Error == "" {
			payload.Error = "Apple Music Cookie 登录态已失效"
		}
		return payload
	}
	if hasCache {
		payload.Valid = cached.Valid
		payload.SubscriptionActive = cached.Valid && cached.SubscriptionActive
		payload.Error = sanitizeAppleMusicMessage(cached.Error)
		return payload
	}
	rows, err := a.appleMusicCookieRows()
	if err != nil {
		payload.Error = sanitizeAppleMusicMessage(err.Error())
		if payload.Error == "" {
			payload.Error = "Apple Music Cookie 不可用"
		}
		return payload
	}
	if gamdl.MediaUserToken(rows) == "" {
		payload.Error = "Cookie 缺少 media-user-token"
		return payload
	}
	payload.Valid = true
	payload.SubscriptionActive = true
	return payload
}

func (a *App) recordAppleMusicAccountMasked(masked string) error {
	masked = strings.TrimSpace(masked)
	if masked == "" || a == nil {
		return nil
	}
	a.appleMusicLoginMu.Lock()
	a.appleMusicAccountMaskedValue = masked
	a.appleMusicLoginMu.Unlock()
	if a.engine == nil {
		return nil
	}
	return a.updateAppleMusicSettings(func(cur *appleMusicSettings) {
		cur.AccountMasked = masked
	})
}

func (a *App) appleMusicAccountMasked() string {
	if a == nil {
		return ""
	}
	a.appleMusicLoginMu.Lock()
	masked := a.appleMusicAccountMaskedValue
	a.appleMusicLoginMu.Unlock()
	if masked != "" {
		return masked
	}
	if a.engine == nil {
		return ""
	}
	settings, err := a.loadAppleMusicSettings()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(settings.AccountMasked)
}

func cookiesRowsFromParsed(parsed []cookies.Cookie) []gamdl.Cookie {
	rows := make([]gamdl.Cookie, 0, len(parsed))
	for _, cookie := range parsed {
		row := gamdl.Cookie{
			Domain: cookie.Domain, Path: cookie.Path, Name: cookie.Name,
			Value: cookie.Value, Secure: cookie.Secure, HTTPOnly: cookie.HTTPOnly,
		}
		if cookie.ExpirationDate != nil {
			row.Expires = int64(*cookie.ExpirationDate)
		} else if cookie.Expires != nil {
			row.Expires = int64(*cookie.Expires)
		}
		rows = append(rows, row)
	}
	return rows
}

func appleMusicHostMatches(domain string) bool {
	domain = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if domain == "" {
		return false
	}
	return applemusicHost == domain || strings.HasSuffix(applemusicHost, "."+domain)
}

func parseAppleMusicRefreshCookies(content, format string) (parsed []cookies.Cookie, netscape string, err error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, "", errors.New("Cookie 内容为空")
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" {
		format = "auto"
	}
	isJSON := gamdl.LooksLikeJSON([]byte(content))
	switch format {
	case "auto":
	case "json":
		isJSON = true
	case "netscape", "txt", "cookies", "cookies.txt":
		isJSON = false
	default:
		return nil, "", errors.New("format 只支持 auto、json 或 netscape")
	}
	if len(content) > applemusicMaxCookie {
		return nil, "", errors.New("Cookie 内容过大")
	}
	var rows []gamdl.Cookie
	if isJSON {
		parsed, err = cookies.ParseEditor(content, applemusicHost)
		if err != nil {
			return nil, "", err
		}
		rows = cookiesRowsFromParsed(parsed)
	} else {
		rawRows := gamdl.ParseNetscape(content)
		if len(rawRows) == 0 {
			return nil, "", errors.New("Netscape Cookie 文件没有可用行")
		}
		rows = make([]gamdl.Cookie, 0, len(rawRows))
		parsed = make([]cookies.Cookie, 0, len(rawRows))
		for _, row := range rawRows {
			if !appleMusicHostMatches(row.Domain) {
				continue
			}
			row.Domain = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(row.Domain)), ".")
			if row.Path == "" {
				row.Path = "/"
			}
			rows = append(rows, row)
			cookie := cookies.Cookie{
				Name: row.Name, Value: row.Value, Domain: row.Domain, Path: row.Path,
				Secure: row.Secure, HTTPOnly: row.HTTPOnly,
			}
			if row.Expires > 0 {
				expiry := float64(row.Expires)
				cookie.ExpirationDate = &expiry
			}
			parsed = append(parsed, cookie)
		}
		if len(parsed) == 0 {
			return nil, "", errors.New("Netscape Cookie 中没有 music.apple.com 的条目")
		}
	}
	if len(rows) == 0 || len(parsed) == 0 {
		return nil, "", errors.New("没有属于 music.apple.com 的 Cookie")
	}
	if gamdl.MediaUserToken(rows) == "" {
		return nil, "", errors.New("Cookie 缺少 media-user-token")
	}
	encoded, err := cookies.Marshal(parsed)
	if err != nil {
		return nil, "", err
	}
	if _, err := cookies.Unmarshal(encoded); err != nil {
		return nil, "", err
	}
	netscape = gamdl.FormatNetscape(rows)
	// Round-trip the canonical Netscape form so a malformed row can never be
	// written to disk or handed to gamdl.
	if len(gamdl.ParseNetscape(netscape)) != len(rows) {
		return nil, "", errors.New("Cookie 格式无效")
	}
	return parsed, netscape, nil
}

// atomicReplaceCookieFile is a test seam for the atomic cookie file writer.
var atomicReplaceCookieFile = replaceFileAtomically

// writeAppleMusicCookieFile persists the gamdl Netscape cookie file. Atomic
// replace is preferred, but container deployments often mount one cookie file
// (/opt/musicops/secrets/apple_music_cookies.txt) from a root-owned parent
// directory. In that layout temp creation beside the target is denied and
// rename over the bind mount returns EBUSY, while the mounted file itself is
// writable by the container user. Fall back to an in-place overwrite of that
// verified regular file so a fresh wrapper login really refreshes cookies.txt.
func writeAppleMusicCookieFile(path string, data, previous []byte, fileExisted bool, previousMode os.FileMode) error {
	atomicErr := atomicReplaceCookieFile(path, data, 0o600)
	if atomicErr == nil {
		return nil
	}
	if !fileExisted {
		return atomicErr
	}
	info, statErr := os.Lstat(path)
	if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return atomicErr
	}
	if err := overwriteRegularFileInPlace(path, data, info.Mode().Perm()); err != nil {
		_ = overwriteRegularFileInPlace(path, previous, previousMode)
		return fmt.Errorf("%v; in-place write failed: %w", atomicErr, err)
	}
	return nil
}

func overwriteRegularFileInPlace(path string, data []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if written, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	} else if written != len(data) {
		_ = file.Close()
		return fmt.Errorf("short write: %d of %d bytes", written, len(data))
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if mode != 0 {
		_ = file.Chmod(mode)
	}
	return file.Close()
}

// applyAppleMusicCookieContent validates and atomically persists a media
// cookie into both the Vault and the configured gamdl cookies.txt path, with
// file and Vault rollback on failure. It is shared by manual refresh and the
// unified wrapper 2FA flow so both sides never drift.
func (a *App) applyAppleMusicCookieContent(ctx context.Context, content, format string) (valid, subscriptionActive bool, storefront, message, code string, status int) {
	parsed, netscape, err := parseAppleMusicRefreshCookies(content, format)
	if err != nil {
		return false, false, "", sanitizeAppleMusicMessage(err.Error()), "INVALID_COOKIE", http.StatusBadRequest
	}
	if a.vault == nil {
		return false, false, "", "", "SETTINGS_UNAVAILABLE", http.StatusServiceUnavailable
	}
	encoded, err := cookies.Marshal(parsed)
	if err != nil {
		return false, false, "", "Cookie 序列化失败", "INVALID_COOKIE", http.StatusBadRequest
	}
	unlock := a.lockKey("settings:" + string(applemusicStreamingRef))
	defer unlock()

	cookiePath := strings.TrimSpace(os.Getenv("MUSICOPS_GAMDL_COOKIES_PATH"))
	var previousFile []byte
	var previousFileMode os.FileMode
	fileExisted := false
	fileWritten := false
	if cookiePath != "" {
		if info, statErr := os.Lstat(cookiePath); statErr == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return false, false, "", "Cookie 路径必须是普通文件", "INVALID_COOKIE_PATH", http.StatusBadRequest
			}
			previous, readErr := readFileLimited(cookiePath, applemusicMaxCookie)
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				return false, false, "", "无法读取现有 Cookie 文件", "COOKIE_STORE_FAILED", http.StatusServiceUnavailable
			}
			previousFile = previous
			previousFileMode = info.Mode().Perm()
			fileExisted = true
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return false, false, "", "Cookie 路径不可用", "COOKIE_STORE_FAILED", http.StatusServiceUnavailable
		}
		parent := filepath.Dir(cookiePath)
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return false, false, "", "Cookie 目录不可用", "COOKIE_STORE_FAILED", http.StatusServiceUnavailable
		}
		if info, dirErr := os.Lstat(parent); dirErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false, false, "", "Cookie 目录不可用", "COOKIE_STORE_FAILED", http.StatusServiceUnavailable
		}
		if err := writeAppleMusicCookieFile(cookiePath, []byte(netscape), previousFile, fileExisted, previousFileMode); err != nil {
			return false, false, "", "Cookie 文件写入失败", "COOKIE_STORE_FAILED", http.StatusServiceUnavailable
		}
		fileWritten = true
	}
	prevValue, prevFound, _ := a.vault.Get(applemusicStreamingRef, applemusicHost)
	rollbackFile := func() {
		if !fileWritten || cookiePath == "" {
			return
		}
		if fileExisted {
			mode := previousFileMode
			if mode == 0 {
				mode = 0o600
			}
			_ = writeAppleMusicCookieFile(cookiePath, previousFile, previousFile, true, mode)
		} else {
			_ = os.Remove(cookiePath)
		}
	}
	if _, err := a.vault.Set(applemusicStreamingRef, encoded, applemusicHost); err != nil {
		rollbackFile()
		return false, false, "", "", "SETTINGS_UNAVAILABLE", http.StatusServiceUnavailable
	}
	rollbackVault := func() {
		if prevFound {
			_, _ = a.vault.Set(applemusicStreamingRef, prevValue, applemusicHost)
		} else {
			_, _ = a.vault.Delete(applemusicStreamingRef)
		}
	}
	if err := a.updateAppleMusicSettings(func(cur *appleMusicSettings) {
		cur.Enabled = true
		cur.EnabledSet = true
	}); err != nil {
		rollbackVault()
		rollbackFile()
		return false, false, "", "", "SETTINGS_UNAVAILABLE", http.StatusServiceUnavailable
	}
	a.clearAppleMusicCookieStatusCache()

	result, probeErr := a.appleMusicProbe(ctx)
	storefront = a.appleMusicStorefront()
	valid = false
	subscriptionActive = false
	message = ""
	if probeErr != nil {
		message = sanitizeAppleMusicMessage(probeErr.Error())
		if message == "" {
			message = "Apple Music 账号接口暂时不可用"
		}
		a.recordAppleMusicCookieStatusCache(appleMusicCookieStatusCache{
			Valid:      false,
			Storefront: storefront,
			Error:      message,
		})
	} else {
		if result.Storefront != "" {
			storefront = result.Storefront
		}
		valid = result.Saved && result.LoggedIn && !result.Expired
		subscriptionActive = valid && result.SubscriptionActive
		if result.Expired {
			a.recordAppleMusicCookieInvalid(result.Code, result.Message)
		} else if valid {
			a.recordAppleMusicCookieValid()
		}
		a.recordAppleMusicCookieStatusCache(appleMusicCookieStatusCache{
			Valid:              valid,
			Storefront:         storefront,
			SubscriptionActive: subscriptionActive,
			Error: func() string {
				if valid {
					return ""
				}
				return sanitizeAppleMusicMessage(result.Message)
			}(),
		})
		if valid {
			message = sanitizeAppleMusicMessage(result.Message)
			if message == "" {
				message = "Apple Music Cookie 已更新并校验有效"
			}
		} else {
			message = sanitizeAppleMusicMessage(result.Message)
			if message == "" {
				message = "Apple Music Cookie 已保存，但登录态无效"
			}
		}
	}
	return valid, subscriptionActive, storefront, message, "", http.StatusOK
}

func (a *App) appleMusicCookiesRefresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Content string `json:"content"`
		Format  string `json:"format"`
	}
	if err := decodeLimit(r, &body, applemusicMaxCookie+(1<<20)); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	valid, subscriptionActive, storefront, message, code, status := a.applyAppleMusicCookieContent(r.Context(), body.Content, body.Format)
	if code != "" {
		writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": message})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"valid":               valid,
		"storefront":          storefront,
		"subscription_active": subscriptionActive,
		"message":             message,
	})
}
