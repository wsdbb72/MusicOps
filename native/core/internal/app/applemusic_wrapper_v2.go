package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/applemusicwrapper"
	"github.com/wsdbb72/MusicOps/native/core/internal/gamdl"
)

const (
	appleMusicWrapperProtocolBuiltin = "builtin"
	appleMusicWrapperProtocolV2      = "v2"
	appleMusicWrapperLoginTimeout    = 120 * time.Second
)

// errAppleMusicWrapperAlreadyAuthenticated marks wrapper-v2's
// already_authenticated response so the unified auth flow can export the
// existing session's credentials or reset it and continue with 2FA instead
// of aborting the Cookie refresh.
var errAppleMusicWrapperAlreadyAuthenticated = errors.New("wrapper 已处于登录状态")

// appleMusicWrapperV2LoginError returns a redacted error for login/challenge
// transport failures. It distinguishes client-side timeouts and common
// network failure classes without echoing URLs, headers, credentials or raw
// transport error text.
func appleMusicWrapperV2LoginError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("Apple Music 登录请求超时，请稍后重试")
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return errors.New("Apple Music 登录请求超时，请稍后重试")
	}
	if errors.Is(err, context.Canceled) {
		return errors.New("Apple Music 登录请求已取消，请重试")
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return errors.New("Apple Music wrapper 地址解析失败，请检查网络或 DNS 配置")
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		if opErr.Op == "dial" {
			return errors.New("无法连接 Apple Music wrapper 服务，请确认服务已启动")
		}
		return errors.New("Apple Music wrapper 连接中断，请稍后重试")
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("Apple Music wrapper 连接中断，请稍后重试")
	}
	return errors.New("Apple Music wrapper 网络异常，请稍后重试")
}

// appleMusicWrapperV2Request issues one bounded JSON request to the upstream
// wrapper-v2 HTTP API. Request and response bodies are never logged.
func appleMusicWrapperV2Request(ctx context.Context, base, method, path string, payload any, timeout time.Duration) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(raw)
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, method, strings.TrimRight(strings.TrimSpace(base), "/")+path, body)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps/applemusic-wrapper-login")
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := (&http.Client{Timeout: timeout}).Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, appleMusicWrapperMaxLogin))
	if readErr != nil {
		return response.StatusCode, nil, readErr
	}
	return response.StatusCode, raw, nil
}

// detectAppleMusicWrapperProtocol distinguishes the bundled lightweight
// wrapper (/healthz, /v1/login/*) from upstream wrapper-v2 (/health,
// /info, /session, /session/login, /session/challenge).
func detectAppleMusicWrapperProtocol(ctx context.Context, base string) (string, error) {
	if gamdl.CachedWrapperProtocol(base) == gamdl.WrapperProtocolV2 {
		healthStatus, healthBody, err := appleMusicWrapperV2Request(ctx, base, http.MethodGet, "/health", nil, 4*time.Second)
		if err != nil {
			return "", errors.New("Apple Music wrapper 请求失败")
		}
		if healthStatus == http.StatusOK {
			var health struct {
				Status string `json:"status"`
			}
			if err := json.Unmarshal(healthBody, &health); err == nil && health.Status == "ok" {
				return appleMusicWrapperProtocolV2, nil
			}
		}
		if healthStatus != http.StatusNotFound && healthStatus != http.StatusMethodNotAllowed && healthStatus != http.StatusBadRequest {
			return "", fmt.Errorf("Apple Music wrapper 响应异常（HTTP %d）", healthStatus)
		}
		gamdl.SetCachedWrapperProtocol(base, "")
	}
	status, _, err := appleMusicWrapperV2Request(ctx, base, http.MethodGet, "/healthz", nil, 4*time.Second)
	if err != nil {
		return "", errors.New("Apple Music wrapper 请求失败")
	}
	if status == http.StatusOK {
		gamdl.SetCachedWrapperProtocol(base, gamdl.WrapperProtocolBuiltin)
		return appleMusicWrapperProtocolBuiltin, nil
	}
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed && status != http.StatusBadRequest {
		return "", fmt.Errorf("Apple Music wrapper 响应异常（HTTP %d）", status)
	}
	healthStatus, healthBody, err := appleMusicWrapperV2Request(ctx, base, http.MethodGet, "/health", nil, 4*time.Second)
	if err != nil {
		return "", errors.New("Apple Music wrapper 请求失败")
	}
	if healthStatus != http.StatusOK {
		return "", fmt.Errorf("Apple Music wrapper 响应异常（HTTP %d）", healthStatus)
	}
	var health struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(healthBody, &health); err != nil || health.Status != "ok" {
		return "", errors.New("Apple Music wrapper 响应异常")
	}
	gamdl.SetCachedWrapperProtocol(base, gamdl.WrapperProtocolV2)
	return appleMusicWrapperProtocolV2, nil
}

func appleMusicWrapperV2ErrorCode(raw []byte) string {
	var document struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return ""
	}
	code := strings.TrimSpace(document.Error.Code)
	if code == "" || len(code) > 64 {
		return ""
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return ""
		}
	}
	return code
}

func appleMusicWrapperV2HTTPError(status int, raw []byte) error {
	code := appleMusicWrapperV2ErrorCode(raw)
	switch code {
	case "authentication_failed":
		return errors.New("Apple ID 认证失败，请检查账号密码或验证码")
	case "invalid_auth_code":
		return errors.New("验证码格式或内容无效")
	case "invalid_auth_continuation":
		return errors.New("验证码会话已失效，请重新开始登录")
	case "already_authenticated":
		return errAppleMusicWrapperAlreadyAuthenticated
	case "authentication_required", "session_expired":
		return errors.New("登录会话已过期，请重新开始登录")
	case "worker_busy":
		return errors.New("wrapper 正忙，请稍后重试")
	case "worker_io_error":
		return errors.New("wrapper worker I/O 异常（worker_io_error），请稍后重试")
	case "worker_unavailable", "worker_timeout":
		return errors.New("wrapper 服务暂时不可用，请稍后重试")
	case "invalid_params", "invalid_json", "invalid_request":
		return errors.New("登录请求参数无效")
	}
	if code != "" {
		return fmt.Errorf("wrapper 登录请求失败（%s）", code)
	}
	return fmt.Errorf("wrapper 返回 HTTP %d", status)
}

func callAppleMusicWrapperV2LoginStart(ctx context.Context, base, email, password string, _ bool) (appleMusicWrapperLoginReply, error) {
	// wrapper-v2 only accepts username/password; it does not expose a
	// prefer_sms switch or a phone selector. Never claim a specific 2FA
	// channel was triggered unless Apple actually confirms it.
	status, raw, err := appleMusicWrapperV2Request(ctx, base, http.MethodPost, "/session/login", map[string]any{
		"username": email,
		"password": password,
	}, appleMusicWrapperLoginTimeout)
	if err != nil {
		return appleMusicWrapperLoginReply{}, appleMusicWrapperV2LoginError(err)
	}
	switch status {
	case http.StatusOK:
		var session struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(raw, &session); err != nil || session.State != "authenticated" {
			return appleMusicWrapperLoginReply{}, errors.New("Apple Music 登录未完成，请重试")
		}
		ok := true
		return appleMusicWrapperLoginReply{
			State:   applemusicwrapper.LoginStateAuthenticated,
			Message: "Apple Music 登录成功",
			OK:      &ok,
		}, nil
	case http.StatusAccepted:
		var challenge struct {
			Status      string `json:"status"`
			Kind        string `json:"kind"`
			ChallengeID string `json:"challenge_id"`
		}
		if err := json.Unmarshal(raw, &challenge); err != nil ||
			challenge.Status != "challenge" ||
			challenge.Kind != "two_factor" ||
			strings.TrimSpace(challenge.ChallengeID) == "" {
			return appleMusicWrapperLoginReply{}, errors.New("wrapper 返回了不支持的认证方式")
		}
		return appleMusicWrapperLoginReply{
			SessionID: strings.TrimSpace(challenge.ChallengeID),
			State:     applemusicwrapper.LoginStateAwaitingCode,
			Message:   "Apple 已触发双重认证，请查看受信任设备弹窗或短信验证码，回复 6 位验证码",
		}, nil
	default:
		return appleMusicWrapperLoginReply{}, appleMusicWrapperV2HTTPError(status, raw)
	}
}

func callAppleMusicWrapperV2LoginVerify(ctx context.Context, base, challengeID, code string) (appleMusicWrapperLoginReply, error) {
	status, raw, err := appleMusicWrapperV2Request(ctx, base, http.MethodPost, "/session/challenge", map[string]any{
		"challenge_id": challengeID,
		"code":         code,
	}, appleMusicWrapperLoginTimeout)
	if err != nil {
		return appleMusicWrapperLoginReply{}, appleMusicWrapperV2LoginError(err)
	}
	if status != http.StatusOK {
		return appleMusicWrapperLoginReply{}, appleMusicWrapperV2HTTPError(status, raw)
	}
	var session struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(raw, &session); err != nil || session.State != "authenticated" {
		return appleMusicWrapperLoginReply{}, errors.New("Apple Music 登录未完成，请重试")
	}
	ok := true
	return appleMusicWrapperLoginReply{
		State:   applemusicwrapper.LoginStateAuthenticated,
		Message: "Apple Music 登录成功",
		OK:      &ok,
	}, nil
}

// callAppleMusicWrapperV2Close closes the current wrapper-v2 session so a
// fresh 2FA login can replace stale credentials while the unified flow keeps
// refreshing the web/media Cookie in the same operation.
func callAppleMusicWrapperV2Close(ctx context.Context, base string) error {
	status, raw, err := appleMusicWrapperV2Request(ctx, base, http.MethodPost, "/session/close", nil, 15*time.Second)
	if err != nil {
		return appleMusicWrapperV2LoginError(err)
	}
	if status < 200 || status >= 300 {
		return appleMusicWrapperV2HTTPError(status, raw)
	}
	return nil
}

func callAppleMusicWrapperV2Cancel(ctx context.Context, base, challengeID string) {
	challengeID = strings.TrimSpace(challengeID)
	if challengeID == "" {
		return
	}
	_, _, _ = appleMusicWrapperV2Request(ctx, base, http.MethodPost, "/session/challenge", map[string]any{
		"challenge_id": challengeID,
		"code":         "",
	}, 3*time.Second)
}
