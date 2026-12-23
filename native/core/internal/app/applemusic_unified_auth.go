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
	WrapperLoggedIn           bool `json:"wrapper_logged_in"`
	ALACReady                 bool `json:"alac_ready"`
	CookieValid               bool `json:"cookie_valid"`
	SavedCredentialsConfigured bool `json:"saved_credentials_configured"`
	Healthy                   bool `json:"healthy"`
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

// syncAppleMusicCookieFromWrapper tries to export the freshly authenticated
// web/media cookie from wrapper-v2 using the same single 2FA session. When the
// upstream does not expose a cookie export, it reports an honest failure instead
// of fabricating a cookie; plaintext credentials and cookies are never logged.
func (a *App) syncAppleMusicCookieFromWrapper(ctx context.Context) (synced, valid bool, message string) {
	base := strings.TrimRight(strings.TrimSpace(a.appleMusicWrapperActiveBaseURL()), "/")
	if base == "" {
		return false, false, "wrapper 未提供 Cookie 导出，请通过 /am_auth 单独更新 Cookie"
	}
	for _, path := range []string{"/session/cookies", "/v1/cookies", "/session/export", "/cookies.txt"} {
		status, raw, err := appleMusicWrapperV2Request(ctx, base, "GET", path, nil, 15*time.Second)
		if err != nil || status < 200 || status >= 300 || len(raw) == 0 {
			continue
		}
		content := strings.TrimSpace(string(raw))
		if strings.HasPrefix(content, "{") {
			var doc struct {
				Cookies string `json:"cookies"`
				Content string `json:"content"`
				Netscape string `json:"netscape"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				continue
			}
			content = firstNonEmpty(doc.Cookies, doc.Content, doc.Netscape)
		}
		if content == "" {
			continue
		}
		valid, _, msg, code, _ := a.applyAppleMusicCookieContent(ctx, content, "auto")
		if code == "" && valid {
			return true, true, "wrapper 登录与 Cookie 已同步刷新"
		}
		if code == "" {
			return true, false, "Cookie 已写入但校验未通过：" + messageOr(msg, "请稍后重试")
		}
		return false, false, "wrapper 导出的 Cookie 无效：" + messageOr(msg, "请稍后重试")
	}
	return false, false, "wrapper 未提供 Cookie 导出，请通过 /am_auth 单独更新 Cookie"
}

func messageOr(message, fallback string) string {
	if s := strings.TrimSpace(message); s != "" {
		return s
	}
	return fallback
}
