package app

// Apple Music gamdl integration: saved Cookie-Editor export (encrypted in
// the Vault), gamdl availability, the login probe and the admin alert event.
// The cookie value never leaves the Vault or the 0600 temporary file gamdl
// reads, and no log line or API response echoes it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/cookies"
	"github.com/wsdbb72/MusicOps/native/core/internal/gamdl"
)

const (
	applemusicStreamingRef = "vault://streaming/applemusic"
	applemusicHost         = "music.apple.com"
	applemusicMaxCookie    = 8 << 20
)

var applemusicSettingsKey = []byte("app/settings/streaming/applemusic")
var appleMusicHealthKey = []byte("app/settings/streaming/applemusic/health")

// appleMusicSettings is the non-secret part of the Apple Music source.
type appleMusicSettings struct {
	Enabled       bool   `json:"enabled"`
	EnabledSet    bool   `json:"enabled_set,omitempty"`
	CodecPriority string `json:"codec_priority,omitempty"`
	Storefront    string `json:"storefront,omitempty"`
	AccountMasked string `json:"account_masked,omitempty"`
	UpdatedNS     int64  `json:"updated_ns"`
}

// appleMusicEnabled reports the effective enable switch. When the user has
// never saved an explicit switch value, a ready gamdl + cookie configuration
// is enabled automatically; an explicit disable (or clearing the cookie)
// still turns it off.
func (s appleMusicSettings) appleMusicEnabled() bool {
	if s.EnabledSet {
		return s.Enabled
	}
	return true
}

type appleMusicHealthDoc struct {
	State   gamdl.HealthState  `json:"state"`
	Wrapper gamdl.HealthState  `json:"wrapper,omitempty"`
	Events  []gamdl.AlertEvent `json:"events,omitempty"`
}

func (a *App) loadAppleMusicSettings() (appleMusicSettings, error) {
	var out appleMusicSettings
	_, err := a.loadJSONSetting(applemusicSettingsKey, &out)
	if err != nil {
		return appleMusicSettings{}, err
	}
	out.CodecPriority = gamdl.NormalizeCodecPriority(out.CodecPriority)
	out.Storefront = normalizeAppleMusicStorefront(out.Storefront)
	return out, nil
}

func (a *App) updateAppleMusicSettings(mutate func(*appleMusicSettings)) error {
	return a.updateJSONSetting(applemusicSettingsKey, func(found bool, raw []byte) ([]byte, error) {
		doc := appleMusicSettings{}
		if found && len(raw) > 0 {
			if err := json.Unmarshal(raw, &doc); err != nil {
				return nil, err
			}
		}
		mutate(&doc)
		doc.CodecPriority = gamdl.NormalizeCodecPriority(doc.CodecPriority)
		doc.Storefront = normalizeAppleMusicStorefront(doc.Storefront)
		doc.UpdatedNS = a.now().UnixNano()
		return json.Marshal(doc)
	})
}

// appleMusicStorefront returns the configured storefront, with the
// MUSICOPS_APPLE_STOREFRONT environment variable taking precedence.
func (a *App) appleMusicStorefront() string {
	if raw := strings.TrimSpace(os.Getenv("MUSICOPS_APPLE_STOREFRONT")); raw != "" {
		return normalizeAppleMusicStorefront(raw)
	}
	settings, err := a.loadAppleMusicSettings()
	if err != nil {
		return "cn"
	}
	return normalizeAppleMusicStorefront(settings.Storefront)
}

// appleMusicCodecPriority returns MUSICOPS_GAMDL_CODEC_PRIORITY when set,
// otherwise the saved preference. Invalid names always fall back to ALAC.
func (a *App) appleMusicCodecPriority() string {
	if raw := strings.TrimSpace(os.Getenv("MUSICOPS_GAMDL_CODEC_PRIORITY")); raw != "" {
		return gamdl.NormalizeCodecPriority(raw)
	}
	settings, err := a.loadAppleMusicSettings()
	if err != nil {
		return gamdl.DefaultCodecPriority
	}
	return gamdl.NormalizeCodecPriority(settings.CodecPriority)
}

// appleMusicWrapperURL returns the optional wrapper base URL. It is read
// from the environment only so the address and any account token stay out
// of the settings documents and the WebUI response.
func (a *App) appleMusicWrapperURL() string {
	a.maybeHotSwitchAppleMusicWrapper()
	return a.ensureAppleMusicWrapperBaseURL()
}

// appleMusicWrapperAccountURL is the upstream account URL passed to the
// wrapper service for probes and decryption. Never returned to the browser.
func (a *App) appleMusicWrapperAccountURL() string {
	return strings.TrimSpace(os.Getenv("MUSICOPS_WRAPPER_ACCOUNT_URL"))
}

// appleMusicWrapperProbe checks the optional sidecar. A missing URL is not
// an error and leaves the direct gamdl path untouched.
func (a *App) appleMusicWrapperProbe(ctx context.Context) (gamdl.WrapperStatus, error) {
	base := a.appleMusicWrapperURL()
	if base == "" {
		return gamdl.WrapperStatus{}, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, err := gamdl.ProbeWrapper(probeCtx, base, nil)
	if err != nil {
		status.Configured = true
		status.Healthy = false
		status.ALACReady = false
		if status.Code == "" {
			status.Code = gamdl.CodeWrapperUnavailable
		}
		if status.Message == "" {
			status.Message = "wrapper 探活失败：" + err.Error()
		}
	}
	return status, err
}

const appleMusicWrapperBusyGrace = 10 * time.Minute

func (a *App) resetAppleMusicWrapperBusy() {
	a.wrapperBusyMu.Lock()
	a.wrapperBusySince = time.Time{}
	a.wrapperBusyMu.Unlock()
}

func (a *App) appleMusicWrapperBusyExceeded(now time.Time) bool {
	a.wrapperBusyMu.Lock()
	defer a.wrapperBusyMu.Unlock()
	if a.wrapperBusySince.IsZero() {
		a.wrapperBusySince = now
		return false
	}
	return now.Sub(a.wrapperBusySince) >= appleMusicWrapperBusyGrace
}

// observeAppleMusicWrapper probes the wrapper and advances its persisted
// alert state. Unconfigured wrappers never alert; a configured wrapper that
// is unreachable or whose account login fails emits a cooled-down event.
func (a *App) observeAppleMusicWrapper(ctx context.Context) gamdl.WrapperStatus {
	status, _ := a.appleMusicWrapperProbe(ctx)
	if !status.Configured {
		return status
	}
	if status.Healthy && status.APKMissing {
		// Missing APK degrades gracefully to direct gamdl/AAC without
		// emitting repeated wrapper alerts.
		a.resetAppleMusicWrapperBusy()
		return status
	}
	ready := status.Healthy && status.ALACReady && (!status.AccountConfigured || status.LoggedIn)
	if ready {
		a.resetAppleMusicWrapperBusy()
		a.recordAppleMusicWrapperValid()
		return status
	}
	if status.Code == gamdl.CodeWrapperWorkerBusy {
		// A brief native worker recycle is transient: stay silent within the
		// grace window, but escalate if wrapper stays continuously busy long
		// enough to indicate a stuck worker.
		if !a.appleMusicWrapperBusyExceeded(a.now()) {
			return status
		}
		a.recordAppleMusicWrapperInvalid(gamdl.CodeWrapperWorkerBusy, "wrapper 持续繁忙超过 10 分钟，请检查原生 worker 状态")
		return status
	}
	a.resetAppleMusicWrapperBusy()
	code := status.Code
	reason := status.Message
	switch {
	case status.Healthy && !status.LoggedIn:
		code = gamdl.CodeWrapperAuthFailed
		if reason == "" {
			reason = "wrapper 账号登录态失效"
		}
	case status.Healthy && !status.ALACReady:
		code = gamdl.CodeWrapperUnavailable
		if reason == "" {
			reason = "wrapper 未报告 ALAC 就绪"
		}
	case !status.Healthy:
		if code == "" || code == "APPLEMUSIC_WRAPPER_HEALTHY" {
			code = gamdl.CodeWrapperUnavailable
		}
		if reason == "" {
			reason = "wrapper 不可用"
		}
	}
	a.recordAppleMusicWrapperInvalid(code, reason)
	return status
}

func (a *App) recordAppleMusicWrapperInvalid(code, reason string) gamdl.HealthDecision {
	decision := gamdl.HealthDecision{}
	err := a.updateJSONSetting(appleMusicHealthKey, func(found bool, raw []byte) ([]byte, error) {
		doc := appleMusicHealthDoc{}
		if found && len(raw) > 0 {
			if err := json.Unmarshal(raw, &doc); err != nil {
				return nil, err
			}
		}
		if code == "" {
			code = gamdl.CodeWrapperUnavailable
		}
		decision = doc.Wrapper.ObserveWrapper(false, code, reason, a.now(), gamdl.DefaultAlertCooldown)
		if decision.Alert != nil {
			doc.Events = append(doc.Events, *decision.Alert)
			if len(doc.Events) > 20 {
				doc.Events = doc.Events[len(doc.Events)-20:]
			}
		}
		return json.Marshal(doc)
	})
	if err != nil {
		return gamdl.HealthDecision{}
	}
	return decision
}

func (a *App) recordAppleMusicWrapperValid() gamdl.HealthDecision {
	decision := gamdl.HealthDecision{}
	err := a.updateJSONSetting(appleMusicHealthKey, func(found bool, raw []byte) ([]byte, error) {
		doc := appleMusicHealthDoc{}
		if found && len(raw) > 0 {
			if err := json.Unmarshal(raw, &doc); err != nil {
				return nil, err
			}
		}
		decision = doc.Wrapper.ObserveWrapper(true, "", "", a.now(), gamdl.DefaultAlertCooldown)
		if decision.Recovered != nil {
			doc.Events = append(doc.Events, *decision.Recovered)
			if len(doc.Events) > 20 {
				doc.Events = doc.Events[len(doc.Events)-20:]
			}
		}
		return json.Marshal(doc)
	})
	if err != nil {
		return gamdl.HealthDecision{}
	}
	return decision
}

// appleMusicGamdlBin resolves the gamdl executable: MUSICOPS_GAMDL_BIN first,
// then the program on PATH.
func (a *App) appleMusicGamdlBin() string {
	raw := strings.TrimSpace(os.Getenv("MUSICOPS_GAMDL_BIN"))
	if raw != "" {
		if info, err := os.Stat(raw); err == nil && !info.IsDir() {
			return raw
		}
		if resolved, err := exec.LookPath(raw); err == nil {
			return resolved
		}
		return ""
	}
	for _, name := range []string{"gamdl", "gamdl.exe"} {
		if resolved, err := exec.LookPath(name); err == nil {
			return resolved
		}
	}
	return ""
}

// appleMusicCookieSource reports where the cookie comes from without reading
// its value: "env" for MUSICOPS_GAMDL_COOKIES_PATH, "vault" for a saved export.
func (a *App) appleMusicCookieSource() string {
	if path := strings.TrimSpace(os.Getenv("MUSICOPS_GAMDL_COOKIES_PATH")); path != "" {
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 0 {
			return "env"
		}
	}
	if a == nil || a.vault == nil {
		return ""
	}
	raw, found, err := a.vault.Get(applemusicStreamingRef, applemusicHost)
	if err != nil || !found || strings.TrimSpace(raw) == "" {
		return ""
	}
	return "vault"
}

// appleMusicCookieRows reads and parses the cookie set for the login probe.
func (a *App) appleMusicCookieRows() ([]gamdl.Cookie, error) {
	if path := strings.TrimSpace(os.Getenv("MUSICOPS_GAMDL_COOKIES_PATH")); path != "" {
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 0 {
			raw, readErr := readFileLimited(path, applemusicMaxCookie)
			if readErr != nil {
				return nil, readErr
			}
			text, _, decodeErr := gamdl.DecodeCookieFile(raw, applemusicHost)
			if decodeErr != nil {
				return nil, decodeErr
			}
			return gamdl.ParseNetscape(text), nil
		}
	}
	if a == nil || a.vault == nil {
		return nil, errors.New("未配置 Apple Music Cookie")
	}
	raw, found, err := a.vault.Get(applemusicStreamingRef, applemusicHost)
	if err != nil {
		return nil, err
	}
	if !found || strings.TrimSpace(raw) == "" {
		return nil, errors.New("未配置 Apple Music Cookie")
	}
	parsed, err := cookies.Unmarshal(raw)
	if err != nil {
		return nil, err
	}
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
	return rows, nil
}

// appleMusicGamdlCookieFile prepares the Netscape file gamdl reads. A JSON
// export is converted into a fresh 0600 temporary file; an existing Netscape
// file is used as-is. The returned cleanup is always safe to call.
func (a *App) appleMusicGamdlCookieFile() (path string, secrets []string, cleanup func(), err error) {
	cleanup = func() {}
	if envPath := strings.TrimSpace(os.Getenv("MUSICOPS_GAMDL_COOKIES_PATH")); envPath != "" {
		if info, statErr := os.Stat(envPath); statErr == nil && !info.IsDir() && info.Size() > 0 {
			raw, readErr := readFileLimited(envPath, applemusicMaxCookie)
			if readErr != nil {
				return "", nil, cleanup, readErr
			}
			text, converted, decodeErr := gamdl.DecodeCookieFile(raw, applemusicHost)
			if decodeErr != nil {
				return "", nil, cleanup, decodeErr
			}
			rows := gamdl.ParseNetscape(text)
			secrets = gamdl.CookieSecrets(rows)
			if gamdl.MediaUserToken(rows) == "" {
				return "", secrets, cleanup, fmt.Errorf("%w: Cookie 缺少 media-user-token", gamdl.ErrAuthExpired)
			}
			if !converted {
				return envPath, secrets, cleanup, nil
			}
			tempPath, writeErr := gamdl.WriteTempCookieFile(a.workPath("incoming"), text)
			if writeErr != nil {
				return "", nil, cleanup, writeErr
			}
			return tempPath, secrets, func() { _ = os.Remove(tempPath) }, nil
		}
	}
	rows, err := a.appleMusicCookieRows()
	if err != nil {
		return "", nil, cleanup, err
	}
	secrets = gamdl.CookieSecrets(rows)
	if gamdl.MediaUserToken(rows) == "" {
		return "", secrets, cleanup, fmt.Errorf("%w: Cookie 缺少 media-user-token", gamdl.ErrAuthExpired)
	}
	text := gamdl.FormatNetscape(rows)
	tempPath, err := gamdl.WriteTempCookieFile(a.workPath("incoming"), text)
	if err != nil {
		return "", nil, cleanup, err
	}
	return tempPath, secrets, func() { _ = os.Remove(tempPath) }, nil
}

// appleMusicGamdlReady is true when gamdl is available, the source is enabled,
// and either a real wrapper-v2 endpoint or a Cookie is configured. Every other
// source keeps working when it is false.
func (a *App) appleMusicGamdlReady() bool {
	if a == nil || a.appleMusicGamdlBin() == "" {
		return false
	}
	if a.appleMusicCookieSource() == "" && !a.appleMusicWrapperV2Configured() {
		return false
	}
	settings, err := a.loadAppleMusicSettings()
	if err != nil {
		return false
	}
	return settings.appleMusicEnabled()
}

func (a *App) appleMusicViewPayload() map[string]any {
	settings, _ := a.loadAppleMusicSettings()
	bin := a.appleMusicGamdlBin()
	source := a.appleMusicCookieSource()
	health, _ := a.appleMusicHealthSnapshot()
	probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	wrapper, _ := a.appleMusicWrapperProbe(probeCtx)
	cancel()
	return map[string]any{
		"ok":                 true,
		"enabled":            settings.appleMusicEnabled(),
		"saved":              source != "",
		"cookie_source":      source,
		"gamdl_bin":          bin,
		"gamdl_available":    bin != "",
		"ready":              a.appleMusicGamdlReady(),
		"codec_priority":     a.appleMusicCodecPriority(),
		"storefront":         a.appleMusicStorefront(),
		"health":             health.State,
		"wrapper_configured": wrapper.Configured,
		"wrapper_healthy":    wrapper.Healthy,
		"wrapper_account":    wrapper.AccountConfigured,
		"wrapper_logged_in":  wrapper.LoggedIn,
		"alac_ready":         wrapper.ALACReady,
		"wrapper_code":       wrapper.Code,
		"wrapper_message":    wrapper.Message,
		"note": "配置 gamdl 与 Apple Music Cookie 后，Apple Music 作为 Hi-Res/无损优先来源接入流媒体选源与全库音质升级；" +
			"优先请求 ALAC（最高 24-bit/192kHz），可选经 wrapper 解密并输出无损 FLAC 走统一刮削、去序号命名与歌词署名。未配置时静默跳过，不影响其他来源。",
	}
}

func (a *App) appleMusicSettingsView(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.appleMusicViewPayload())
}

// saveAppleMusicSettings stores preferences and an optional cookie export.
func (a *App) saveAppleMusicSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled       *bool  `json:"enabled"`
		CodecPriority string `json:"codec_priority"`
		Storefront    string `json:"storefront"`
		CookieJSON    string `json:"cookie_json"`
		CookieText    string `json:"cookie_text"`
		Clear         bool   `json:"clear"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if a.vault == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	if body.Clear {
		if _, err := a.vault.Delete(applemusicStreamingRef); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		if err := a.updateAppleMusicSettings(func(cur *appleMusicSettings) {
			cur.Enabled = false
			cur.EnabledSet = true
		}); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		a.resetAppleMusicCookieAlert(false)
		a.clearAppleMusicCookieStatusCache()
		writeJSON(w, http.StatusOK, a.appleMusicViewPayload())
		return
	}

	cookieUpdated := false
	if raw := strings.TrimSpace(firstNonEmpty(body.CookieJSON, body.CookieText)); raw != "" {
		var parsed []cookies.Cookie
		var err error
		if gamdl.LooksLikeJSON([]byte(raw)) {
			parsed, err = cookies.ParseEditor(raw, applemusicHost)
		} else {
			rows := gamdl.ParseNetscape(raw)
			if len(rows) == 0 {
				err = errors.New("Netscape Cookie 文件没有可用行")
			} else {
				parsed = make([]cookies.Cookie, 0, len(rows))
				for _, row := range rows {
					parsed = append(parsed, cookies.Cookie{
						Name: row.Name, Value: row.Value, Domain: row.Domain, Path: row.Path,
						Secure: row.Secure, HTTPOnly: row.HTTPOnly,
					})
				}
			}
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		encoded, err := cookies.Marshal(parsed)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		if _, err := a.vault.Set(applemusicStreamingRef, encoded, applemusicHost); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		cookieUpdated = true
	}

	if err := a.updateAppleMusicSettings(func(cur *appleMusicSettings) {
		if body.CodecPriority != "" {
			cur.CodecPriority = gamdl.NormalizeCodecPriority(body.CodecPriority)
		}
		if body.Storefront != "" {
			cur.Storefront = normalizeAppleMusicStorefront(body.Storefront)
		}
		if body.Enabled != nil {
			cur.Enabled = *body.Enabled
			cur.EnabledSet = true
		} else if cookieUpdated {
			cur.Enabled = true
			cur.EnabledSet = true
		}
	}); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	if cookieUpdated {
		a.resetAppleMusicCookieAlert(true)
		a.clearAppleMusicCookieStatusCache()
	}
	writeJSON(w, http.StatusOK, a.appleMusicViewPayload())
}

// appleMusicProbeResult is the secret-free outcome of one login probe.
type appleMusicProbeResult struct {
	Saved              bool
	LoggedIn           bool
	Verified           bool
	Expired            bool
	Code               string
	HasMediaToken      bool
	Message            string
	Storefront         string
	SubscriptionActive bool
	SubscriptionKnown  bool
}

var errAppleMusicProbeUnavailable = errors.New("Apple Music 账号接口暂时不可用")

var appleDeveloperTokenPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)token(?:%22|")\s*(?::|%3A)\s*(?:%22|")([A-Za-z0-9._-]{40,})`),
	regexp.MustCompile(`(?i)"token"\s*:\s*"([^"]{40,})"`),
}

// appleMusicProbe checks media-user-token presence and, when a developer
// token is available, calls the protected account endpoint.
func (a *App) appleMusicProbe(ctx context.Context) (appleMusicProbeResult, error) {
	rows, err := a.appleMusicCookieRows()
	if err != nil {
		if a.appleMusicCookieSource() == "" {
			return appleMusicProbeResult{Code: gamdl.CodeCookieMissing, Message: "未保存 Apple Music Cookie"}, nil
		}
		return appleMusicProbeResult{}, err
	}
	token := gamdl.MediaUserToken(rows)
	if token == "" {
		return appleMusicProbeResult{
			Saved: true, Expired: true, Code: gamdl.CodeCookieExpired,
			Message:    "Cookie 中缺少 media-user-token，登录态已失效",
			Storefront: a.appleMusicStorefront(),
		}, nil
	}
	result := appleMusicProbeResult{Saved: true, LoggedIn: true, HasMediaToken: true, Storefront: a.appleMusicStorefront()}
	devToken := strings.TrimSpace(os.Getenv("MUSICOPS_APPLE_DEVELOPER_TOKEN"))
	if devToken == "" {
		devToken = a.appleMusicDeveloperToken(ctx)
	}
	if devToken == "" {
		result.Code = "APPLEMUSIC_COOKIE_UNVERIFIED"
		result.Message = "media-user-token 已存在；未能取得 Apple 开发者令牌，未做受保护接口验证"
		return result, nil
	}
	amp := a.appleMusicOrigin("amp", "https://amp-api.music.apple.com")
	endpoint := strings.TrimRight(amp, "/") + "/v1/me/account?meta=subscription"
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return appleMusicProbeResult{}, err
	}
	request.Header.Set("Authorization", "Bearer "+devToken)
	request.Header.Set("Media-User-Token", token)
	request.Header.Set("Origin", "https://music.apple.com")
	request.Header.Set("Referer", "https://music.apple.com/")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps/1.1 (+https://github.com/wsdbb72/MusicOps)")
	response, err := (&http.Client{Timeout: 15 * time.Second}).Do(request)
	if err != nil {
		return appleMusicProbeResult{}, fmt.Errorf("%w: %v", errAppleMusicProbeUnavailable, err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	switch {
	case response.StatusCode == http.StatusOK:
		result.Verified = true
		result.Code = "APPLEMUSIC_COOKIE_VALID"
		result.Message = "Apple Music 登录态有效"
		result.Storefront, result.SubscriptionActive, result.SubscriptionKnown = parseAppleMusicAccountMeta(body, result.Storefront)
		return result, nil
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		result.LoggedIn = false
		result.Expired = true
		result.Code = gamdl.CodeCookieExpired
		result.Message = fmt.Sprintf("Apple Music 受保护接口返回 HTTP %d，登录态已失效", response.StatusCode)
		return result, nil
	case response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500:
		return appleMusicProbeResult{}, fmt.Errorf("%w: HTTP %d", errAppleMusicProbeUnavailable, response.StatusCode)
	default:
		return appleMusicProbeResult{}, fmt.Errorf("%w: HTTP %d", errAppleMusicProbeUnavailable, response.StatusCode)
	}
}

// parseAppleMusicAccountMeta extracts a storefront code and subscription
// flag from flexible account response shapes. It only returns bounded scalar
// values and never echoes cookie or token material.
func parseAppleMusicAccountMeta(body []byte, fallbackStorefront string) (storefront string, subscriptionActive bool, known bool) {
	storefront = normalizeAppleMusicStorefront(fallbackStorefront)
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return storefront, false, false
	}
	var walk func(any)
	walk = func(value any) {
		switch typed := value.(type) {
		case map[string]any:
			for key, item := range typed {
				switch strings.ToLower(key) {
				case "storefront", "storefrontid", "storefront_id":
					if text, ok := item.(string); ok && text != "" {
						storefront = normalizeAppleMusicStorefront(text)
					}
				case "subscription_active", "subscriptionactive":
					if flag, ok := item.(bool); ok {
						subscriptionActive = flag
						known = true
					}
				case "issubscribed", "is_subscribed":
					if flag, ok := item.(bool); ok {
						subscriptionActive = flag
						known = true
					}
				case "subscription":
					if nested, ok := item.(map[string]any); ok {
						for _, nestedKey := range []string{"active", "isActive", "is_active", "enabled"} {
							if flag, ok := nested[nestedKey].(bool); ok {
								subscriptionActive = flag
								known = true
							}
						}
						for _, nestedKey := range []string{"status", "state"} {
							if text, ok := nested[nestedKey].(string); ok {
								switch strings.ToLower(strings.TrimSpace(text)) {
								case "active", "subscribed", "enabled", "ok":
									subscriptionActive = true
									known = true
								case "inactive", "expired", "none", "disabled", "not_subscribed", "canceled", "cancelled":
									subscriptionActive = false
									known = true
								}
							}
						}
					}
				}
				walk(item)
			}
		case []any:
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(decoded)
	if !known {
		// A successful authenticated account response implies an active
		// subscription unless the payload explicitly says otherwise.
		subscriptionActive = true
		known = true
	}
	return storefront, subscriptionActive, known
}

// appleMusicDeveloperToken scrapes the public web player token. It is a
// best-effort fallback; without it the probe still checks media-user-token.
func (a *App) appleMusicDeveloperToken(ctx context.Context) string {
	web := a.appleMusicOrigin("web", "https://music.apple.com")
	url := strings.TrimRight(web, "/") + "/" + a.appleMusicStorefront()
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	request.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36")
	request.Header.Set("Accept", "text/html")
	response, err := (&http.Client{Timeout: 15 * time.Second}).Do(request)
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return ""
	}
	for _, pattern := range appleDeveloperTokenPatterns {
		if match := pattern.FindSubmatch(body); match != nil {
			return string(match[1])
		}
	}
	return ""
}

func (a *App) appleMusicOrigin(key, fallback string) string {
	if a != nil && a.appleMusicBases != nil {
		if base := strings.TrimRight(strings.TrimSpace(a.appleMusicBases[key]), "/"); base != "" {
			return base
		}
	}
	return fallback
}

// appleMusicCookieStatusView mirrors the NetEase status endpoint: saved and
// login state only, never the cookie, plus the current admin alert.
func (a *App) appleMusicCookieStatusView(w http.ResponseWriter, r *http.Request) {
	result, err := a.appleMusicProbe(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "APPLEMUSIC_UNAVAILABLE", "error": err.Error()})
		return
	}
	var decision gamdl.HealthDecision
	if result.Expired {
		decision = a.recordAppleMusicCookieInvalid(result.Code, result.Message)
	} else if result.LoggedIn && result.Verified {
		decision = a.recordAppleMusicCookieValid()
	}
	a.recordAppleMusicCookieStatusFromProbe(result)
	wrapper := a.observeAppleMusicWrapper(r.Context())
	health, _ := a.appleMusicHealthSnapshot()
	storefront := result.Storefront
	if storefront == "" {
		storefront = a.appleMusicStorefront()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "saved": result.Saved, "logged_in": result.LoggedIn,
		"expired": result.Expired, "verified": result.Verified,
		"has_media_user_token": result.HasMediaToken,
		"code":                 result.Code, "message": result.Message,
		"storefront":          storefront,
		"subscription_active": result.SubscriptionActive,
		"gamdl_ready":         a.appleMusicGamdlReady(),
		"health":              health.State,
		"alert":               health.State.Invalid,
		"alert_emitted":       decision.Alert != nil,
		"wrapper_configured":  wrapper.Configured,
		"wrapper_healthy":     wrapper.Healthy,
		"wrapper_account":     wrapper.AccountConfigured,
		"wrapper_logged_in":   wrapper.LoggedIn,
		"alac_ready":          wrapper.ALACReady,
		"wrapper_code":        wrapper.Code,
		"wrapper_message":     wrapper.Message,
		"wrapper_health":      health.Wrapper,
	})
}

// appleMusicCheckView runs the same probe for the settings page "test" button.
func (a *App) appleMusicCheckView(w http.ResponseWriter, r *http.Request) {
	a.appleMusicCookieStatusView(w, r)
}

func (a *App) appleMusicHealthSnapshot() (appleMusicHealthDoc, error) {
	var doc appleMusicHealthDoc
	_, err := a.loadJSONSetting(appleMusicHealthKey, &doc)
	return doc, err
}

func (a *App) recordAppleMusicCookieInvalid(code, reason string) gamdl.HealthDecision {
	decision := gamdl.HealthDecision{}
	err := a.updateJSONSetting(appleMusicHealthKey, func(found bool, raw []byte) ([]byte, error) {
		doc := appleMusicHealthDoc{}
		if found && len(raw) > 0 {
			if err := json.Unmarshal(raw, &doc); err != nil {
				return nil, err
			}
		}
		if code == "" {
			code = gamdl.CodeCookieExpired
		}
		decision = doc.State.Observe(false, code, reason, a.now(), gamdl.DefaultAlertCooldown)
		if decision.Alert != nil {
			doc.Events = append(doc.Events, *decision.Alert)
			if len(doc.Events) > 20 {
				doc.Events = doc.Events[len(doc.Events)-20:]
			}
		}
		return json.Marshal(doc)
	})
	if err != nil {
		return gamdl.HealthDecision{}
	}
	return decision
}

func (a *App) recordAppleMusicCookieValid() gamdl.HealthDecision {
	decision := gamdl.HealthDecision{}
	err := a.updateJSONSetting(appleMusicHealthKey, func(found bool, raw []byte) ([]byte, error) {
		doc := appleMusicHealthDoc{}
		if found && len(raw) > 0 {
			if err := json.Unmarshal(raw, &doc); err != nil {
				return nil, err
			}
		}
		decision = doc.State.Observe(true, "", "", a.now(), gamdl.DefaultAlertCooldown)
		if decision.Recovered != nil {
			doc.Events = append(doc.Events, *decision.Recovered)
			if len(doc.Events) > 20 {
				doc.Events = doc.Events[len(doc.Events)-20:]
			}
		}
		return json.Marshal(doc)
	})
	if err != nil {
		return gamdl.HealthDecision{}
	}
	return decision
}

func (a *App) clearAppleMusicCookieAlert() {
	a.resetAppleMusicCookieAlert(false)
}

// resetAppleMusicCookieAlert clears the stored alert state. When a saved
// cookie update recovers a previously invalid login, emitRecovery also
// records the recovery event for the admin bot.
func (a *App) resetAppleMusicCookieAlert(emitRecovery bool) {
	_ = a.updateJSONSetting(appleMusicHealthKey, func(found bool, raw []byte) ([]byte, error) {
		doc := appleMusicHealthDoc{}
		if found && len(raw) > 0 {
			if err := json.Unmarshal(raw, &doc); err != nil {
				return nil, err
			}
		}
		wasInvalid := doc.State.Invalid
		if emitRecovery && wasInvalid {
			decision := doc.State.Observe(true, "", "", a.now(), gamdl.DefaultAlertCooldown)
			if decision.Recovered != nil {
				doc.Events = append(doc.Events, *decision.Recovered)
				if len(doc.Events) > 20 {
					doc.Events = doc.Events[len(doc.Events)-20:]
				}
			}
		}
		doc.State = gamdl.HealthState{}
		return json.Marshal(doc)
	})
}

// adminEventsView exposes the durable admin alert events for tgbot polling.
// It never contains cookie values or other secrets.
func (a *App) adminEventsView(w http.ResponseWriter, r *http.Request) {
	doc, err := a.appleMusicHealthSnapshot()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	since := int64(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("since")); raw != "" {
		if parsed, parseErr := parseNS(raw); parseErr == nil {
			since = parsed
		}
	}
	events := make([]gamdl.AlertEvent, 0, len(doc.Events))
	for _, event := range doc.Events {
		if since > 0 && event.AtNS <= since {
			continue
		}
		events = append(events, event)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "events": events, "count": len(events),
		"health": doc.State, "wrapper_health": doc.Wrapper,
	})
}

func parseNS(raw string) (int64, error) {
	var value int64
	_, err := fmt.Sscan(raw, &value)
	return value, err
}

// readFileLimited reads at most limit+1 bytes and rejects an oversized file.
func readFileLimited(path string, limit int64) ([]byte, error) {
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errors.New("Cookie 文件过大")
	}
	return body, nil
}
