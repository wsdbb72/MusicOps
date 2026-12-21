package applemusicwrapper

import (
	"errors"
	"strings"
	"sync"
	"time"
)

// Login session states shared with the MusicOps admin API and the companion
// Telegram bot. A session only ever lives in memory.
const (
	LoginStateIdle                   = "idle"
	LoginStateStarting               = "starting"
	LoginStateAwaitingPhoneSelection = "awaiting_phone_selection"
	LoginStateAwaitingSMSCode        = "awaiting_sms_code"
	LoginStateAwaitingCode           = "awaiting_code"
	LoginStateAwaitingTwoFactor      = "awaiting_two_factor"
	LoginStateAuthenticated          = "authenticated"
	LoginStateFailed                 = "failed"
	DefaultLoginTTL                  = 10 * time.Minute
	LoginCodeTTL                     = DefaultLoginTTL
	LoginStatusNotConfigured         = "APPLEMUSIC_WRAPPER_LOGIN_NOT_CONFIGURED"
	LoginStatusSessionNotFound       = "APPLEMUSIC_WRAPPER_LOGIN_SESSION_NOT_FOUND"
	LoginStatusSessionExpired        = "APPLEMUSIC_WRAPPER_LOGIN_SESSION_EXPIRED"
	LoginStatusInvalidState          = "APPLEMUSIC_WRAPPER_LOGIN_INVALID_STATE"
	LoginStatusInvalidPhone          = "APPLEMUSIC_WRAPPER_LOGIN_INVALID_PHONE"
	LoginStatusInvalidCode           = "APPLEMUSIC_WRAPPER_LOGIN_INVALID_CODE"
	LoginStatusInvalidRequest        = "APPLEMUSIC_WRAPPER_LOGIN_INVALID_REQUEST"
	LoginStatusUpstreamFailed        = "APPLEMUSIC_WRAPPER_LOGIN_FAILED"
	defaultMaskedLoginPhone          = "+86 ***1234"
)

// LoginNotConfiguredMessage is returned when the lightweight built-in
// wrapper is asked to perform an Apple login without the real wrapper-v2
// runtime. Only the real wrapper-v2 runtime can talk to Apple; this process
// never fabricates a login.
const LoginNotConfiguredMessage = "未配置真实 Apple 登录组件"

// MissingAPKMessage is returned when the real wrapper runtime is packaged but
// the user has not uploaded the required authorized Apple Music package yet.
const MissingAPKMessage = "尚未上传 Apple Music APK（需 Apple Music 3.6.0-beta build 1109 x86_64 单 APK 或含 base.apk + split_config.x86_64.apk 的 APKM），请先在 /am_auth 发送 APK 文件或上传至持久化目录后重试"

// IsLoginNotConfiguredMessage reports whether a message describes a missing
// APPLE wrapper/APK prerequisite rather than invalid credentials.
func IsLoginNotConfiguredMessage(message string) bool {
	return strings.Contains(message, LoginNotConfiguredMessage) ||
		strings.Contains(message, MissingAPKMessage) ||
		strings.Contains(message, "尚未上传 Apple Music APK")
}

// PhoneOption is one masked 2FA destination shown to the administrator.
type PhoneOption struct {
	ID           string `json:"id"`
	MaskedNumber string `json:"masked_number"`
}

// LoginSession is the secret-free view of an in-memory login attempt.
type LoginSession struct {
	SessionID    string        `json:"session_id"`
	State        string        `json:"state"`
	PhoneOptions []PhoneOption `json:"phone_options"`
	ExpiresAt    string        `json:"expires_at"`
	Error        string        `json:"error"`
	Message      string        `json:"message,omitempty"`
}

// LoginError carries a stable code plus a sanitized message. It never includes
// the submitted email password or verification code.
type LoginError struct {
	Code    string
	Message string
	Status  int
}

func (e *LoginError) Error() string { return e.Message }

// LoginManager no longer implements a simulated Apple login state machine.
// The built-in lightweight wrapper reports an explicit not-configured error;
// real Apple authentication is handled by the bundled wrapper-v2 process.
type LoginManager struct {
	mu sync.Mutex
}

// NewLoginManager keeps the historical constructor signature. The supplied
// TTL and phone list are intentionally ignored because no login session can be
// created locally.
func NewLoginManager(_ time.Duration, _ []string) *LoginManager {
	return &LoginManager{}
}

// SetClock exists for compatibility with older callers and tests.
func (m *LoginManager) SetClock(_ func() time.Time) {}

// LoggedIn always reports false: this process never authenticates an account.
func (m *LoginManager) LoggedIn() bool { return false }

// AccountMasked always returns an empty string for the lightweight wrapper.
func (m *LoginManager) AccountMasked() string { return "" }

// SweepExpired exists for compatibility and always returns zero.
func (m *LoginManager) SweepExpired() int { return 0 }

func loginNotConfigured() error {
	return &LoginError{
		Code:    LoginStatusNotConfigured,
		Message: LoginNotConfiguredMessage,
		Status:  503,
	}
}

// Start always fails: no Apple credentials can be verified without the real
// wrapper-v2 runtime and Apple Music APK.
func (m *LoginManager) Start(_, _ string, _ bool) (LoginSession, error) {
	return LoginSession{}, loginNotConfigured()
}

// SelectPhone always fails with the same explicit not-configured error.
func (m *LoginManager) SelectPhone(_, _ string) (LoginSession, error) {
	return LoginSession{}, loginNotConfigured()
}

// Verify never accepts any verification code locally, regardless of its shape.
func (m *LoginManager) Verify(_, _ string) (LoginSession, error) {
	return LoginSession{}, loginNotConfigured()
}

// Cancel is idempotent; no local sessions exist.
func (m *LoginManager) Cancel(_ string) error { return nil }

// Status returns an idle session carrying the not-configured hint.
func (m *LoginManager) Status(_ string) LoginSession {
	session := idleLoginSession()
	session.Message = LoginNotConfiguredMessage
	return session
}

// SetFailed is a compatibility shim with no local session to update.
func (m *LoginManager) SetFailed(_, _ string) LoginSession { return idleLoginSession() }

func idleLoginSession() LoginSession {
	return LoginSession{
		State:        LoginStateIdle,
		PhoneOptions: []PhoneOption{},
	}
}

// MaskEmail hides the local part while preserving the domain, e.g.
// dd123@outlook.com -> dd***@outlook.com.
func MaskEmail(email string) string {
	email = strings.TrimSpace(email)
	at := strings.LastIndex(email, "@")
	if at <= 0 || at == len(email)-1 {
		if email == "" {
			return ""
		}
		return "***"
	}
	local := []rune(email[:at])
	keep := 2
	if len(local) < keep {
		keep = len(local)
	}
	if keep < 1 {
		keep = 1
	}
	return string(local[:keep]) + "***" + email[at:]
}

// MaskPhoneNumber returns a masked phone identifier without exposing more
// than its last four digits. Values already carrying '*' are returned as-is.
func MaskPhoneNumber(phone string) string {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return defaultMaskedLoginPhone
	}
	if strings.Contains(phone, "*") {
		return phone
	}
	digits := make([]rune, 0, len(phone))
	for _, r := range phone {
		if r >= '0' && r <= '9' {
			digits = append(digits, r)
		}
	}
	prefix := ""
	if strings.HasPrefix(phone, "+") {
		rest := phone[1:]
		codeLen := 0
		for _, code := range []string{"886", "852", "853", "86", "81", "82", "44", "49", "33", "61", "1", "7"} {
			if strings.HasPrefix(rest, code) {
				codeLen = len(code)
				break
			}
		}
		if codeLen == 0 && len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
			codeLen = 1
		}
		if codeLen > 0 {
			prefix = "+" + rest[:codeLen]
		}
	}
	last := digits
	if len(last) > 4 {
		last = last[len(last)-4:]
	}
	if len(last) == 0 {
		return "***"
	}
	return prefix + " ***" + string(last)
}

var ErrLoginUnavailable = errors.New(LoginNotConfiguredMessage)
