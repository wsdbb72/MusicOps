package listening

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	RateLimitRequests = 60
	RateLimitWindow   = time.Minute
)

type rateEntry struct {
	WindowStart time.Time
	Count       int
}

// RateLimiter bounds requests per personal token with a fixed sliding window.
type RateLimiter struct {
	mu      sync.Mutex
	entries map[string]rateEntry
	now     func() time.Time
}

func NewRateLimiter(now func() time.Time) *RateLimiter {
	if now == nil {
		now = time.Now
	}
	return &RateLimiter{entries: map[string]rateEntry{}, now: now}
}

func (r *RateLimiter) Allow(key string) (bool, int) {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[key]
	if entry.WindowStart.IsZero() || now.Sub(entry.WindowStart) >= RateLimitWindow {
		entry = rateEntry{WindowStart: now, Count: 0}
	}
	entry.Count++
	r.entries[key] = entry
	if entry.Count > RateLimitRequests {
		retry := int((RateLimitWindow - now.Sub(entry.WindowStart)).Seconds()) + 1
		if retry < 1 {
			retry = 1
		}
		return false, retry
	}
	return true, 0
}

type contextKey int

const profileContextKey contextKey = 1

func ProfileFrom(r *http.Request) Profile {
	p, _ := r.Context().Value(profileContextKey).(Profile)
	return p
}

func WithProfile(r *http.Request, p Profile) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), profileContextKey, p))
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, field, message string) {
	body := map[string]any{"ok": false, "code": code}
	if field != "" {
		body["field"] = field
	}
	if message != "" {
		body["error"] = message
	}
	writeJSON(w, status, body)
}

// Service wires the personal token store, event store and rate limiter.
type Service struct {
	Tokens *TokenStore
	Events *EventStore
	Limit  *RateLimiter
	Now    func() time.Time
}

func (s *Service) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) guard(w http.ResponseWriter, r *http.Request, token string) (Profile, bool) {
	if s == nil || s.Tokens == nil {
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_UNAVAILABLE", "", "统计服务暂不可用")
		return Profile{}, false
	}
	profile := ProfileFrom(r)
	if profile.UserID == "" {
		var ok bool
		profile, _, ok = s.Tokens.Authenticate(token)
		if !ok {
			writeError(w, http.StatusUnauthorized, "AUTH_REQUIRED", "authorization", "请先通过 Telegram Bot 获取有效的个人统计令牌")
			return Profile{}, false
		}
		if s.Limit != nil {
			allowed, retry := s.Limit.Allow(profile.UserID)
			if !allowed {
				w.Header().Set("Retry-After", strconv.Itoa(retry))
				writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", "", "请求过于频繁，请稍后重试")
				return Profile{}, false
			}
		}
	}
	if !profile.HasScope(ScopeListeningRead) {
		writeError(w, http.StatusForbidden, "FORBIDDEN_SCOPE", "scopes", "当前个人令牌缺少 listening:read 权限")
		return Profile{}, false
	}
	return profile, true
}

func bearerToken(r *http.Request) string {
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(value), "bearer ") {
		return ""
	}
	return strings.TrimSpace(value[7:])
}

func (s *Service) Me(w http.ResponseWriter, r *http.Request) {
	profile, ok := s.guard(w, r, bearerToken(r))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "profile": profile})
}

func (s *Service) Days(w http.ResponseWriter, r *http.Request) {
	profile, ok := s.guard(w, r, bearerToken(r))
	if !ok {
		return
	}
	q := r.URL.Query()
	from, to, tz := strings.TrimSpace(q.Get("from")), strings.TrimSpace(q.Get("to")), strings.TrimSpace(q.Get("tz"))
	if from == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "from", "缺少 from 参数")
		return
	}
	if to == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "to", "缺少 to 参数")
		return
	}
	if _, err := LoadTimezone(tz); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "tz", "时区名称无效")
		return
	}
	if _, _, err := ValidateRange(from, to, true); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "from/to", err.Error())
		return
	}
	if s.Events == nil {
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_UNAVAILABLE", "", "统计存储暂不可用")
		return
	}
	res, err := s.Events.Days(profile.UserID, from, to, tz, s.now())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_UNAVAILABLE", "", "统计存储暂不可用")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) History(w http.ResponseWriter, r *http.Request) {
	profile, ok := s.guard(w, r, bearerToken(r))
	if !ok {
		return
	}
	q := r.URL.Query()
	from, to := strings.TrimSpace(q.Get("from")), strings.TrimSpace(q.Get("to"))
	tz, cursor := strings.TrimSpace(q.Get("tz")), strings.TrimSpace(q.Get("cursor"))
	if _, err := LoadTimezone(tz); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "tz", "时区名称无效")
		return
	}
	if _, _, err := ValidateRange(from, to, false); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "from/to", err.Error())
		return
	}
	limit := DefaultLimit
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > MaxLimit {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "limit", "limit 必须在 1..200 之间")
			return
		}
		limit = parsed
	}
	if s.Events == nil {
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_UNAVAILABLE", "", "统计存储暂不可用")
		return
	}
	res, err := s.Events.History(profile.UserID, from, to, tz, cursor, limit, s.now())
	if err != nil {
		if errors.Is(err, ErrInvalidCursor) {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "cursor", "游标无效")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_UNAVAILABLE", "", "统计存储暂不可用")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// IssueToken handles POST /v1/open/listening/tokens (admin key protected).
func (s *Service) IssueToken(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.Tokens == nil {
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_UNAVAILABLE", "", "令牌存储暂不可用")
		return
	}
	var body struct {
		UserID      string   `json:"user_id"`
		Username    string   `json:"username"`
		DisplayName string   `json:"display_name"`
		Rotate      bool     `json:"rotate"`
		Scopes      []string `json:"scopes"`
		Profile     Profile  `json:"profile"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "", "请求体无效")
		return
	}
	if strings.TrimSpace(body.UserID) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "user_id", "缺少 user_id")
		return
	}
	rawScopes := body.Scopes
	if len(rawScopes) == 0 {
		rawScopes = body.Profile.Scopes
	}
	scopes, err := NormalizeScopes(rawScopes)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "scopes", "包含不支持的权限范围")
		return
	}
	body.Profile.Scopes = scopes
	token, err := s.Tokens.Issue(body.UserID, body.Username, body.DisplayName, body.Rotate, body.Profile)
	if err != nil {
		switch {
		case errors.Is(err, ErrTokenExists):
			writeError(w, http.StatusConflict, "TOKEN_ALREADY_EXISTS", "rotate", "该用户已有同类型令牌，请设置 rotate=true 轮换")
		case errors.Is(err, ErrInvalidTokenRequest):
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "user_id", "令牌签发参数无效")
		default:
			writeError(w, http.StatusInternalServerError, "TOKEN_STORE_ERROR", "", "令牌存储写入失败")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"token":   token,
		"user_id": strings.TrimSpace(body.UserID),
		"scopes":  scopes,
		"rotated": body.Rotate,
	})
}

// RevokeToken handles DELETE /v1/open/listening/tokens/{user_id}.
func (s *Service) RevokeToken(w http.ResponseWriter, userID string) {
	s.RevokeTokenWithSlot(w, userID, "")
}

// RevokeTokenWithSlot revokes tokens for a user optionally filtered by slot
// ("listening" or "track_requests").
func (s *Service) RevokeTokenWithSlot(w http.ResponseWriter, userID, slot string) {
	if s == nil || s.Tokens == nil {
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_UNAVAILABLE", "", "令牌存储暂不可用")
		return
	}
	revoked, err := s.Tokens.RevokeSlot(userID, strings.TrimSpace(slot))
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_UNAVAILABLE", "", "令牌存储暂不可用")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": revoked, "user_id": userID})
}
