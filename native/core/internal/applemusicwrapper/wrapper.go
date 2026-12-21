// Package applemusicwrapper implements the optional Apple Music decryption
// wrapper sidecar. It is deliberately small and auditable: the only public
// endpoints are a liveness probe, an account probe and a bounded decrypt
// proxy. Request headers, cookies, tokens and bodies are never logged.
package applemusicwrapper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultListen is loopback-only on the managed built-in port. Container
	// sidecar images override it with 0.0.0.0 inside the private container
	// network; compose never publishes it.
	DefaultListen = "127.0.0.1:18080"
	ServiceName   = "apple-music-wrapper"
	maxBodyBytes  = 32 << 20
	maxLoginBody  = 64 << 10
)

// Config is the wrapper runtime configuration. Secrets come from the
// environment and are never serialized or logged.
type Config struct {
	Listen       string
	AccountURL   string
	AccountToken string
	DecryptURL   string
	APKPath      string
	LoginPhones  []string
	LoginTTL     time.Duration
}

// ConfigFromEnv reads MUSICOPS_WRAPPER_* variables and validates every URL
// and the listen address before the server starts.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	cfg := Config{
		Listen:       strings.TrimSpace(getenv("MUSICOPS_WRAPPER_LISTEN")),
		AccountURL:   strings.TrimSpace(getenv("MUSICOPS_WRAPPER_ACCOUNT_URL")),
		AccountToken: strings.TrimSpace(getenv("MUSICOPS_WRAPPER_ACCOUNT_TOKEN")),
		DecryptURL:   strings.TrimSpace(getenv("MUSICOPS_WRAPPER_DECRYPT_URL")),
		APKPath:      strings.TrimSpace(getenv("MUSICOPS_WRAPPER_APK_PATH")),
		LoginTTL:     DefaultLoginTTL,
	}
	if raw := strings.TrimSpace(getenv("MUSICOPS_WRAPPER_LOGIN_PHONES")); raw != "" {
		for _, phone := range strings.Split(raw, ",") {
			if phone = strings.TrimSpace(phone); phone != "" {
				cfg.LoginPhones = append(cfg.LoginPhones, phone)
			}
		}
	}
	if raw := strings.TrimSpace(getenv("MUSICOPS_WRAPPER_LOGIN_TTL")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			cfg.LoginTTL = parsed
		}
	}
	if cfg.Listen == "" {
		cfg.Listen = DefaultListen
	}
	if err := ValidateListen(cfg.Listen); err != nil {
		return Config{}, err
	}
	if cfg.AccountURL != "" {
		if err := ValidateUpstreamURL(cfg.AccountURL); err != nil {
			return Config{}, fmt.Errorf("MUSICOPS_WRAPPER_ACCOUNT_URL: %w", err)
		}
	}
	if cfg.DecryptURL != "" {
		if err := ValidateUpstreamURL(cfg.DecryptURL); err != nil {
			return Config{}, fmt.Errorf("MUSICOPS_WRAPPER_DECRYPT_URL: %w", err)
		}
	}
	return cfg, nil
}

// ValidateListen accepts only loopback, private and container wildcard
// addresses. A public IP or public host name is rejected so a mistaken
// environment variable cannot expose the wrapper directly.
func ValidateListen(addr string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("监听地址无效: %w", err)
	}
	if port == "" {
		return errors.New("监听地址缺少端口")
	}
	if parsed, err := strconv.Atoi(port); err != nil || parsed < 1 || parsed > 65535 {
		return fmt.Errorf("监听端口无效: %q", port)
	}
	if host == "" {
		return errors.New("监听地址必须显式指定回环、私有地址或 0.0.0.0")
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() {
			return nil
		}
		return fmt.Errorf("拒绝绑定公网地址 %q", host)
	}
	return fmt.Errorf("拒绝绑定非回环/私有主机名 %q", host)
}

// ValidateUpstreamURL accepts only http(s) URLs without embedded
// credentials. Upstream account/decrypt endpoints are operator supplied.
func ValidateUpstreamURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("只允许 http/https 地址")
	}
	if parsed.Host == "" {
		return errors.New("地址缺少主机")
	}
	if parsed.User != nil {
		return errors.New("地址不能内嵌账号密码")
	}
	if parsed.Fragment != "" {
		return errors.New("地址不能带片段")
	}
	return nil
}

// Status is the secret-free wrapper health payload shared with the core.
type Status struct {
	OK                bool   `json:"ok"`
	Service           string `json:"service,omitempty"`
	Configured        bool   `json:"configured"`
	AccountConfigured bool   `json:"account_configured,omitempty"`
	DecryptConfigured bool   `json:"decrypt_configured,omitempty"`
	APKReady          bool   `json:"apk_ready"`
	LoggedIn          bool   `json:"logged_in,omitempty"`
	ALACReady         bool   `json:"alac_ready"`
	AccountMasked     string `json:"account_masked,omitempty"`
	Code              string `json:"code,omitempty"`
	Message           string `json:"message,omitempty"`
}

// Server is the wrapper HTTP service.
type Server struct {
	cfg    Config
	client *http.Client
	logger *log.Logger
	login  *LoginManager
}

// New builds a server. A nil client uses a bounded default timeout; a nil
// logger discards request logs.
func New(cfg Config, client *http.Client, logger *log.Logger) *Server {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	login := NewLoginManager(cfg.LoginTTL, cfg.LoginPhones)
	return &Server{cfg: cfg, client: client, logger: logger, login: login}
}

// Handler returns the complete wrapper HTTP surface.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.health)
	mux.HandleFunc("/v1/account", s.account)
	mux.HandleFunc("/v1/decrypt", s.decrypt)
	mux.HandleFunc("/v1/login/start", s.loginStart)
	mux.HandleFunc("/v1/login/select-phone", s.loginSelectPhone)
	mux.HandleFunc("/v1/login/verify", s.loginVerify)
	mux.HandleFunc("/v1/login/cancel", s.loginCancel)
	mux.HandleFunc("/v1/login/status", s.loginStatus)
	return s.logRequests(mux)
}

func (s *Server) apkFilePresent() bool {
	path := strings.TrimSpace(s.cfg.APKPath)
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func (s *Server) apkReady() bool {
	path := strings.TrimSpace(s.cfg.APKPath)
	if path == "" {
		return false
	}
	assets := WrapperV2AssetsDir()
	if !WrapperV2RuntimeReady(assets) {
		// The lightweight wrapper has no Apple runtime; a stored APK alone is
		// not enough to decrypt or authenticate, so never claim it is ready.
		return false
	}
	return WrapperV2Ready(path, WrapperV2RootFSDir(path), assets)
}

func (s *Server) loggedIn() bool {
	if s.login != nil && s.login.LoggedIn() {
		return true
	}
	return false
}

func (s *Server) accountMasked() string {
	if s.login != nil {
		if masked := s.login.AccountMasked(); masked != "" {
			return masked
		}
	}
	return ""
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	apkReady := s.apkReady()
	configured := s.cfg.AccountURL != "" || s.cfg.DecryptURL != "" || strings.TrimSpace(s.cfg.APKPath) != ""
	loggedIn := s.loggedIn()
	alacReady := apkReady && (s.cfg.AccountURL != "" || loggedIn)
	code := "APPLEMUSIC_WRAPPER_RUNTIME_NOT_CONFIGURED"
	message := "未配置真实 Apple 登录组件；仅真实 wrapper-v2 可连接 Apple"
	if !apkReady {
		code = "APPLEMUSIC_WRAPPER_APK_MISSING"
		message = MissingAPKMessage
		if s.apkFilePresent() {
			code = "APPLEMUSIC_WRAPPER_RUNTIME_NOT_CONFIGURED"
			message = "Apple Music APK 已保存，但未通过 build 1109 x86_64 校验暂存或真实 wrapper-v2 运行时未就绪"
		}
	}
	writeJSON(w, http.StatusOK, Status{
		OK:                true,
		Service:           ServiceName,
		Configured:        configured,
		AccountConfigured: s.cfg.AccountURL != "",
		DecryptConfigured: s.cfg.DecryptURL != "",
		APKReady:          apkReady,
		LoggedIn:          loggedIn,
		ALACReady:         alacReady,
		AccountMasked:     s.accountMasked(),
		Code:              code,
		Message:           message,
	})
}

func (s *Server) account(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, Status{OK: false, Code: "METHOD_NOT_ALLOWED"})
		return
	}
	if s.cfg.AccountURL == "" {
		writeJSON(w, http.StatusOK, Status{
			OK: true, Service: ServiceName, Configured: s.cfg.DecryptURL != "",
			Code: "WRAPPER_ACCOUNT_NOT_CONFIGURED", Message: "未配置 MUSICOPS_WRAPPER_ACCOUNT_URL",
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.AccountURL, nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, Status{OK: false, Configured: true, AccountConfigured: true, Code: "WRAPPER_ACCOUNT_INVALID_URL"})
		return
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps-AppleMusicWrapper/1")
	if s.cfg.AccountToken != "" {
		request.Header.Set("Authorization", "Bearer "+s.cfg.AccountToken)
	}
	response, err := s.client.Do(request)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, Status{OK: false, Configured: true, AccountConfigured: true, Code: "WRAPPER_ACCOUNT_UNAVAILABLE", Message: "账号探活请求失败"})
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	status := Status{Service: ServiceName, Configured: true, AccountConfigured: true, APKReady: s.apkReady(), AccountMasked: s.accountMasked()}
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300:
		status.OK = true
		status.LoggedIn = true
		status.ALACReady = status.APKReady
		status.Code = "WRAPPER_ACCOUNT_VALID"
		if status.ALACReady {
			status.Message = "wrapper 账号有效，ALAC/Hi-Res 解密就绪"
		} else {
			status.Message = "wrapper 账号有效，但缺少 Apple Music APK；ALAC 解密未就绪"
		}
		writeJSON(w, http.StatusOK, status)
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		status.Code = "APPLEMUSIC_WRAPPER_AUTH_FAILED"
		status.Message = fmt.Sprintf("wrapper 账号认证失败（HTTP %d）", response.StatusCode)
		writeJSON(w, http.StatusOK, status)
	case response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500:
		status.Code = "WRAPPER_ACCOUNT_UNAVAILABLE"
		status.Message = fmt.Sprintf("wrapper 账号接口暂时不可用（HTTP %d）", response.StatusCode)
		writeJSON(w, http.StatusBadGateway, status)
	default:
		status.Code = "WRAPPER_ACCOUNT_UNEXPECTED"
		status.Message = fmt.Sprintf("wrapper 账号接口返回 HTTP %d", response.StatusCode)
		writeJSON(w, http.StatusBadGateway, status)
	}
}

func (s *Server) decrypt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, Status{OK: false, Code: "METHOD_NOT_ALLOWED"})
		return
	}
	if s.cfg.DecryptURL == "" {
		writeJSON(w, http.StatusServiceUnavailable, Status{OK: false, Configured: s.cfg.AccountURL != "", Code: "WRAPPER_DECRYPT_NOT_CONFIGURED", Message: "未配置 MUSICOPS_WRAPPER_DECRYPT_URL"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil || len(body) > maxBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, Status{OK: false, Code: "WRAPPER_BODY_TOO_LARGE"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.DecryptURL, strings.NewReader(string(body)))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, Status{OK: false, Code: "WRAPPER_DECRYPT_INVALID_URL"})
		return
	}
	request.Header.Set("Content-Type", firstNonEmpty(r.Header.Get("Content-Type"), "application/octet-stream"))
	request.Header.Set("User-Agent", "MusicOps-AppleMusicWrapper/1")
	if s.cfg.AccountToken != "" {
		request.Header.Set("Authorization", "Bearer "+s.cfg.AccountToken)
	}
	response, err := s.client.Do(request)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, Status{OK: false, Code: "WRAPPER_DECRYPT_UNAVAILABLE", Message: "解密上游请求失败"})
		return
	}
	defer response.Body.Close()
	if contentType := response.Header.Get("Content-Type"); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(response.Body, maxBodyBytes))
}

func (s *Server) loginStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, Status{OK: false, Code: "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Email     string `json:"email"`
		Password  string `json:"password"`
		PreferSMS bool   `json:"prefer_sms"`
	}
	if err := decodeLoginBody(w, r, &body); err != nil {
		s.writeLoginError(w, err)
		return
	}
	if err := s.loginUnavailable(); err != nil {
		s.writeLoginError(w, err)
		return
	}
	session, err := s.login.Start(body.Email, body.Password, body.PreferSMS)
	if err != nil {
		s.writeLoginError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) loginSelectPhone(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, Status{OK: false, Code: "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
		PhoneID   string `json:"phone_id"`
	}
	if err := decodeLoginBody(w, r, &body); err != nil {
		s.writeLoginError(w, err)
		return
	}
	if err := s.loginUnavailable(); err != nil {
		s.writeLoginError(w, err)
		return
	}
	session, err := s.login.SelectPhone(body.SessionID, body.PhoneID)
	if err != nil {
		s.writeLoginError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) loginVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, Status{OK: false, Code: "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
		Code      string `json:"code"`
	}
	if err := decodeLoginBody(w, r, &body); err != nil {
		s.writeLoginError(w, err)
		return
	}
	if err := s.loginUnavailable(); err != nil {
		s.writeLoginError(w, err)
		return
	}
	session, err := s.login.Verify(body.SessionID, body.Code)
	if err != nil {
		s.writeLoginError(w, err)
		return
	}
	status := Status{
		OK:         true,
		Service:    ServiceName,
		Configured: s.cfg.AccountURL != "" || s.cfg.DecryptURL != "" || strings.TrimSpace(s.cfg.APKPath) != "",
		APKReady:   s.apkReady(),
		LoggedIn:   true,
		ALACReady:  s.apkReady(),
		Code:       "WRAPPER_ACCOUNT_VALID",
		Message:    session.Message,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":    session.SessionID,
		"state":         session.State,
		"message":       session.Message,
		"phone_options": session.PhoneOptions,
		"expires_at":    session.ExpiresAt,
		"healthy":       true,
		"alac_ready":    status.ALACReady,
		"logged_in":     true,
		"apk_ready":     status.APKReady,
	})
}

func (s *Server) loginCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, Status{OK: false, Code: "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	if err := decodeLoginBody(w, r, &body); err != nil {
		s.writeLoginError(w, err)
		return
	}
	_ = s.login.Cancel(body.SessionID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) loginStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, Status{OK: false, Code: "METHOD_NOT_ALLOWED"})
		return
	}
	status := s.login.Status(r.URL.Query().Get("session_id"))
	if err := s.loginUnavailable(); err != nil {
		status.Message = err.Error()
	}
	writeJSON(w, http.StatusOK, status)
}

// loginUnavailable refuses a local (stub) login when the real wrapper-v2
// runtime or uploaded APK is not ready, with an accurate missing-APK hint.
func (s *Server) loginUnavailable() error {
	if s.apkReady() {
		return nil
	}
	message := LoginNotConfiguredMessage
	if !s.apkFilePresent() {
		message = MissingAPKMessage
	} else {
		message = "Apple Music APK 已保存，但未通过 build 1109 x86_64 校验暂存或真实 wrapper-v2 运行时未就绪，请重新上传匹配的 APK"
	}
	return &LoginError{Code: LoginStatusNotConfigured, Message: message, Status: 503}
}

func decodeLoginBody(w http.ResponseWriter, r *http.Request, target any) error {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxLoginBody+1))
	if err != nil {
		return &LoginError{Code: LoginStatusInvalidRequest, Message: "请求读取失败", Status: 400}
	}
	if len(body) > maxLoginBody {
		return &LoginError{Code: LoginStatusInvalidRequest, Message: "请求体过大", Status: 413}
	}
	if err := json.Unmarshal(body, target); err != nil {
		return &LoginError{Code: LoginStatusInvalidRequest, Message: "请求 JSON 无效", Status: 400}
	}
	return nil
}

func (s *Server) writeLoginError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	code := LoginStatusInvalidRequest
	message := "请求无效"
	var loginErr *LoginError
	if errors.As(err, &loginErr) {
		if loginErr.Status > 0 {
			status = loginErr.Status
		}
		if loginErr.Code != "" {
			code = loginErr.Code
		}
		if loginErr.Message != "" {
			message = loginErr.Message
		}
	} else if err != nil {
		message = "登录请求失败"
	}
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "message": message, "error": message})
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		path := r.URL.Path
		s.logger.Printf("%s %s %d %s", r.Method, path, recorder.status, time.Since(started).Round(time.Millisecond))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// Healthcheck probes the local /healthz endpoint. It is used by the
// container HEALTHCHECK and never touches the account upstream.
func Healthcheck(ctx context.Context, cfg Config) error {
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		return err
	}
	response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz HTTP %d", response.StatusCode)
	}
	var status Status
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&status); err != nil {
		return err
	}
	if !status.OK {
		return errors.New("healthz reported not ok")
	}
	return nil
}

// Serve runs the HTTP server until ctx is cancelled. It always binds the
// validated address and never relies on a caller-supplied handler.
func (s *Server) Serve(ctx context.Context) error {
	listener, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return err
	}
	return s.serveListener(ctx, listener)
}

func (s *Server) serveListener(ctx context.Context, listener net.Listener) error {
	server := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = server.Shutdown(shutdownCtx)
			cancel()
		case <-done:
		}
	}()
	err := server.Serve(listener)
	close(done)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
