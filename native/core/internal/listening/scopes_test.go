package listening

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyTokenDefaultsToListeningReadScopeAndCoexistsWithTrackRequestToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	store := NewTokenStore(path, fixedNow)

	// 1. 模拟旧版无 scopes 字段的令牌文件。
	readTok, err := store.Issue("u_1", "alice", "Alice", false, Profile{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	tokens := doc["tokens"].([]any)
	delete(tokens[0].(map[string]any), "scopes")
	stripped, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(path, stripped, 0o600); err != nil {
		t.Fatal(err)
	}

	prof, _, ok := store.Authenticate(readTok)
	if !ok {
		t.Fatal("legacy token should authenticate")
	}
	if !prof.HasScope(ScopeListeningRead) {
		t.Fatalf("legacy token must default to listening:read, got %v", prof.EffectiveScopes())
	}
	if prof.HasScope(ScopeTrackRequestsRead) || prof.HasScope(ScopeTrackRequestsWrite) {
		t.Fatalf("legacy token must never grant track_requests scopes, got %v", prof.EffectiveScopes())
	}

	// 2. 同一用户可同时签发独立的播放器订阅令牌，不覆盖只读统计令牌。
	subTok, err := store.Issue("u_1", "alice", "Alice", false, Profile{
		Scopes: []string{ScopeTrackRequestsRead, ScopeTrackRequestsWrite},
	})
	if err != nil {
		t.Fatalf("issuing independent track_requests token failed: %v", err)
	}
	if _, _, ok := store.Authenticate(readTok); !ok {
		t.Fatal("existing listening token must stay valid when track_requests token is issued")
	}
	subProf, _, ok := store.Authenticate(subTok)
	if !ok || !subProf.HasScope(ScopeTrackRequestsWrite) || subProf.HasScope(ScopeListeningRead) {
		t.Fatalf("unexpected subscription token profile: %+v ok=%v", subProf, ok)
	}

	// 3. 纯播放器订阅令牌调用 /v1/open/listening/me 被 403 FORBIDDEN_SCOPE 拒绝。
	svc := &Service{
		Tokens: store,
		Events: &EventStore{Path: filepath.Join(t.TempDir(), "events.json"), Now: fixedNow},
		Limit:  NewRateLimiter(fixedNow),
		Now:    fixedNow,
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/open/listening/me", nil)
	req.Header.Set("Authorization", "Bearer "+subTok)
	rec := httptest.NewRecorder()
	svc.Me(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "FORBIDDEN_SCOPE") {
		t.Fatalf("expected 403 FORBIDDEN_SCOPE for track_requests token on /listening/me, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. 仅吊销 track_requests 槽位时，只读统计令牌不受影响；全量吊销时全部失效。
	if revoked, err := store.RevokeSlot("u_1", "track_requests"); err != nil || !revoked {
		t.Fatalf("revoke slot failed: %v %v", revoked, err)
	}
	if _, _, ok := store.Authenticate(subTok); ok {
		t.Fatal("revoked track_requests token still valid")
	}
	if _, _, ok := store.Authenticate(readTok); !ok {
		t.Fatal("listening token should remain valid after revoking track_requests slot")
	}
	if revoked, err := store.Revoke("u_1"); err != nil || !revoked {
		t.Fatalf("full revoke failed: %v %v", revoked, err)
	}
	if _, _, ok := store.Authenticate(readTok); ok {
		t.Fatal("listening token still valid after full revoke")
	}
}

func TestIssueTokenHTTPValidatesScopes(t *testing.T) {
	store := NewTokenStore(filepath.Join(t.TempDir(), "tokens.json"), fixedNow)
	svc := &Service{Tokens: store, Now: fixedNow}

	badBody := `{"user_id":"u_1","username":"alice","scopes":["admin:all"]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/open/listening/tokens", bytes.NewBufferString(badBody))
	rec := httptest.NewRecorder()
	svc.IssueToken(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_REQUEST") {
		t.Fatalf("invalid scope must be rejected: %d %s", rec.Code, rec.Body.String())
	}

	goodBody := `{"user_id":"u_1","username":"alice","scopes":["track_requests:read","track_requests:write"]}`
	req2 := httptest.NewRequest(http.MethodPost, "/v1/open/listening/tokens", bytes.NewBufferString(goodBody))
	rec2 := httptest.NewRecorder()
	svc.IssueToken(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "track_requests:write") {
		t.Fatalf("valid scoped issue failed: %d %s", rec2.Code, rec2.Body.String())
	}
}
