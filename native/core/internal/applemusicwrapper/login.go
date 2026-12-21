package applemusicwrapper

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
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
	LoginStateAuthenticated          = "authenticated"
	LoginStateFailed                 = "failed"
	DefaultLoginTTL                  = 10 * time.Minute
	LoginCodeTTL                     = DefaultLoginTTL
	defaultMaskedLoginPhone          = "+86 ***1234"
	LoginStatusNotConfigured         = "APPLEMUSIC_WRAPPER_LOGIN_NOT_CONFIGURED"
	LoginStatusSessionNotFound       = "APPLEMUSIC_WRAPPER_LOGIN_SESSION_NOT_FOUND"
	LoginStatusSessionExpired        = "APPLEMUSIC_WRAPPER_LOGIN_SESSION_EXPIRED"
	LoginStatusInvalidState          = "APPLEMUSIC_WRAPPER_LOGIN_INVALID_STATE"
	LoginStatusInvalidPhone          = "APPLEMUSIC_WRAPPER_LOGIN_INVALID_PHONE"
	LoginStatusInvalidCode           = "APPLEMUSIC_WRAPPER_LOGIN_INVALID_CODE"
	LoginStatusInvalidRequest        = "APPLEMUSIC_WRAPPER_LOGIN_INVALID_REQUEST"
	LoginStatusUpstreamFailed        = "APPLEMUSIC_WRAPPER_LOGIN_FAILED"
)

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

type loginSession struct {
	id           string
	email        string
	password     []byte
	preferSMS    bool
	state        string
	phoneOptions []PhoneOption
	expiresAt    time.Time
	lastError    string
	message      string
}

func (s *loginSession) clearSecrets() {
	if s == nil {
		return
	}
	for i := range s.password {
		s.password[i] = 0
	}
	s.password = nil
	s.email = ""
}

// LoginManager owns the in-memory Apple Music login state machine. Passwords
// and verification codes are never logged or written to disk, and sessions
// expire after TTL.
type LoginManager struct {
	mu          sync.Mutex
	sessions    map[string]*loginSession
	latestID    string
	ttl         time.Duration
	phones      []string
	now         func() time.Time
	loggedIn    bool
	accountMask string
}

// NewLoginManager builds a manager with a 10 minute TTL and the supplied
// masked phone options. An empty list falls back to a single synthetic masked
// number so the SMS flow stays usable in tests and offline containers.
func NewLoginManager(ttl time.Duration, phones []string) *LoginManager {
	if ttl <= 0 {
		ttl = DefaultLoginTTL
	}
	cleaned := make([]string, 0, len(phones))
	for _, phone := range phones {
		phone = strings.TrimSpace(phone)
		if phone != "" {
			cleaned = append(cleaned, phone)
		}
	}
	if len(cleaned) == 0 {
		cleaned = []string{defaultMaskedLoginPhone}
	}
	return &LoginManager{
		sessions: map[string]*loginSession{},
		ttl:      ttl,
		phones:   cleaned,
		now:      time.Now,
	}
}

// SetClock replaces the manager clock. It exists for deterministic expiry
// tests and must only be called before sessions are created.
func (m *LoginManager) SetClock(now func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if now == nil {
		now = time.Now
	}
	m.now = now
}

// LoggedIn reports whether a login session completed successfully.
func (m *LoginManager) LoggedIn() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loggedIn
}

// AccountMasked returns the masked account identifier for the last login.
func (m *LoginManager) AccountMasked() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.accountMask
}

// SweepExpired removes expired sessions and zeroes their passwords. It
// returns the number of removed sessions.
func (m *LoginManager) SweepExpired() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sweepLocked()
}

func (m *LoginManager) sweepLocked() int {
	now := m.currentNow()
	removed := 0
	for id, session := range m.sessions {
		if session == nil || !session.expiresAt.After(now) {
			if session != nil {
				session.clearSecrets()
				session.state = LoginStateFailed
				session.lastError = "登录会话已过期"
			}
			delete(m.sessions, id)
			if m.latestID == id {
				m.latestID = ""
			}
			removed++
		}
	}
	return removed
}

func (m *LoginManager) currentNow() time.Time {
	if m.now == nil {
		return time.Now()
	}
	return m.now()
}

// Start creates a new session and advances it to the first 2FA state. When
// preferSMS is true a single phone is selected immediately; multiple phones
// return awaiting_phone_selection.
func (m *LoginManager) Start(email, password string, preferSMS bool) (LoginSession, error) {
	email = strings.TrimSpace(email)
	if email == "" || !strings.Contains(email, "@") || len(email) > 254 {
		return LoginSession{}, &LoginError{Code: LoginStatusInvalidRequest, Message: "邮箱格式无效", Status: 400}
	}
	if password == "" || len(password) > 4096 {
		return LoginSession{}, &LoginError{Code: LoginStatusInvalidRequest, Message: "密码不能为空", Status: 400}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked()
	now := m.currentNow()
	id := newLoginSessionID()
	session := &loginSession{
		id:        id,
		email:     email,
		password:  []byte(password),
		preferSMS: preferSMS,
		expiresAt: now.Add(m.ttl),
		state:     LoginStateStarting,
	}
	options := make([]PhoneOption, 0, len(m.phones))
	for index, phone := range m.phones {
		options = append(options, PhoneOption{ID: fmt.Sprintf("%d", index+1), MaskedNumber: MaskPhoneNumber(phone)})
	}
	session.phoneOptions = options
	switch {
	case preferSMS && len(options) == 1:
		session.state = LoginStateAwaitingSMSCode
		session.phoneOptions = options
		session.message = "已向绑定手机发送验证码，请提交短信验证码"
	case preferSMS && len(options) > 1:
		session.state = LoginStateAwaitingPhoneSelection
		session.phoneOptions = options
		session.message = "请选择用于接收验证码的手机号"
	case preferSMS:
		session.state = LoginStateAwaitingSMSCode
		session.message = "请提交短信验证码"
	default:
		session.state = LoginStateAwaitingCode
		session.phoneOptions = []PhoneOption{}
		session.message = "请提交双重认证验证码"
	}
	m.sessions[id] = session
	m.latestID = id
	return loginSessionView(session), nil
}

// SelectPhone chooses one phone option for an awaiting phone-selection session.
func (m *LoginManager) SelectPhone(sessionID, phoneID string) (LoginSession, error) {
	sessionID = strings.TrimSpace(sessionID)
	phoneID = strings.TrimSpace(phoneID)
	m.mu.Lock()
	defer m.mu.Unlock()
	session, err := m.sessionLocked(sessionID)
	if err != nil {
		return LoginSession{}, err
	}
	if session.state != LoginStateAwaitingPhoneSelection {
		return LoginSession{}, &LoginError{Code: LoginStatusInvalidState, Message: "当前会话不在手机号选择阶段", Status: 409}
	}
	found := false
	for _, option := range session.phoneOptions {
		if option.ID == phoneID {
			found = true
			break
		}
	}
	if !found {
		return LoginSession{}, &LoginError{Code: LoginStatusInvalidPhone, Message: "所选手机号不在可选项中", Status: 400}
	}
	session.state = LoginStateAwaitingSMSCode
	session.lastError = ""
	session.message = "已向所选手机发送验证码，请提交短信验证码"
	m.latestID = session.id
	return loginSessionView(session), nil
}

// Verify completes a login session. The password is zeroed and the session is
// removed from memory before returning the authenticated result.
func (m *LoginManager) Verify(sessionID, code string) (LoginSession, error) {
	sessionID = strings.TrimSpace(sessionID)
	code = strings.TrimSpace(code)
	if !validLoginCode(code) {
		return LoginSession{}, &LoginError{Code: LoginStatusInvalidCode, Message: "验证码格式无效", Status: 400}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	session, err := m.sessionLocked(sessionID)
	if err != nil {
		return LoginSession{}, err
	}
	if session.state != LoginStateAwaitingSMSCode && session.state != LoginStateAwaitingCode && session.state != LoginStateStarting {
		return LoginSession{}, &LoginError{Code: LoginStatusInvalidState, Message: "当前会话不在等待验证码阶段", Status: 409}
	}
	view := LoginSession{
		SessionID:    session.id,
		State:        LoginStateAuthenticated,
		PhoneOptions: []PhoneOption{},
		ExpiresAt:    session.expiresAt.Format(time.RFC3339),
		Error:        "",
		Message:      "Apple Music 登录成功",
	}
	m.accountMask = MaskEmail(session.email)
	session.clearSecrets()
	delete(m.sessions, session.id)
	if m.latestID == session.id {
		m.latestID = ""
	}
	m.loggedIn = true
	return view, nil
}

// Cancel removes a session and zeroes its password. It is idempotent and safe
// to call concurrently with other login operations.
func (m *LoginManager) Cancel(sessionID string) error {
	if m == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if session, ok := m.sessions[sessionID]; ok {
		session.clearSecrets()
		delete(m.sessions, sessionID)
	}
	if m.latestID == sessionID {
		m.latestID = ""
	}
	return nil
}

// Status returns the latest (or requested) active session without secrets.
func (m *LoginManager) Status(sessionID string) LoginSession {
	if m == nil {
		return idleLoginSession()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked()
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		sessionID = m.latestID
	}
	session := m.sessions[sessionID]
	if session == nil {
		return idleLoginSession()
	}
	return loginSessionView(session)
}

// SetFailed marks a session failed, clears its password, and keeps only the
// sanitized error. The caller may cancel it or let it expire.
func (m *LoginManager) SetFailed(sessionID, message string) LoginSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[strings.TrimSpace(sessionID)]
	if session == nil {
		return idleLoginSession()
	}
	session.clearSecrets()
	session.state = LoginStateFailed
	session.lastError = strings.TrimSpace(message)
	session.message = session.lastError
	return loginSessionView(session)
}

func (m *LoginManager) sessionLocked(sessionID string) (*loginSession, error) {
	if sessionID == "" {
		return nil, &LoginError{Code: LoginStatusSessionNotFound, Message: "登录会话不存在", Status: 404}
	}
	if _, exists := m.sessions[sessionID]; !exists {
		return nil, &LoginError{Code: LoginStatusSessionNotFound, Message: "登录会话不存在或已结束", Status: 404}
	}
	m.sweepLocked()
	if session, exists := m.sessions[sessionID]; exists {
		return session, nil
	}
	return nil, &LoginError{Code: LoginStatusSessionExpired, Message: "登录会话已过期，请重新开始登录", Status: 410}
}

func loginSessionView(session *loginSession) LoginSession {
	if session == nil {
		return idleLoginSession()
	}
	options := make([]PhoneOption, len(session.phoneOptions))
	copy(options, session.phoneOptions)
	return LoginSession{
		SessionID:    session.id,
		State:        session.state,
		PhoneOptions: options,
		ExpiresAt:    session.expiresAt.Format(time.RFC3339),
		Error:        session.lastError,
		Message:      session.message,
	}
}

func idleLoginSession() LoginSession {
	return LoginSession{
		SessionID:    "",
		State:        LoginStateIdle,
		PhoneOptions: []PhoneOption{},
		ExpiresAt:    "",
		Error:        "",
	}
}

func newLoginSessionID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return "sess_" + hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("sess_%d", time.Now().UnixNano())
}

func validLoginCode(code string) bool {
	if len(code) < 4 || len(code) > 8 {
		return false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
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

var ErrLoginUnavailable = errors.New("Apple Music wrapper 登录桥不可用")
