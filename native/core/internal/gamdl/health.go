package gamdl

import (
	"fmt"
	"time"
)

// HealthState is the persisted Apple Music cookie/wrapper health. It lives
// in the settings store so a restart does not re-alert on every status poll.
type HealthState struct {
	Invalid     bool   `json:"invalid"`
	Code        string `json:"code,omitempty"`
	Reason      string `json:"reason,omitempty"`
	SinceNS     int64  `json:"since_ns,omitempty"`
	LastAlertNS int64  `json:"last_alert_ns,omitempty"`
	AlertCount  int    `json:"alert_count,omitempty"`
	LastCheckNS int64  `json:"last_check_ns,omitempty"`
}

// AlertEvent is the admin-facing notification event. The shape is stable so
// the companion Telegram bot can poll it and send one message per event id.
type AlertEvent struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Level   string `json:"level"`
	Source  string `json:"source"`
	Code    string `json:"code"`
	Message string `json:"message"`
	AtNS    int64  `json:"at_ns"`
	Count   int    `json:"count,omitempty"`
}

// Event names are shared with the companion tgbot.
const (
	EventCookieInvalid      = "streaming.applemusic.cookie_invalid"
	EventCookieRecovered    = "streaming.applemusic.cookie_recovered"
	EventWrapperUnavailable = "streaming.applemusic.wrapper_unavailable"
	EventWrapperAuthInvalid = "streaming.applemusic.wrapper_auth_invalid"
	EventWrapperRecovered   = "streaming.applemusic.wrapper_recovered"

	CodeCookieExpired      = "APPLEMUSIC_COOKIE_EXPIRED"
	CodeCookieMissing      = "APPLEMUSIC_COOKIE_MISSING"
	CodeCookieRecovered    = "APPLEMUSIC_COOKIE_RECOVERED"
	CodeWrapperUnavailable = "APPLEMUSIC_WRAPPER_UNAVAILABLE"
	CodeWrapperAuthFailed  = "APPLEMUSIC_WRAPPER_AUTH_FAILED"
	CodeWrapperWorkerBusy  = "APPLEMUSIC_WRAPPER_WORKER_BUSY"
	CodeWrapperRecovered   = "APPLEMUSIC_WRAPPER_RECOVERED"
)

// DefaultAlertCooldown keeps a dead login or wrapper from producing one
// alert per poll.
const DefaultAlertCooldown = 6 * time.Hour

// HealthDecision reports what a single observation changed.
type HealthDecision struct {
	Changed   bool
	Alert     *AlertEvent
	Recovered *AlertEvent
}

type healthPolicy struct {
	source           string
	eventPrefix      string
	invalidEvent     string
	recoveredEvent   string
	invalidCode      string
	recoveredCode    string
	invalidMessage   string
	recoveredMessage string
}

var cookieHealthPolicy = healthPolicy{
	source:           "applemusic",
	eventPrefix:      "applemusic-cookie",
	invalidEvent:     EventCookieInvalid,
	recoveredEvent:   EventCookieRecovered,
	invalidCode:      CodeCookieExpired,
	recoveredCode:    CodeCookieRecovered,
	invalidMessage:   "Apple Music Cookie 登录态已失效",
	recoveredMessage: "Apple Music Cookie 登录态已恢复，管理员告警已自动清除。",
}

var wrapperHealthPolicy = healthPolicy{
	source:           "applemusic-wrapper",
	eventPrefix:      "applemusic-wrapper",
	invalidEvent:     EventWrapperUnavailable,
	recoveredEvent:   EventWrapperRecovered,
	invalidCode:      CodeWrapperUnavailable,
	recoveredCode:    CodeWrapperRecovered,
	invalidMessage:   "Apple Music wrapper 不可用",
	recoveredMessage: "Apple Music wrapper 已恢复，管理员告警已自动清除。",
}

var wrapperAuthHealthPolicy = healthPolicy{
	source:           "applemusic-wrapper",
	eventPrefix:      "applemusic-wrapper-auth",
	invalidEvent:     EventWrapperAuthInvalid,
	recoveredEvent:   EventWrapperRecovered,
	invalidCode:      CodeWrapperAuthFailed,
	recoveredCode:    CodeWrapperRecovered,
	invalidMessage:   "Apple Music wrapper 登录态已失效",
	recoveredMessage: "Apple Music wrapper 登录态已恢复，管理员告警已自动清除。",
}

// Observe advances the cookie state machine. valid clears an active alert
// and emits one recovery event; invalid emits at most one alert per cooldown.
func (s *HealthState) Observe(valid bool, code, reason string, now time.Time, cooldown time.Duration) HealthDecision {
	return s.observe(cookieHealthPolicy, valid, code, reason, now, cooldown)
}

// ObserveWrapper advances the wrapper state machine with the same cooldown
// and recovery rules but distinct event names and codes.
func (s *HealthState) ObserveWrapper(valid bool, code, reason string, now time.Time, cooldown time.Duration) HealthDecision {
	policy := wrapperHealthPolicy
	if code == CodeWrapperAuthFailed {
		policy = wrapperAuthHealthPolicy
	}
	return s.observe(policy, valid, code, reason, now, cooldown)
}

func (s *HealthState) observe(policy healthPolicy, valid bool, code, reason string, now time.Time, cooldown time.Duration) HealthDecision {
	if now.IsZero() {
		now = time.Now()
	}
	if cooldown <= 0 {
		cooldown = DefaultAlertCooldown
	}
	nowNS := now.UnixNano()
	s.LastCheckNS = nowNS
	if valid {
		if !s.Invalid {
			return HealthDecision{}
		}
		s.Invalid = false
		s.Code = ""
		s.Reason = ""
		s.SinceNS = 0
		s.LastAlertNS = 0
		s.AlertCount = 0
		event := &AlertEvent{
			ID:      fmt.Sprintf("%s-recovered-%d", policy.eventPrefix, nowNS),
			Name:    policy.recoveredEvent,
			Level:   "info",
			Source:  policy.source,
			Code:    policy.recoveredCode,
			Message: policy.recoveredMessage,
			AtNS:    nowNS,
		}
		return HealthDecision{Changed: true, Recovered: event}
	}
	s.Invalid = true
	s.Code = code
	s.Reason = reason
	if s.SinceNS == 0 {
		s.SinceNS = nowNS
	}
	lastAlert := time.Unix(0, s.LastAlertNS)
	if s.LastAlertNS != 0 && now.Sub(lastAlert) < cooldown {
		return HealthDecision{Changed: true}
	}
	s.AlertCount++
	s.LastAlertNS = nowNS
	message := policy.invalidMessage
	if reason != "" {
		message += "（" + reason + "）"
	}
	switch policy.invalidEvent {
	case EventCookieInvalid:
		message += "，请更新 Cookie。"
	case EventWrapperAuthInvalid:
		message += "，请重新登录或刷新 Cookie。"
	default:
		message += "，请检查 wrapper 服务或账号配置。"
	}
	alertCode := code
	if alertCode == "" {
		alertCode = policy.invalidCode
	}
	event := &AlertEvent{
		ID:      fmt.Sprintf("%s-invalid-%d", policy.eventPrefix, nowNS),
		Name:    policy.invalidEvent,
		Level:   "error",
		Source:  policy.source,
		Code:    alertCode,
		Message: message,
		AtNS:    nowNS,
		Count:   s.AlertCount,
	}
	return HealthDecision{Changed: true, Alert: event}
}
