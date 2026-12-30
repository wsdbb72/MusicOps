package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/applemusicwrapper"
	"github.com/wsdbb72/MusicOps/native/core/internal/gamdl"
)

const (
	appleMusicLoginDefaultTTL = 10 * time.Minute
	appleMusicWrapperMaxAPK   = 256 << 20
	appleMusicWrapperMaxLogin = 64 << 10
)

// appleMusicLoginSession is an in-memory login attempt. Password bytes are
// zeroed on cancel, expiry or completion and are never persisted or logged.
type appleMusicLoginSession struct {
	ID               string
	WrapperSessionID string
	Email            string
	Password         []byte
	PreferSMS        bool
	State            string
	PhoneOptions     []applemusicwrapper.PhoneOption
	ExpiresAt        time.Time
	Error            string
	Message          string
}

func (s *appleMusicLoginSession) clearSecrets() {
	if s == nil {
		return
	}
	for i := range s.Password {
		s.Password[i] = 0
	}
	s.Password = nil
}

type appleMusicLoginSessionView struct {
	SessionID    string                          `json:"session_id"`
	State        string                          `json:"state"`
	PhoneOptions []applemusicwrapper.PhoneOption `json:"phone_options"`
	ExpiresAt    string                          `json:"expires_at"`
	Error        string                          `json:"error"`
	Message      string                          `json:"message,omitempty"`
}

type appleMusicWrapperStatusPayload struct {
	Configured                 bool                          `json:"configured"`
	Healthy                    bool                          `json:"healthy"`
	ALACReady                  bool                          `json:"alac_ready"`
	LoggedIn                   bool                          `json:"logged_in"`
	APKReady                   bool                          `json:"apk_ready"`
	AccountMasked              string                        `json:"account_masked"`
	SavedCredentialsConfigured bool                          `json:"saved_credentials_configured"`
	SavedAccountMasked         string                        `json:"saved_account_masked"`
	LoginSession               appleMusicLoginSessionView    `json:"login_session"`
	CookieStatus               appleMusicCookieStatusPayload `json:"cookie_status"`
}

type appleMusicCookieStatusPayload struct {
	Valid              bool   `json:"valid"`
	Storefront         string `json:"storefront"`
	SubscriptionActive bool   `json:"subscription_active"`
	Error              string `json:"error"`
}

type appleMusicWrapperLoginReply struct {
	SessionID    string                          `json:"session_id"`
	State        string                          `json:"state"`
	PhoneOptions []applemusicwrapper.PhoneOption `json:"phone_options"`
	ExpiresAt    string                          `json:"expires_at"`
	Error        string                          `json:"error"`
	Message      string                          `json:"message"`
	Code         string                          `json:"code"`
	OK           *bool                           `json:"ok"`
	Healthy      *bool                           `json:"healthy"`
	ALACReady    *bool                           `json:"alac_ready"`
}

// appleMusicLoginPrerequisiteMessage distinguishes a missing user-uploaded
// Apple Music APK from an unpackaged wrapper-v2 runtime.
func (a *App) appleMusicLoginPrerequisiteMessage() string {
	if a.appleMusicWrapperExternalURL() == "" && !a.appleMusicWrapperAPKReady() {
		return applemusicwrapper.MissingAPKMessage
	}
	return applemusicwrapper.LoginNotConfiguredMessage
}

func (a *App) appleMusicLoginTTL() time.Duration {
	if a != nil && a.appleMusicLoginTTLOverride > 0 {
		return a.appleMusicLoginTTLOverride
	}
	if raw := strings.TrimSpace(os.Getenv("MUSICOPS_WRAPPER_LOGIN_TTL")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	return appleMusicLoginDefaultTTL
}

func (a *App) sweepAppleMusicLoginSessions(now time.Time) {
	if a == nil {
		return
	}
	a.appleMusicLoginMu.Lock()
	defer a.appleMusicLoginMu.Unlock()
	for id, session := range a.appleMusicLoginSessions {
		if session == nil || !session.ExpiresAt.After(now) {
			if session != nil {
				session.clearSecrets()
			}
			delete(a.appleMusicLoginSessions, id)
			if a.appleMusicLoginLatest == id {
				a.appleMusicLoginLatest = ""
			}
		}
	}
}

func (a *App) appleMusicLoginStatusView(now time.Time) appleMusicLoginSessionView {
	idle := appleMusicLoginSessionView{
		SessionID:    "",
		State:        applemusicwrapper.LoginStateIdle,
		PhoneOptions: []applemusicwrapper.PhoneOption{},
		ExpiresAt:    "",
		Error:        "",
	}
	if a == nil {
		return idle
	}
	a.appleMusicLoginMu.Lock()
	defer a.appleMusicLoginMu.Unlock()
	for id, session := range a.appleMusicLoginSessions {
		if session == nil || !session.ExpiresAt.After(now) {
			if session != nil {
				session.clearSecrets()
			}
			delete(a.appleMusicLoginSessions, id)
			if a.appleMusicLoginLatest == id {
				a.appleMusicLoginLatest = ""
			}
		}
	}
	session := a.appleMusicLoginSessions[a.appleMusicLoginLatest]
	if session == nil {
		return idle
	}
	options := make([]applemusicwrapper.PhoneOption, len(session.PhoneOptions))
	copy(options, session.PhoneOptions)
	return appleMusicLoginSessionView{
		SessionID:    session.ID,
		State:        session.State,
		PhoneOptions: options,
		ExpiresAt:    session.ExpiresAt.Format(time.RFC3339),
		Error:        session.Error,
		Message:      session.Message,
	}
}

func newAppleMusicLoginSessionID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return "sess_" + hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("sess_%d", time.Now().UnixNano())
}

func sanitizeAppleMusicMessage(message string, secrets ...string) string {
	message = strings.TrimSpace(message)
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		message = strings.ReplaceAll(message, secret, "***")
	}
	if len(message) > 300 {
		message = message[:300] + "…"
	}
	return message
}

func normalizeAppleMusicLoginState(state string) (string, bool) {
	switch state {
	case applemusicwrapper.LoginStateIdle,
		applemusicwrapper.LoginStateStarting,
		applemusicwrapper.LoginStateAwaitingPhoneSelection,
		applemusicwrapper.LoginStateAwaitingSMSCode,
		applemusicwrapper.LoginStateAwaitingCode,
		applemusicwrapper.LoginStateAwaitingTwoFactor,
		applemusicwrapper.LoginStateAuthenticated,
		applemusicwrapper.LoginStateFailed:
		return state, true
	default:
		return "", false
	}
}

func normalizeAppleMusicPhoneOptions(options []applemusicwrapper.PhoneOption) []applemusicwrapper.PhoneOption {
	out := make([]applemusicwrapper.PhoneOption, 0, len(options))
	for index, option := range options {
		if index >= 16 {
			break
		}
		id := strings.TrimSpace(option.ID)
		if id == "" {
			id = fmt.Sprintf("%d", index+1)
		}
		masked := applemusicwrapper.MaskPhoneNumber(option.MaskedNumber)
		out = append(out, applemusicwrapper.PhoneOption{ID: id, MaskedNumber: masked})
	}
	return out
}

// appleMusicWrapperLoginWorkerFailure reports transient worker I/O/busy
// failures that a fresh built-in wrapper process can clear safely.
func appleMusicWrapperLoginWorkerFailure(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, marker := range []string{"worker_io_error", "worker_busy", "worker_timeout", "worker_unavailable", "wrapper 正忙", "服务暂时不可用"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func (a *App) callAppleMusicWrapperLogin(ctx context.Context, path string, payload any, secrets ...string) (appleMusicWrapperLoginReply, error) {
	base := strings.TrimRight(strings.TrimSpace(a.appleMusicWrapperURL()), "/")
	if base == "" {
		return appleMusicWrapperLoginReply{}, errors.New(a.appleMusicLoginPrerequisiteMessage())
	}
	if err := gamdl.ValidateWrapperURL(base); err != nil {
		return appleMusicWrapperLoginReply{}, errors.New("Apple Music wrapper 地址无效")
	}
	protocol, protocolErr := detectAppleMusicWrapperProtocol(ctx, base)
	if protocolErr != nil {
		// An unreachable or unstarted wrapper must never fall through to a
		// simulated login; report the honest prerequisite reason.
		if a.appleMusicWrapperExternalURL() == "" && !a.appleMusicWrapperAPKReady() {
			return appleMusicWrapperLoginReply{}, errors.New(applemusicwrapper.MissingAPKMessage)
		}
		return appleMusicWrapperLoginReply{}, errors.New(applemusicwrapper.LoginNotConfiguredMessage + "（" + sanitizeAppleMusicMessage(protocolErr.Error(), secrets...) + "）")
	}
	if protocol == appleMusicWrapperProtocolV2 {
		rawPayload, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			return appleMusicWrapperLoginReply{}, errors.New("登录请求构造失败")
		}
		switch path {
		case "/v1/login/start":
			var body struct {
				Email     string `json:"email"`
				Password  string `json:"password"`
				PreferSMS bool   `json:"prefer_sms"`
			}
			if err := json.Unmarshal(rawPayload, &body); err != nil {
				return appleMusicWrapperLoginReply{}, errors.New("登录请求构造失败")
			}
			reply, err := callAppleMusicWrapperV2LoginStart(ctx, base, body.Email, body.Password, body.PreferSMS)
			if err != nil && appleMusicWrapperLoginWorkerFailure(err) && ctx.Err() == nil && a.appleMusicWrapperExternalURL() == "" {
				// A crashed or IO-stuck wrapper worker leaves every later login
				// request answering worker_busy/worker_io_error. Recycle the
				// embedded wrapper once and retry this login before surfacing the
				// failure so users do not remain locked out until a restart.
				if resetErr := a.restartAppleMusicWrapper(); resetErr == nil {
					if refreshed := strings.TrimRight(strings.TrimSpace(a.appleMusicWrapperURL()), "/"); refreshed != "" {
						base = refreshed
						reply, err = callAppleMusicWrapperV2LoginStart(ctx, base, body.Email, body.Password, body.PreferSMS)
					}
				}
			}
			if err != nil {
				if errors.Is(err, errAppleMusicWrapperAlreadyAuthenticated) {
					return reply, errAppleMusicWrapperAlreadyAuthenticated
				}
				return reply, errors.New(sanitizeAppleMusicMessage(err.Error(), secrets...))
			}
			return reply, nil
		case "/v1/login/verify":
			var body struct {
				SessionID string `json:"session_id"`
				Code      string `json:"code"`
			}
			if err := json.Unmarshal(rawPayload, &body); err != nil {
				return appleMusicWrapperLoginReply{}, errors.New("登录请求构造失败")
			}
			reply, err := callAppleMusicWrapperV2LoginVerify(ctx, base, body.SessionID, body.Code)
			if err != nil {
				return reply, errors.New(sanitizeAppleMusicMessage(err.Error(), secrets...))
			}
			return reply, nil
		case "/v1/login/select-phone":
			return appleMusicWrapperLoginReply{}, errors.New("当前 Apple Music wrapper 不支持选择手机号，请直接提交验证码")
		case "/v1/login/cancel":
			var body struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(rawPayload, &body)
			callAppleMusicWrapperV2Cancel(ctx, base, body.SessionID)
			return appleMusicWrapperLoginReply{}, nil
		default:
			return appleMusicWrapperLoginReply{}, errors.New("当前 Apple Music wrapper 不支持该登录操作")
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return appleMusicWrapperLoginReply{}, errors.New("登录请求构造失败")
	}
	requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return appleMusicWrapperLoginReply{}, errors.New("登录请求构造失败")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "MusicOps/applemusic-wrapper-login")
	response, err := (&http.Client{Timeout: 15 * time.Second}).Do(request)
	if err != nil {
		return appleMusicWrapperLoginReply{}, errors.New("Apple Music wrapper 请求失败")
	}
	defer response.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, appleMusicWrapperMaxLogin))
	if readErr != nil {
		return appleMusicWrapperLoginReply{}, errors.New("Apple Music wrapper 响应读取失败")
	}
	var reply appleMusicWrapperLoginReply
	_ = json.Unmarshal(raw, &reply)
	message := reply.Message
	if message == "" {
		message = reply.Error
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if message == "" {
			message = fmt.Sprintf("wrapper 返回 HTTP %d", response.StatusCode)
		}
		return reply, errors.New(sanitizeAppleMusicMessage(message, secrets...))
	}
	if reply.OK != nil && !*reply.OK {
		if message == "" {
			message = "wrapper 登录请求失败"
		}
		return reply, errors.New(sanitizeAppleMusicMessage(message, secrets...))
	}
	reply.Message = sanitizeAppleMusicMessage(reply.Message, secrets...)
	reply.Error = sanitizeAppleMusicMessage(reply.Error, secrets...)
	return reply, nil
}

// resetAppleMusicWrapperSession closes an already-authenticated wrapper-v2
// session so the unified /am_auth flow can perform one fresh 2FA login and
// refresh both wrapper/ALAC and the exported web/media Cookie together.
func (a *App) resetAppleMusicWrapperSession(ctx context.Context) error {
	base := strings.TrimRight(strings.TrimSpace(a.appleMusicWrapperURL()), "/")
	if base == "" {
		return errors.New("Apple Music wrapper 未配置")
	}
	if err := gamdl.ValidateWrapperURL(base); err != nil {
		return errors.New("Apple Music wrapper 地址无效")
	}
	protocol, err := detectAppleMusicWrapperProtocol(ctx, base)
	if err != nil {
		return errors.New("Apple Music wrapper 请求失败")
	}
	if protocol != appleMusicWrapperProtocolV2 {
		return errors.New("当前 Apple Music wrapper 不支持重置登录会话")
	}
	return callAppleMusicWrapperV2Close(ctx, base)
}

func (a *App) appleMusicWrapperStatusAPI(w http.ResponseWriter, r *http.Request) {
	wrapper := a.observeAppleMusicWrapper(r.Context())
	apkReady := wrapper.APKReady
	alacReady := wrapper.ALACReady
	if a.appleMusicWrapperExternalURL() == "" && !apkReady {
		alacReady = false
	}
	accountMasked := wrapper.AccountMasked
	if accountMasked == "" {
		accountMasked = a.appleMusicAccountMasked()
	}
	cookieStatus := a.appleMusicCookieStatusForStatus()
	savedConfigured, savedMasked := a.appleMusicWrapperCredentialsStatus()
	payload := appleMusicWrapperStatusPayload{
		Configured:                 wrapper.Configured || a.appleMusicWrapperConfigured(),
		Healthy:                    wrapper.Healthy,
		ALACReady:                  alacReady,
		LoggedIn:                   wrapper.LoggedIn,
		APKReady:                   apkReady,
		AccountMasked:              accountMasked,
		SavedCredentialsConfigured: savedConfigured,
		SavedAccountMasked:         savedMasked,
		LoginSession:               a.appleMusicLoginStatusView(a.currentNow()),
		CookieStatus:               cookieStatus,
	}
	unified := a.appleMusicUnifiedStatus(r.Context())
	payload.LoggedIn = unified.WrapperLoggedIn
	payload.ALACReady = unified.ALACReady
	payload.Healthy = unified.Healthy
	payload.SavedCredentialsConfigured = unified.SavedCredentialsConfigured
	payload.CookieStatus.Valid = unified.CookieValid
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                           true,
		"configured":                   payload.Configured,
		"healthy":                      payload.Healthy,
		"alac_ready":                   payload.ALACReady,
		"wrapper_logged_in":            payload.LoggedIn,
		"logged_in":                    payload.LoggedIn,
		"cookie_valid":                 unified.CookieValid,
		"saved_credentials_configured": payload.SavedCredentialsConfigured,
		"apk_ready":                    payload.APKReady,
		"account_masked":               payload.AccountMasked,
		"saved_account_masked":         payload.SavedAccountMasked,
		"login_session":                payload.LoginSession,
		"cookie_status":                payload.CookieStatus,
	})
}

func (a *App) appleMusicWrapperLoginStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email           string `json:"email"`
		Password        string `json:"password"`
		PreferSMS       bool   `json:"prefer_sms"`
		UseSaved        bool   `json:"use_saved"`
		SaveCredentials *bool  `json:"save_credentials"`
	}
	if err := decodeLimit(r, &body, appleMusicWrapperMaxLogin); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	email := strings.TrimSpace(body.Email)
	password := body.Password
	if body.UseSaved || (email == "" && password == "") {
		creds, found, err := a.loadAppleMusicWrapperCredentials()
		if err == nil && found {
			email = creds.Email
			password = creds.Password
		} else if email == "" && password == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":      false,
				"code":    "SAVED_CREDENTIALS_MISSING",
				"error":   appleMusicSavedCredentialsMissingMessage,
				"message": appleMusicSavedCredentialsMissingMessage,
			})
			return
		}
	}
	if !validAppleMusicWrapperAccount(email) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "邮箱格式无效"})
		return
	}
	if !validAppleMusicWrapperPassword(password) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "密码不能为空"})
		return
	}
	now := a.currentNow()
	a.sweepAppleMusicLoginSessions(now)
	ttl := a.appleMusicLoginTTL()
	session := &appleMusicLoginSession{
		Email:        email,
		Password:     []byte(password),
		PreferSMS:    body.PreferSMS,
		State:        applemusicwrapper.LoginStateStarting,
		ExpiresAt:    now.Add(ttl),
		PhoneOptions: []applemusicwrapper.PhoneOption{},
	}
	reply, callErr := a.callAppleMusicWrapperLogin(r.Context(), "/v1/login/start", map[string]any{
		"email": email, "password": password, "prefer_sms": body.PreferSMS,
	}, password)
	cookieSynced := false
	cookieValid := false
	cookieMessage := ""
	if callErr != nil && errors.Is(callErr, errAppleMusicWrapperAlreadyAuthenticated) {
		// wrapper-v2 已登录时不再直接报错中断：先复用现有会话导出 Cookie；
		// 若导出或校验失败，则关闭旧会话后用同一套凭据重新发起一次 2FA 登录。
		cookieSynced, cookieValid, cookieMessage = a.syncAppleMusicCookieFromWrapper(r.Context())
		if cookieSynced && cookieValid {
			callErr = nil
			reply = appleMusicWrapperLoginReply{
				State:   applemusicwrapper.LoginStateAuthenticated,
				Message: "wrapper 已处于登录状态，已导出并同步刷新 Cookie",
			}
		} else if resetErr := a.resetAppleMusicWrapperSession(r.Context()); resetErr != nil {
			callErr = errors.New("wrapper 已处于登录状态，重置旧会话失败，请稍后重试")
		} else {
			reply, callErr = a.callAppleMusicWrapperLogin(r.Context(), "/v1/login/start", map[string]any{
				"email": email, "password": password, "prefer_sms": body.PreferSMS,
			}, password)
		}
	}
	if callErr != nil {
		session.ID = newAppleMusicLoginSessionID()
		session.State = applemusicwrapper.LoginStateFailed
		session.Error = sanitizeAppleMusicMessage(callErr.Error(), password)
		session.Message = session.Error
		session.clearSecrets()
		if applemusicwrapper.IsLoginNotConfiguredMessage(session.Error) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"ok":            false,
				"session_id":    session.ID,
				"state":         session.State,
				"code":          applemusicwrapper.LoginStatusNotConfigured,
				"error":         session.Error,
				"message":       session.Message,
				"phone_options": []applemusicwrapper.PhoneOption{},
			})
			return
		}
	} else {
		session.ID = strings.TrimSpace(reply.SessionID)
		if session.ID == "" {
			session.ID = newAppleMusicLoginSessionID()
		}
		session.WrapperSessionID = strings.TrimSpace(reply.SessionID)
		if session.WrapperSessionID == "" {
			session.WrapperSessionID = session.ID
		}
		options := normalizeAppleMusicPhoneOptions(reply.PhoneOptions)
		session.PhoneOptions = options
		state, validState := normalizeAppleMusicLoginState(strings.TrimSpace(reply.State))
		if !validState || state == applemusicwrapper.LoginStateIdle {
			if len(options) > 0 {
				state = applemusicwrapper.LoginStateAwaitingPhoneSelection
			} else {
				state = applemusicwrapper.LoginStateAwaitingCode
			}
		}
		session.State = state
		session.Message = sanitizeAppleMusicMessage(reply.Message, password)
		session.Error = sanitizeAppleMusicMessage(reply.Error, password)
		if (reply.OK != nil && !*reply.OK) || session.Error != "" || state == applemusicwrapper.LoginStateFailed {
			session.State = applemusicwrapper.LoginStateFailed
			if session.Error == "" {
				session.Error = session.Message
			}
			if session.Error == "" {
				session.Error = "Apple Music 登录失败"
			}
			if session.Message == "" {
				session.Message = session.Error
			}
			session.clearSecrets()
		} else if state == applemusicwrapper.LoginStateAwaitingPhoneSelection && body.PreferSMS && len(options) == 1 {
			selected, selectErr := a.callAppleMusicWrapperLogin(r.Context(), "/v1/login/select-phone", map[string]any{
				"session_id": session.WrapperSessionID, "phone_id": options[0].ID,
			}, password)
			if selectErr != nil {
				session.State = applemusicwrapper.LoginStateFailed
				session.Error = sanitizeAppleMusicMessage(selectErr.Error(), password)
				session.Message = session.Error
				session.clearSecrets()
			} else {
				session.State = applemusicwrapper.LoginStateAwaitingSMSCode
				if message := sanitizeAppleMusicMessage(selected.Message, password); message != "" {
					session.Message = message
				} else {
					session.Message = "请回复验证码完成双重认证"
				}
			}
		}
		if session.Message == "" && session.State != applemusicwrapper.LoginStateFailed {
			session.Message = appleMusicLoginStateMessage(session.State)
		}
	}
	saveCredentials := body.SaveCredentials == nil || *body.SaveCredentials
	if saveCredentials && appleMusicLoginStateAccepted(session.State) {
		_ = a.saveAppleMusicWrapperCredentials(email, password)
	}
	if session.State == applemusicwrapper.LoginStateAuthenticated {
		session.clearSecrets()
		_ = a.recordAppleMusicAccountMasked(applemusicwrapper.MaskEmail(email))
		if !cookieSynced && !cookieValid {
			cookieSynced, cookieValid, cookieMessage = a.syncAppleMusicCookieFromWrapper(r.Context())
		}
		wrapperStatus := a.observeAppleMusicWrapper(r.Context())
		unified := a.appleMusicUnifiedStatus(r.Context())
		message := sanitizeAppleMusicMessage(session.Message, password)
		if message == "" {
			message = "Apple Music 登录成功"
		}
		if (!cookieSynced || !cookieValid) && strings.TrimSpace(cookieMessage) != "" {
			message += "；" + cookieMessage
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"session_id":                   session.ID,
			"state":                        session.State,
			"phone_options":                []applemusicwrapper.PhoneOption{},
			"message":                      sanitizeAppleMusicMessage(message, password),
			"healthy":                      unified.Healthy || wrapperStatus.Healthy,
			"alac_ready":                   unified.ALACReady || wrapperStatus.ALACReady,
			"wrapper_logged_in":            unified.WrapperLoggedIn,
			"cookie_valid":                 unified.CookieValid || cookieValid,
			"saved_credentials_configured": unified.SavedCredentialsConfigured,
			"cookie_synced":                cookieSynced,
		})
		return
	}
	a.appleMusicLoginMu.Lock()
	if a.appleMusicLoginSessions == nil {
		a.appleMusicLoginSessions = map[string]*appleMusicLoginSession{}
	}
	a.appleMusicLoginSessions[session.ID] = session
	a.appleMusicLoginLatest = session.ID
	a.appleMusicLoginMu.Unlock()
	_ = a.recordAppleMusicAccountMasked(applemusicwrapper.MaskEmail(email))
	options := make([]applemusicwrapper.PhoneOption, len(session.PhoneOptions))
	copy(options, session.PhoneOptions)
	savedConfigured, _ := a.appleMusicWrapperCredentialsStatus()
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":                   session.ID,
		"state":                        session.State,
		"phone_options":                options,
		"message":                      session.Message,
		"saved_credentials_configured": savedConfigured,
	})
}

func appleMusicLoginStateMessage(state string) string {
	switch state {
	case applemusicwrapper.LoginStateAwaitingPhoneSelection:
		return "请选择用于接收验证码的手机号"
	case applemusicwrapper.LoginStateAwaitingSMSCode:
		return "请提交短信验证码"
	case applemusicwrapper.LoginStateAwaitingCode, applemusicwrapper.LoginStateAwaitingTwoFactor:
		return "Apple 已触发双重认证，请查看受信任设备弹窗或短信验证码，回复 6 位验证码"
	case applemusicwrapper.LoginStateStarting:
		return "正在发起 Apple Music 登录"
	case applemusicwrapper.LoginStateFailed:
		return "Apple Music 登录失败"
	default:
		return ""
	}
}

func appleMusicLoginStateAccepted(state string) bool {
	switch state {
	case applemusicwrapper.LoginStateAwaitingCode,
		applemusicwrapper.LoginStateAwaitingPhoneSelection,
		applemusicwrapper.LoginStateAwaitingSMSCode,
		applemusicwrapper.LoginStateAwaitingTwoFactor,
		applemusicwrapper.LoginStateAuthenticated:
		return true
	default:
		return false
	}
}

func (a *App) appleMusicWrapperLoginSelectPhone(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"session_id"`
		PhoneID   string `json:"phone_id"`
	}
	if err := decodeLimit(r, &body, appleMusicWrapperMaxLogin); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	id := strings.TrimSpace(body.SessionID)
	phoneID := strings.TrimSpace(body.PhoneID)
	if id == "" || phoneID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	now := a.currentNow()
	a.appleMusicLoginMu.Lock()
	if session, ok := a.appleMusicLoginSessions[id]; ok && session != nil && !session.ExpiresAt.After(now) {
		session.clearSecrets()
		delete(a.appleMusicLoginSessions, id)
		if a.appleMusicLoginLatest == id {
			a.appleMusicLoginLatest = ""
		}
	}
	session := a.appleMusicLoginSessions[id]
	if session == nil {
		a.appleMusicLoginMu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "LOGIN_SESSION_NOT_FOUND", "error": "登录会话不存在或已过期"})
		return
	}
	if session.State != applemusicwrapper.LoginStateAwaitingPhoneSelection {
		state := session.State
		a.appleMusicLoginMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "LOGIN_SESSION_INVALID_STATE", "state": state, "error": "当前会话不在手机号选择阶段"})
		return
	}
	validPhone := false
	for _, option := range session.PhoneOptions {
		if option.ID == phoneID {
			validPhone = true
			break
		}
	}
	if !validPhone {
		a.appleMusicLoginMu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_PHONE", "error": "所选手机号不在可选项中"})
		return
	}
	wrapperSessionID := session.WrapperSessionID
	if wrapperSessionID == "" {
		wrapperSessionID = session.ID
	}
	a.appleMusicLoginMu.Unlock()

	reply, err := a.callAppleMusicWrapperLogin(r.Context(), "/v1/login/select-phone", map[string]any{
		"session_id": wrapperSessionID, "phone_id": phoneID,
	})
	if err != nil {
		a.appleMusicLoginMu.Lock()
		if current := a.appleMusicLoginSessions[id]; current == session {
			current.Error = sanitizeAppleMusicMessage(err.Error())
			current.Message = current.Error
		}
		a.appleMusicLoginMu.Unlock()
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "LOGIN_FAILED", "error": sanitizeAppleMusicMessage(err.Error())})
		return
	}
	a.appleMusicLoginMu.Lock()
	current := a.appleMusicLoginSessions[id]
	if current != session || current == nil {
		a.appleMusicLoginMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "LOGIN_SESSION_CANCELED", "error": "登录会话已取消"})
		return
	}
	current.State = applemusicwrapper.LoginStateAwaitingSMSCode
	current.Error = ""
	message := sanitizeAppleMusicMessage(reply.Message)
	if message == "" {
		message = "请回复短信验证码"
	}
	current.Message = message
	a.appleMusicLoginMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": id,
		"state":      applemusicwrapper.LoginStateAwaitingSMSCode,
		"message":    message,
	})
}

func validAppleMusicLoginCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (a *App) appleMusicWrapperLoginVerify(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"session_id"`
		Code      string `json:"code"`
	}
	if err := decodeLimit(r, &body, appleMusicWrapperMaxLogin); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	id := strings.TrimSpace(body.SessionID)
	code := strings.TrimSpace(body.Code)
	if id == "" || !validAppleMusicLoginCode(code) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_CODE", "error": "验证码格式无效"})
		return
	}
	now := a.currentNow()
	a.appleMusicLoginMu.Lock()
	if session, ok := a.appleMusicLoginSessions[id]; ok && session != nil && !session.ExpiresAt.After(now) {
		session.clearSecrets()
		delete(a.appleMusicLoginSessions, id)
		if a.appleMusicLoginLatest == id {
			a.appleMusicLoginLatest = ""
		}
	}
	session := a.appleMusicLoginSessions[id]
	if session == nil {
		a.appleMusicLoginMu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "LOGIN_SESSION_NOT_FOUND", "error": "登录会话不存在或已过期"})
		return
	}
	if session.State != applemusicwrapper.LoginStateAwaitingSMSCode &&
		session.State != applemusicwrapper.LoginStateAwaitingTwoFactor &&
		session.State != applemusicwrapper.LoginStateAwaitingCode &&
		session.State != applemusicwrapper.LoginStateStarting {
		state := session.State
		a.appleMusicLoginMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "LOGIN_SESSION_INVALID_STATE", "state": state, "error": "当前会话不在等待验证码阶段"})
		return
	}
	wrapperSessionID := session.WrapperSessionID
	if wrapperSessionID == "" {
		wrapperSessionID = session.ID
	}
	email := session.Email
	password := string(session.Password)
	a.appleMusicLoginMu.Unlock()

	reply, err := a.callAppleMusicWrapperLogin(r.Context(), "/v1/login/verify", map[string]any{
		"session_id": wrapperSessionID, "code": code,
	}, password, code)
	if err != nil {
		message := sanitizeAppleMusicMessage(err.Error(), password, code)
		a.appleMusicLoginMu.Lock()
		if current := a.appleMusicLoginSessions[id]; current == session {
			current.State = applemusicwrapper.LoginStateFailed
			current.Error = message
			current.Message = message
			current.clearSecrets()
		}
		a.appleMusicLoginMu.Unlock()
		status := http.StatusBadRequest
		codeName := "LOGIN_FAILED"
		if applemusicwrapper.IsLoginNotConfiguredMessage(message) {
			status = http.StatusServiceUnavailable
			codeName = applemusicwrapper.LoginStatusNotConfigured
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": codeName, "state": applemusicwrapper.LoginStateFailed, "error": message, "message": message})
		return
	}
	a.appleMusicLoginMu.Lock()
	current := a.appleMusicLoginSessions[id]
	if current != session || current == nil {
		a.appleMusicLoginMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "LOGIN_SESSION_CANCELED", "error": "登录会话已取消"})
		return
	}
	session.clearSecrets()
	delete(a.appleMusicLoginSessions, id)
	if a.appleMusicLoginLatest == id {
		a.appleMusicLoginLatest = ""
	}
	a.appleMusicLoginMu.Unlock()

	_ = a.recordAppleMusicAccountMasked(applemusicwrapper.MaskEmail(email))
	wrapperStatus := a.observeAppleMusicWrapper(r.Context())
	healthy := wrapperStatus.Healthy
	alacReady := wrapperStatus.ALACReady
	if !wrapperStatus.Configured {
		if reply.Healthy != nil {
			healthy = *reply.Healthy
		}
		if reply.ALACReady != nil {
			alacReady = *reply.ALACReady
		}
	}
	if a.appleMusicWrapperExternalURL() == "" && !a.appleMusicWrapperAPKReady() {
		alacReady = false
	}
	cookieSynced, cookieValid, cookieMessage := a.syncAppleMusicCookieFromWrapper(r.Context())
	unified := a.appleMusicUnifiedStatus(r.Context())
	message := sanitizeAppleMusicMessage(reply.Message, password, code)
	if message == "" {
		message = "Apple Music 登录成功"
	}
	if !cookieSynced || !cookieValid {
		if trimmed := strings.TrimSpace(cookieMessage); trimmed != "" {
			message = message + "；" + trimmed
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":                   id,
		"state":                        applemusicwrapper.LoginStateAuthenticated,
		"healthy":                      unified.Healthy || healthy,
		"alac_ready":                   unified.ALACReady || alacReady,
		"wrapper_logged_in":            unified.WrapperLoggedIn,
		"cookie_valid":                 unified.CookieValid || cookieValid,
		"saved_credentials_configured": unified.SavedCredentialsConfigured,
		"cookie_synced":                cookieSynced,
		"message":                      sanitizeAppleMusicMessage(message, password, code),
	})
}

func (a *App) appleMusicWrapperLoginCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"session_id"`
	}
	if err := decodeLimit(r, &body, appleMusicWrapperMaxLogin); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	id := strings.TrimSpace(body.SessionID)
	wrapperSessionID := id
	a.appleMusicLoginMu.Lock()
	if session, ok := a.appleMusicLoginSessions[id]; ok && session != nil {
		if strings.TrimSpace(session.WrapperSessionID) != "" {
			wrapperSessionID = session.WrapperSessionID
		}
		session.clearSecrets()
		delete(a.appleMusicLoginSessions, id)
	}
	if a.appleMusicLoginLatest == id {
		a.appleMusicLoginLatest = ""
	}
	a.appleMusicLoginMu.Unlock()
	if wrapperSessionID != "" {
		if base := a.appleMusicWrapperActiveBaseURL(); base != "" {
			cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = a.callAppleMusicWrapperLoginAt(cancelCtx, base, "/v1/login/cancel", map[string]any{"session_id": wrapperSessionID})
			cancel()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) callAppleMusicWrapperLoginAt(ctx context.Context, base, path string, payload any) (appleMusicWrapperLoginReply, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if protocol, err := detectAppleMusicWrapperProtocol(ctx, base); err == nil && protocol == appleMusicWrapperProtocolV2 {
		if path == "/v1/login/cancel" {
			rawPayload, _ := json.Marshal(payload)
			var body struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(rawPayload, &body)
			callAppleMusicWrapperV2Cancel(ctx, base, body.SessionID)
		}
		return appleMusicWrapperLoginReply{}, nil
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return appleMusicWrapperLoginReply{}, err
	}
	requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return appleMusicWrapperLoginReply{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		return appleMusicWrapperLoginReply{}, err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, appleMusicWrapperMaxLogin))
	return appleMusicWrapperLoginReply{}, nil
}

func (a *App) appleMusicWrapperUploadAPK(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > appleMusicWrapperMaxAPK+(1<<20) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "APK_TOO_LARGE", "error": "APK 文件超过体积上限"})
		return
	}
	apkPath := a.appleMusicWrapperAPKPath()
	if apkPath == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "DATA_DIR_UNAVAILABLE"})
		return
	}
	apkDir := filepath.Dir(apkPath)
	if err := os.MkdirAll(apkDir, 0o700); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "DATA_DIR_UNAVAILABLE"})
		return
	}
	if info, err := os.Lstat(apkDir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "DATA_DIR_UNAVAILABLE"})
		return
	}
	reader, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "需要 multipart 文件上传"})
		return
	}
	var tempPath string
	cleanup := func() {
		if tempPath != "" {
			_ = os.Remove(tempPath)
		}
	}
	defer cleanup()
	stored := false
	for {
		part, partErr := reader.NextPart()
		if errors.Is(partErr, io.EOF) {
			break
		}
		if partErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "上传内容无效"})
			return
		}
		filename := strings.TrimSpace(part.FileName())
		if filename == "" {
			_, _ = io.Copy(io.Discard, io.LimitReader(part, 1<<20))
			_ = part.Close()
			continue
		}
		base := filepath.Base(strings.ReplaceAll(filename, "\\", "/"))
		if !strings.HasSuffix(strings.ToLower(base), ".apk") {
			_ = part.Close()
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_APK", "error": "只允许上传 .apk 文件"})
			return
		}
		temp, createErr := os.CreateTemp(apkDir, ".apple-music-apk-*")
		if createErr != nil {
			_ = part.Close()
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "DATA_DIR_UNAVAILABLE"})
			return
		}
		tempPath = temp.Name()
		if chmodErr := temp.Chmod(0o600); chmodErr != nil {
			_ = temp.Close()
			_ = part.Close()
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "DATA_DIR_UNAVAILABLE"})
			return
		}
		written, copyErr := io.Copy(temp, io.LimitReader(part, appleMusicWrapperMaxAPK+1))
		closeErr := temp.Close()
		_ = part.Close()
		if copyErr != nil || closeErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_APK", "error": "APK 写入失败"})
			return
		}
		if written > appleMusicWrapperMaxAPK {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "APK_TOO_LARGE", "error": "APK 文件超过体积上限"})
			return
		}
		if written == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_APK", "error": "APK 文件为空"})
			return
		}
		assets := applemusicwrapper.WrapperV2AssetsDir()
		if applemusicwrapper.WrapperV2RuntimeReady(assets) {
			rootfs := applemusicwrapper.WrapperV2RootFSDir(apkPath)
			if stageErr := applemusicwrapper.StageWrapperV2RootFS(tempPath, rootfs, assets); stageErr != nil {
				_ = part.Close()
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"ok": false, "code": "INVALID_APK",
					"error":   "Apple Music APK 校验失败：" + sanitizeAppleMusicMessage(stageErr.Error()),
					"message": "Apple Music APK 校验失败：" + sanitizeAppleMusicMessage(stageErr.Error()),
				})
				return
			}
		}
		if renameErr := renameFileWithRetry(tempPath, apkPath); renameErr != nil {
			// Windows cannot rename over an existing file held briefly; replace
			// the old controlled APK and retry once.
			_ = os.Remove(apkPath)
			if retryErr := renameFileWithRetry(tempPath, apkPath); retryErr != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "APK_STORE_FAILED", "error": "APK 保存失败"})
				return
			}
		}
		tempPath = ""
		stored = true
		break
	}
	if !stored {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_APK", "error": "缺少 .apk 文件"})
		return
	}
	restartErr := a.restartAppleMusicWrapper()
	assets := applemusicwrapper.WrapperV2AssetsDir()
	ready := a.appleMusicWrapperExternalURL() != "" || applemusicwrapper.WrapperV2Ready(apkPath, applemusicwrapper.WrapperV2RootFSDir(apkPath), assets)
	message := "Apple Music APK 已校验并保存，已自动热切换真实 wrapper-v2 并就绪"
	if a.appleMusicWrapperExternalURL() != "" {
		message = "Apple Music APK 已保存（当前使用外部 wrapper）"
	} else if !applemusicwrapper.WrapperV2RuntimeReady(assets) {
		message = "Apple Music APK 已保存，但当前运行环境未打包真实 wrapper-v2，登录与解密尚未就绪"
	} else if restartErr != nil {
		message = "Apple Music APK 已保存并校验；内置 wrapper 热切换未完成：" + sanitizeAppleMusicMessage(restartErr.Error())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"apk_ready": ready,
		"healthy":   restartErr == nil,
		"restarted": restartErr == nil && a.appleMusicWrapperExternalURL() == "",
		"message":   message,
	})
}
