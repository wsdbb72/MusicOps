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
)

// Profile is the public identity derived from a personal token.
type Profile struct {
	UserID       string   `json:"user_id"`
	Username     string   `json:"username"`
	DisplayName  string   `json:"display_name"`
	Timezone     string   `json:"timezone"`
	Sources      []string `json:"sources"`
	FirstDate    string   `json:"first_date"`
	LastPlayedAt string   `json:"last_played_at"`
}

type tokenRecord struct {
	UserID       string    `json:"user_id"`
	Username     string    `json:"username"`
	DisplayName  string    `json:"display_name"`
	Timezone     string    `json:"timezone"`
	Sources      []string  `json:"sources"`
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
	sort.Slice(doc.Tokens, func(i, j int) bool { return doc.Tokens[i].UserID < doc.Tokens[j].UserID })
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
		return "", errors.New("invalid user_id")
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
		FirstDate:    profile.FirstDate,
		LastPlayedAt: profile.LastPlayedAt,
		TokenHash:    HashToken(token),
		TokenPrefix:  token[:len(TokenPrefix)+6] + "…",
		CreatedAt:    now,
	}
	replaced := false
	for i := range doc.Tokens {
		if doc.Tokens[i].UserID == userID {
			if !rotate {
				return "", errors.New("token already exists")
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

// Revoke deletes the user's token, if any. It is idempotent.
func (s *TokenStore) Revoke(userID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.load()
	if err != nil {
		return false, err
	}
	kept := doc.Tokens[:0]
	found := false
	for _, rec := range doc.Tokens {
		if rec.UserID == userID {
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
				if doc.Tokens[i].UserID == rec.UserID {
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
