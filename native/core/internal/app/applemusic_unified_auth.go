package app

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// appleMusicUnifiedBooleans is the single status口径 shared by the status API,
// /am_auth reply and health/Hi-Res checks. It never contains secrets.
type appleMusicUnifiedBooleans struct {
	WrapperLoggedIn            bool `json:"wrapper_logged_in"`
	ALACReady                  bool `json:"alac_ready"`
	CookieValid                bool `json:"cookie_valid"`
	SavedCredentialsConfigured bool `json:"saved_credentials_configured"`
	Healthy                    bool `json:"healthy"`
}

func (a *App) appleMusicUnifiedStatus(ctx context.Context) appleMusicUnifiedBooleans {
	wrapper := a.observeAppleMusicWrapper(ctx)
	alacReady := wrapper.ALACReady
	if a.appleMusicWrapperExternalURL() == "" && !wrapper.APKReady {
		alacReady = false
	}
	savedConfigured, _ := a.appleMusicWrapperCredentialsStatus()
	cookieStatus := a.appleMusicCookieStatusForStatus()
	return appleMusicUnifiedBooleans{
		WrapperLoggedIn:            wrapper.LoggedIn,
		ALACReady:                  alacReady,
		CookieValid:                cookieStatus.Valid,
		SavedCredentialsConfigured: savedConfigured,
		Healthy:                    wrapper.Healthy,
	}
}

// appleMusicWrapperCookieContent extracts a cookie export or session tokens
// from a wrapper-v2 response. wrapper-v2 GET /session/credentials returns
// dev_token and music_user_token; the latter is the media-user-token cookie
// value used by gamdl and the web account probe. Secrets are never logged.
func appleMusicWrapperCookieContent(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(trimmed, "{") {
		return trimmed
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	sharedCookieForToken := func(token string) string {
		token = strings.TrimSpace(token)
		if token == "" {
			return ""
		}
		payload := []map[string]any{{
			"name": "media-user-token", "value": token,
			"domain": "music.apple.com", "path": "/",
			"secure": true, "httpOnly": true,
		}}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
	for _, key := range []string{"cookies", "content", "netscape"} {
		switch value := doc[key].(type) {
		case string:
			if content := strings.TrimSpace(value); content != "" {
				return content
			}
		case []any:
			if len(value) > 0 {
				if encoded, err := json.Marshal(value); err == nil {
					return string(encoded)
				}
			}
		}
	}
	for _, key := range []string{
		"music_user_token", "musicUserToken", "media_user_token",
		"mediaUserToken", "media-user-token",
	} {
		if token, ok := doc[key].(string); ok {
			if content := sharedCookieForToken(token); content != "" {
				return content
			}
		}
	}
	return ""
}

// syncAppleMusicCookieFromWrapper exports the freshly authenticated web/media
// cookie from wrapper-v2 using the same single 2FA session. It prefers the
// documented GET /session/credentials endpoint and retains legacy export
// probes for compatibility. When no export is available it reports an honest
// failure instead of fabricating a cookie; plaintext credentials, tokens and
// cookies are never logged.
func (a *App) syncAppleMusicCookieFromWrapper(ctx context.Context) (synced, valid bool, message string) {
	base := strings.TrimRight(strings.TrimSpace(a.appleMusicWrapperActiveBaseURL()), "/")
	if base == "" {
		return false, false, "wrapper 未配置，无法导出 Cookie"
	}
	for _, path := range []string{"/session/credentials", "/session/cookies", "/v1/cookies", "/session/export", "/cookies.txt"} {
		status, raw, err := appleMusicWrapperV2Request(ctx, base, "GET", path, nil, 15*time.Second)
		if err != nil || status < 200 || status >= 300 || len(raw) == 0 {
			continue
		}
		content := appleMusicWrapperCookieContent(raw)
		if content == "" {
			continue
		}
		valid, _, _, msg, code, _ := a.applyAppleMusicCookieContent(ctx, content, "auto")
		if code == "" && valid {
			return true, true, "wrapper 会话与 Cookie 已同步刷新"
		}
		if code == "" {
			return true, false, "Cookie 已写入但校验未通过：" + messageOr(msg, "请稍后重试")
		}
		return false, false, "wrapper 导出的 Cookie 无效：" + messageOr(msg, "请稍后重试")
	}
	return false, false, "wrapper 未能导出可用 Cookie，请稍后重试 /am_auth 统一刷新"
}

func messageOr(message, fallback string) string {
	if s := strings.TrimSpace(message); s != "" {
		return s
	}
	return fallback
}
