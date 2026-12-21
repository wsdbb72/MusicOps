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
	"time"
)

// WrapperStatus is the secret-free result of probing the optional Apple
// Music wrapper sidecar. Configured means a wrapper URL is set; Healthy
// means /healthz answered; ALACReady means the wrapper reported a valid
// account (or, without account probing, an account endpoint was configured).
type WrapperStatus struct {
	Configured        bool   `json:"configured"`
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
	status := WrapperStatus{Configured: true}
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
		status.Code = "APPLEMUSIC_WRAPPER_UNAVAILABLE"
		status.Message = "wrapper 健康检查失败：" + firstLine(err.Error())
		return status, err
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
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("wrapper 返回了无效 JSON")
	}
	return nil
}
