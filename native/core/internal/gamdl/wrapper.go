package gamdl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var wrapperProtocolCache sync.Map // map[string]string (normalized baseURL -> protocol)

// CachedWrapperProtocol returns the last detected wrapper protocol for baseURL,
// or empty string if unknown.
func CachedWrapperProtocol(baseURL string) string {
	key := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if key == "" {
		return ""
	}
	if v, ok := wrapperProtocolCache.Load(key); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// SetCachedWrapperProtocol records or clears the detected wrapper protocol for baseURL.
func SetCachedWrapperProtocol(baseURL, protocol string) {
	key := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if key == "" {
		return
	}
	if strings.TrimSpace(protocol) == "" {
		wrapperProtocolCache.Delete(key)
		return
	}
	wrapperProtocolCache.Store(key, protocol)
}

const (
	WrapperProtocolBuiltin = "builtin"
	WrapperProtocolV2      = "v2"
)

// WrapperStatus is the secret-free result of probing the optional Apple
// Music wrapper sidecar. Configured means a wrapper URL is set; Healthy
// means /healthz answered; ALACReady means the wrapper reported a valid
// account (or, without account probing, an account endpoint was configured).
type WrapperStatus struct {
	Configured        bool   `json:"configured"`
	Protocol          string `json:"protocol,omitempty"`
	Healthy           bool   `json:"healthy"`
	AccountConfigured bool   `json:"account_configured,omitempty"`
	APKReady          bool   `json:"apk_ready"`
	LoggedIn          bool   `json:"logged_in,omitempty"`
	ALACReady         bool   `json:"alac_ready"`
	AccountMasked     string `json:"account_masked,omitempty"`
	APKMissing        bool   `json:"-"`
	Code              string `json:"code,omitempty"`
	Message           string `json:"message,omitempty"`
}

// ValidateWrapperURL accepts only loopback, private network, .internal and
// single-label container host names. A public wrapper URL is rejected so
// credentials are never sent to an arbitrary internet host.
func ValidateWrapperURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("wrapper 地址无效: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("wrapper 地址只允许 http/https")
	}
	if parsed.Host == "" {
		return errors.New("wrapper 地址缺少主机")
	}
	if parsed.User != nil {
		return errors.New("wrapper 地址不能内嵌账号密码")
	}
	if parsed.Fragment != "" {
		return errors.New("wrapper 地址不能带片段")
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return errors.New("wrapper 地址缺少主机")
	}
	if host == "localhost" || host == "host.docker.internal" || host == "apple-music-wrapper" ||
		strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".local") {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
			return nil
		}
		return fmt.Errorf("拒绝公网 wrapper 地址 %q", host)
	}
	if !strings.Contains(host, ".") {
		// Docker Compose service names are single-label DNS names on the
		// private compose network.
		return nil
	}
	return fmt.Errorf("拒绝公网 wrapper 主机 %q", host)
}

// SanitizeEnv removes MusicOps-internal variables (credentials, wrapper
// tokens, cookie paths and executable hints) before launching gamdl, so the
// child only receives the explicit WrapperEnv values below.
func SanitizeEnv(base []string) []string {
	out := make([]string, 0, len(base))
	for _, entry := range base {
		key, _, found := strings.Cut(entry, "=")
		if found && strings.HasPrefix(key, "MUSICOPS_") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// WrapperEnv renders the environment variables passed to the gamdl child
// process. Only non-empty settings are emitted and no cookie or secret value
// is ever included here.
func WrapperEnv(cfg Config) []string {
	env := make([]string, 0, 3)
	if raw := strings.TrimSpace(cfg.WrapperURL); raw != "" {
		env = append(env, "MUSICOPS_GAMDL_WRAPPER_URL="+raw)
	}
	if raw := strings.TrimSpace(cfg.WrapperAccountURL); raw != "" {
		env = append(env, "MUSICOPS_WRAPPER_ACCOUNT_URL="+raw)
	}
	if codec := NormalizeCodecPriority(cfg.CodecPriority); codec != "" {
		env = append(env, "MUSICOPS_GAMDL_CODEC_PRIORITY="+codec)
	}
	return env
}

// ProbeWrapper checks /healthz and, when the wrapper has an account
// endpoint, /v1/account. It never reads or echoes account tokens.
func ProbeWrapper(ctx context.Context, baseURL string, client *http.Client) (WrapperStatus, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return WrapperStatus{}, errors.New("未配置 wrapper 地址")
	}
	if err := ValidateWrapperURL(baseURL); err != nil {
		return WrapperStatus{}, err
	}
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	if CachedWrapperProtocol(baseURL) == WrapperProtocolV2 {
		statusV2, errV2 := probeWrapperV2(ctx, client, baseURL)
		if errV2 != nil {
			var httpErr *wrapperHTTPError
			if errors.As(errV2, &httpErr) && (httpErr.Status == http.StatusNotFound || httpErr.Status == http.StatusMethodNotAllowed || httpErr.Status == http.StatusBadRequest) {
				SetCachedWrapperProtocol(baseURL, "")
			} else {
				return statusV2, errV2
			}
		} else {
			return statusV2, nil
		}
	}
	status := WrapperStatus{Configured: true, Protocol: WrapperProtocolBuiltin}
	var health struct {
		OK                bool   `json:"ok"`
		Configured        bool   `json:"configured"`
		AccountConfigured bool   `json:"account_configured"`
		DecryptConfigured bool   `json:"decrypt_configured"`
		APKReady          bool   `json:"apk_ready"`
		LoggedIn          bool   `json:"logged_in"`
		ALACReady         bool   `json:"alac_ready"`
		AccountMasked     string `json:"account_masked"`
		Code              string `json:"code"`
		Message           string `json:"message"`
	}
	if err := wrapperGetJSON(ctx, client, baseURL+"/healthz", &health); err != nil {
		var httpErr *wrapperHTTPError
		if errors.As(err, &httpErr) && (httpErr.Status == http.StatusNotFound || httpErr.Status == http.StatusMethodNotAllowed || httpErr.Status == http.StatusBadRequest) {
			statusV2, errV2 := probeWrapperV2(ctx, client, baseURL)
			if errV2 == nil && statusV2.Healthy {
				SetCachedWrapperProtocol(baseURL, WrapperProtocolV2)
			}
			return statusV2, errV2
		}
		status.Code = "APPLEMUSIC_WRAPPER_UNAVAILABLE"
		status.Message = "wrapper 健康检查失败：" + firstLine(err.Error())
		return status, err
	}
	if health.OK {
		SetCachedWrapperProtocol(baseURL, WrapperProtocolBuiltin)
	}
	if !health.OK {
		status.Code = "APPLEMUSIC_WRAPPER_UNAVAILABLE"
		status.Message = "wrapper /healthz 未返回 ok"
		return status, errors.New("wrapper /healthz 未返回 ok")
	}
	status.Healthy = true
	status.AccountConfigured = health.AccountConfigured
	status.APKReady = health.APKReady
	status.APKMissing = health.Code == "APPLEMUSIC_WRAPPER_APK_MISSING"
	status.LoggedIn = health.LoggedIn
	status.ALACReady = health.ALACReady
	status.AccountMasked = health.AccountMasked
	status.Code = "APPLEMUSIC_WRAPPER_HEALTHY"
	if health.Code != "" && health.Code != "WRAPPER_READY" {
		status.Code = health.Code
	}
	if health.Message != "" {
		status.Message = health.Message
	}
	if !health.AccountConfigured {
		if status.Message == "" {
			status.Message = "wrapper 已运行，但未配置账号接口；ALAC 解密未就绪"
		}
		return status, nil
	}
	var account struct {
		OK        bool   `json:"ok"`
		LoggedIn  bool   `json:"logged_in"`
		ALACReady bool   `json:"alac_ready"`
		Code      string `json:"code"`
		Message   string `json:"message"`
	}
	if err := wrapperGetJSON(ctx, client, baseURL+"/v1/account", &account); err != nil {
		status.Code = "APPLEMUSIC_WRAPPER_AUTH_UNVERIFIED"
		status.Message = "wrapper 账号探活失败：" + firstLine(err.Error())
		status.ALACReady = false
		return status, nil
	}
	status.LoggedIn = account.OK && account.LoggedIn
	status.ALACReady = status.LoggedIn && account.ALACReady
	if account.Code != "" {
		status.Code = account.Code
	}
	if account.Message != "" || status.Message == "" {
		status.Message = account.Message
	}
	if !status.LoggedIn {
		status.ALACReady = false
	}
	return status, nil
}

type wrapperHTTPError struct {
	Status int
}

func (e *wrapperHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d", e.Status)
}

// probeWrapperV2 supports the upstream Apple Music Wrapper v2 HTTP API
// (/health, /info, /session). It is detected when /healthz is absent so the
// built-in wrapper contract remains unchanged.
func probeWrapperV2(ctx context.Context, client *http.Client, baseURL string) (WrapperStatus, error) {
	status := WrapperStatus{Configured: true, Protocol: WrapperProtocolV2, AccountConfigured: true}
	var health struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := wrapperGetJSON(ctx, client, baseURL+"/health", &health); err != nil {
		status.Code = "APPLEMUSIC_WRAPPER_UNAVAILABLE"
		status.Message = "wrapper 健康检查失败：" + firstLine(err.Error())
		return status, err
	}
	if health.Status != "ok" {
		status.Code = "APPLEMUSIC_WRAPPER_UNAVAILABLE"
		status.Message = "wrapper /health 未返回 ok"
		return status, errors.New("wrapper /health 未返回 ok")
	}
	status.Healthy = true
	var info struct {
		Version         string `json:"version"`
		ProtocolVersion int    `json:"protocol_version"`
		Architecture    string `json:"architecture"`
		Profile         string `json:"profile"`
		Decryption      string `json:"decryption"`
	}
	if err := wrapperGetJSON(ctx, client, baseURL+"/info", &info); err != nil {
		status.Code = "APPLEMUSIC_WRAPPER_PROTOCOL_INCOMPATIBLE"
		status.Message = "wrapper /info 探测失败：" + firstLine(err.Error())
		return status, nil
	}
	compatible := info.ProtocolVersion == 1 && strings.TrimSpace(info.Profile) != "" &&
		(info.Decryption == "" || info.Decryption == "client_side")
	if !compatible {
		status.Code = "APPLEMUSIC_WRAPPER_PROTOCOL_INCOMPATIBLE"
		status.Message = "wrapper 协议不兼容或缺少 Apple Music 运行时"
		return status, nil
	}
	// A validated wrapper-v2 image embeds the pinned Apple Music runtime.
	status.APKReady = true
	// The native worker recycles itself periodically; /session briefly returns
	// 503 worker_busy while the replacement restores the cached session. Retry
	// with backoff and treat a still-busy wrapper as transient, never as an
	// expired Apple ID login.
	var session struct {
		State      string `json:"state"`
		Storefront string `json:"storefront"`
	}
	var sessionErr error
	canceled := false
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(attempt+1) * time.Second
			select {
			case <-ctx.Done():
				sessionErr = ctx.Err()
				canceled = true
			case <-time.After(backoff):
			}
			if canceled {
				break
			}
		}
		sessionErr = wrapperGetJSON(ctx, client, baseURL+"/session", &session)
		if sessionErr == nil || !wrapperSessionTransient(sessionErr) {
			break
		}
	}
	if sessionErr != nil {
		if wrapperSessionTransient(sessionErr) || errors.Is(sessionErr, context.DeadlineExceeded) {
			status.Code = CodeWrapperWorkerBusy
			status.Message = "wrapper 会话恢复中（临时繁忙），请稍后重试"
			return status, nil
		}
		status.Code = "APPLEMUSIC_WRAPPER_AUTH_UNVERIFIED"
		status.Message = "wrapper 会话状态读取失败：" + firstLine(sessionErr.Error())
		return status, nil
	}
	status.LoggedIn = session.State == "authenticated"
	status.ALACReady = status.LoggedIn
	if status.LoggedIn {
		status.Code = "WRAPPER_READY"
		status.Message = "wrapper 已登录，ALAC/Hi-Res 解密就绪"
	} else {
		status.Code = "APPLEMUSIC_WRAPPER_AUTH_FAILED"
		status.Message = "wrapper 账号未登录"
	}
	return status, nil
}

func wrapperSessionTransient(err error) bool {
	var httpErr *wrapperHTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Status == http.StatusServiceUnavailable ||
			httpErr.Status == http.StatusBadGateway ||
			httpErr.Status == http.StatusGatewayTimeout ||
			httpErr.Status == http.StatusTooManyRequests
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func wrapperGetJSON(ctx context.Context, client *http.Client, endpoint string, out any) error {
	requestCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps/gamdl-wrapper-probe")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return &wrapperHTTPError{Status: response.StatusCode}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("wrapper 返回了无效 JSON")
	}
	return nil
}
