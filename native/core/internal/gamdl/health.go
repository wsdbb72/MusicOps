package gamdl

import (
	"fmt"
	"time"
)

// HealthState is the persisted Apple Music cookie health. It lives in the
// settings store so a restart does not re-alert on every status poll.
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
	EventCookieInvalid   = "streaming.applemusic.cookie_invalid"
	EventCookieRecovered = "streaming.applemusic.cookie_recovered"
	CodeCookieExpired    = "APPLEMUSIC_COOKIE_EXPIRED"
	CodeCookieMissing    = "APPLEMUSIC_COOKIE_MISSING"
	CodeCookieRecovered  = "APPLEMUSIC_COOKIE_RECOVERED"
)

// DefaultAlertCooldown keeps a dead login from producing one alert per poll.
const DefaultAlertCooldown = 6 * time.Hour

// HealthDecision reports what a single observation changed.
type HealthDecision struct {
	Changed   bool
	Alert     *AlertEvent
	Recovered *AlertEvent
}

// Observe advances the state machine. valid clears an active alert and emits
// one recovery event; invalid emits at most one alert per cooldown window.
func (s *HealthState) Observe(valid bool, code, reason string, now time.Time, cooldown time.Duration) HealthDecision {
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
			ID:      fmt.Sprintf("applemusic-cookie-recovered-%d", nowNS),
			Name:    EventCookieRecovered,
			Level:   "info",
			Source:  "applemusic",
			Code:    CodeCookieRecovered,
			Message: "Apple Music Cookie 登录态已恢复，管理员告警已自动清除。",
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
	message := "Apple Music Cookie 登录态已失效"
	if reason != "" {
		message += "（" + reason + "）"
	}
	message += "，请更新 Cookie。"
	event := &AlertEvent{
		ID:      fmt.Sprintf("applemusic-cookie-invalid-%d", nowNS),
		Name:    EventCookieInvalid,
		Level:   "error",
		Source:  "applemusic",
		Code:    code,
		Message: message,
		AtNS:    nowNS,
		Count:   s.AlertCount,
	}
	return HealthDecision{Changed: true, Alert: event}
}
