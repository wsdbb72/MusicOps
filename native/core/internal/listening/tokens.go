// Package listening implements personal, read-only listening statistics and
// their SHA-256-only API tokens. Plaintext tokens are returned exactly once on
// issuance and are never persisted or logged.
package listening

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	TokenPrefix  = "mops_"
	TokenEntropy = 32

	ScopeListeningRead      = "listening:read"
	ScopeTrackRequestsRead  = "track_requests:read"
	ScopeTrackRequestsWrite = "track_requests:write"
)

var (
	// ErrTokenExists is returned when issuing a token for a user/slot that
	// already has an active token and rotate=false.
	ErrTokenExists = errors.New("token already exists")
	// ErrInvalidTokenRequest is returned when token issuance inputs are invalid.
	ErrInvalidTokenRequest = errors.New("invalid token request")
)

// ValidScope reports whether scope is a supported personal-token scope.
func ValidScope(scope string) bool {
	switch strings.TrimSpace(scope) {
	case ScopeListeningRead, ScopeTrackRequestsRead, ScopeTrackRequestsWrite:
		return true
	default:
		return false
	}
}

// NormalizeScopes validates, deduplicates and sorts personal-token scopes.
// An empty list defaults to ["listening:read"] for strict backward compatibility.
func NormalizeScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return []string{ScopeListeningRead}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(scopes))
	for _, raw := range scopes {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if !ValidScope(s) {
			return nil, errors.New("unsupported scope: " + s)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []string{ScopeListeningRead}, nil
	}
	sort.Strings(out)
	return out, nil
}

func effectiveScopes(scopes []string) []string {
	if len(scopes) == 0 {
		return []string{ScopeListeningRead}
	}
	norm, err := NormalizeScopes(scopes)
	if err != nil {
		return []string{ScopeListeningRead}
	}
	return norm
}

func tokenSlot(scopes []string) string {
	eff := effectiveScopes(scopes)
	hasListening := false
	hasTrackReq := false
	for _, s := range eff {
		if s == ScopeListeningRead {
			hasListening = true
		} else if s == ScopeTrackRequestsRead || s == ScopeTrackRequestsWrite {
			hasTrackReq = true
		}
	}
	switch {
	case hasListening && hasTrackReq:
		return "all"
	case hasTrackReq:
		return "track_requests"
	default:
		return "listening"
	}
}

// Profile is the public identity derived from a personal token.
type Profile struct {
	UserID       string   `json:"user_id"`
	Username     string   `json:"username"`
	DisplayName  string   `json:"display_name"`
	Timezone     string   `json:"timezone"`
	Sources      []string `json:"sources"`
	Scopes       []string `json:"scopes,omitempty"`
	FirstDate    string   `json:"first_date"`
	LastPlayedAt string   `json:"last_played_at"`
}

// EffectiveScopes returns the profile's normalized scopes, defaulting legacy
// tokens without scopes to ["listening:read"].
func (p Profile) EffectiveScopes() []string {
	return effectiveScopes(p.Scopes)
}

// HasScope reports whether the profile carries the exact scope.
func (p Profile) HasScope(scope string) bool {
	for _, s := range p.EffectiveScopes() {
		if s == scope {
			return true
		}
	}
	return false
}

// HasAnyScope reports whether the profile carries at least one of the scopes.
func (p Profile) HasAnyScope(scopes ...string) bool {
	for _, want := range scopes {
		if p.HasScope(want) {
			return true
		}
	}
	return false
}

type tokenRecord struct {
	UserID       string    `json:"user_id"`
	Username     string    `json:"username"`
	DisplayName  string    `json:"display_name"`
	Timezone     string    `json:"timezone"`
	Sources      []string  `json:"sources"`
	Scopes       []string  `json:"scopes,omitempty"`
	FirstDate    string    `json:"first_date"`
	LastPlayedAt string    `json:"last_played_at"`
	TokenHash    string    `json:"token_hash"`
	TokenPrefix  string    `json:"token_prefix"`
	CreatedAt    time.Time `json:"created_at"`
	LastUsedAt   time.Time `json:"last_used_at"`
}

type tokenFile struct {
	Version int           `json:"version"`
	Tokens  []tokenRecord `json:"tokens"`
}

// TokenStore persists only SHA-256 digests of personal tokens.
type TokenStore struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
}

func NewTokenStore(path string, now func() time.Time) *TokenStore {
	if now == nil {
		now = time.Now
	}
	return &TokenStore{path: path, now: now}
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func ValidTokenFormat(token string) bool {
	if !strings.HasPrefix(token, TokenPrefix) {
		return false
	}
	raw := strings.TrimPrefix(token, TokenPrefix)
	if len(raw) < 32 || len(raw) > 128 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(raw)
	return err == nil
}

func (s *TokenStore) load() (tokenFile, error) {
	var doc tokenFile
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return doc, err
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return doc, err
	}
	return doc, nil
}

func (s *TokenStore) save(doc tokenFile) error {
	sort.Slice(doc.Tokens, func(i, j int) bool {
		if doc.Tokens[i].UserID != doc.Tokens[j].UserID {
			return doc.Tokens[i].UserID < doc.Tokens[j].UserID
		}
		if tokenSlot(doc.Tokens[i].Scopes) != tokenSlot(doc.Tokens[j].Scopes) {
			return tokenSlot(doc.Tokens[i].Scopes) < tokenSlot(doc.Tokens[j].Scopes)
		}
		return doc.Tokens[i].TokenHash < doc.Tokens[j].TokenHash
	})
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".listening-tokens-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

// Issue creates or rotates one personal token per user. The returned plaintext
// token is never stored; only its SHA-256 digest and a short display prefix are.
func (s *TokenStore) Issue(userID, username, displayName string, rotate bool, profile Profile) (string, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" || len(userID) > 128 {
		return "", fmt.Errorf("%w: invalid user_id", ErrInvalidTokenRequest)
	}
	if profile.UserID == "" {
		profile.UserID = userID
	}
	if profile.Timezone == "" {
		profile.Timezone = "Asia/Shanghai"
	}
	if profile.Sources == nil {
		profile.Sources = []string{}
	}
	scopes, err := NormalizeScopes(profile.Scopes)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidTokenRequest, err)
	}
	slot := tokenSlot(scopes)
	var entropy [TokenEntropy]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	token := TokenPrefix + base64.RawURLEncoding.EncodeToString(entropy[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.load()
	if err != nil {
		return "", err
	}
	now := s.now().UTC()
	rec := tokenRecord{
		UserID:       userID,
		Username:     strings.TrimSpace(username),
		DisplayName:  strings.TrimSpace(displayName),
		Timezone:     profile.Timezone,
		Sources:      append([]string{}, profile.Sources...),
		Scopes:       scopes,
		FirstDate:    profile.FirstDate,
		LastPlayedAt: profile.LastPlayedAt,
		TokenHash:    HashToken(token),
		TokenPrefix:  token[:len(TokenPrefix)+6] + "…",
		CreatedAt:    now,
	}
	replaced := false
	for i := range doc.Tokens {
		if doc.Tokens[i].UserID == userID && tokenSlot(doc.Tokens[i].Scopes) == slot {
			if !rotate {
				return "", ErrTokenExists
			}
			doc.Tokens[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		doc.Tokens = append(doc.Tokens, rec)
	}
	doc.Version = 1
	if err := s.save(doc); err != nil {
		return "", err
	}
	return token, nil
}

// Revoke deletes all tokens of the user, if any. It is idempotent.
func (s *TokenStore) Revoke(userID string) (bool, error) {
	return s.RevokeSlot(userID, "")
}

// RevokeSlot deletes tokens of the user matching slot ("listening",
// "track_requests", "all"), or all tokens for the user when slot is empty.
func (s *TokenStore) RevokeSlot(userID, slot string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.load()
	if err != nil {
		return false, err
	}
	kept := doc.Tokens[:0]
	found := false
	for _, rec := range doc.Tokens {
		if rec.UserID == userID && (slot == "" || tokenSlot(rec.Scopes) == slot) {
			found = true
			continue
		}
		kept = append(kept, rec)
	}
	if !found {
		return false, nil
	}
	doc.Tokens = kept
	doc.Version = 1
	return true, s.save(doc)
}

// Authenticate resolves a bearer token to its bound profile without allowing
// any caller-supplied user_id override.
func (s *TokenStore) Authenticate(raw string) (Profile, string, bool) {
	if !ValidTokenFormat(raw) {
		return Profile{}, "", false
	}
	digest := HashToken(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.load()
	if err != nil {
		return Profile{}, "", false
	}
	for _, rec := range doc.Tokens {
		if subtle.ConstantTimeCompare([]byte(rec.TokenHash), []byte(digest)) != 1 {
			continue
		}
		now := s.now().UTC()
		if rec.LastUsedAt.IsZero() || now.Sub(rec.LastUsedAt) >= time.Minute {
			rec.LastUsedAt = now
			for i := range doc.Tokens {
				if doc.Tokens[i].TokenHash == rec.TokenHash {
					doc.Tokens[i] = rec
				}
			}
			_ = s.save(doc)
		}
		return Profile{
			UserID:       rec.UserID,
			Username:     rec.Username,
			DisplayName:  rec.DisplayName,
			Timezone:     rec.Timezone,
			Sources:      append([]string{}, rec.Sources...),
			Scopes:       effectiveScopes(rec.Scopes),
			FirstDate:    rec.FirstDate,
			LastPlayedAt: rec.LastPlayedAt,
		}, rec.UserID, true
	}
	return Profile{}, "", false
}

// Info returns redacted metadata about a user's token. Never returns a digest
// or plaintext.
func (s *TokenStore) Info(userID string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.load()
	if err != nil {
		return nil, err
	}
	for _, rec := range doc.Tokens {
		if rec.UserID == userID {
			out := map[string]any{"configured": true, "token_prefix": rec.TokenPrefix}
			if !rec.CreatedAt.IsZero() {
				out["created_at"] = rec.CreatedAt.Format(time.RFC3339)
			}
			if !rec.LastUsedAt.IsZero() {
				out["last_used_at"] = rec.LastUsedAt.Format(time.RFC3339)
			}
			return out, nil
		}
	}
	return map[string]any{"configured": false}, nil
}
