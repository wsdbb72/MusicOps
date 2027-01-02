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

func TestIssueTokenStatusCodesDistinct(t *testing.T) {
	dir := t.TempDir()
	tokens := NewTokenStore(filepath.Join(dir, "tokens.json"), fixedNow)
	svc := &Service{Tokens: tokens, Now: fixedNow}

	issue := func(payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/v1/open/listening/tokens", bytes.NewReader(raw))
		w := httptest.NewRecorder()
		svc.IssueToken(w, req)
		return w
	}

	// 1. 首次签发成功 200
	if w := issue(map[string]any{"user_id": "u_1", "username": "alice"}); w.Code != http.StatusOK {
		t.Fatalf("first issue = %d %s", w.Code, w.Body.String())
	}
	// 2. 未带 rotate 重复签发 -> 409 TOKEN_ALREADY_EXISTS
	if w := issue(map[string]any{"user_id": "u_1", "username": "alice"}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "TOKEN_ALREADY_EXISTS") {
		t.Fatalf("duplicate issue = %d %s, want 409 TOKEN_ALREADY_EXISTS", w.Code, w.Body.String())
	}
	// 3. 参数非法（user_id 超过 128 字符）-> 400 INVALID_REQUEST（不再误报 409）
	if w := issue(map[string]any{"user_id": strings.Repeat("x", 129)}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_REQUEST") {
		t.Fatalf("overlong user_id = %d %s, want 400 INVALID_REQUEST", w.Code, w.Body.String())
	}
	// 4. 存储 I/O 失败（path 指向目录）-> 500 TOKEN_STORE_ERROR（不再误报 409）
	badDir := filepath.Join(dir, "not-a-file")
	if err := os.MkdirAll(badDir, 0o700); err != nil {
		t.Fatal(err)
	}
	badSvc := &Service{Tokens: NewTokenStore(badDir, fixedNow), Now: fixedNow}
	raw, _ := json.Marshal(map[string]any{"user_id": "u_io"})
	req := httptest.NewRequest(http.MethodPost, "/v1/open/listening/tokens", bytes.NewReader(raw))
	w := httptest.NewRecorder()
	badSvc.IssueToken(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("io failure = %d %s, want 500", w.Code, w.Body.String())
	}
}

func TestHistorySortAndCursorWithMixedTimezonesAndSubseconds(t *testing.T) {
	// 故意混用 +08:00、Z、-05:00 以及同秒内亚秒时间戳，验证排序与游标不跳项、不重复。
	events := []Event{
		// 实际 UTC: 02:00:00Z（最旧，但字符串 "+08:00" 看似 10:00）
		{PlayID: "p-oldest", UserID: "u_1", PlayedAt: "2026-12-22T10:00:00+08:00", Title: "Oldest"},
		// 实际 UTC: 09:00:00.000Z
		{PlayID: "p-sec-0", UserID: "u_1", PlayedAt: "2026-12-22T09:00:00Z", Title: "Sec0"},
		// 实际 UTC: 09:00:00.200Z
		{PlayID: "p-sec-200", UserID: "u_1", PlayedAt: "2026-12-22T09:00:00.200Z", Title: "Sec200"},
		// 实际 UTC: 09:00:00.800Z（playID 字典序比 p-sec-200 小，验证不会因秒截断而跳过）
		{PlayID: "a-sec-800", UserID: "u_1", PlayedAt: "2026-12-22T09:00:00.800Z", Title: "Sec800"},
		// 实际 UTC: 14:00:00Z（最新，但 -05:00 表面是 09:00）
		{PlayID: "p-newest", UserID: "u_1", PlayedAt: "2026-12-22T09:00:00-05:00", Title: "Newest"},
	}
	raw, _ := json.Marshal(events)
	path := filepath.Join(t.TempDir(), "events.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store := &EventStore{Path: path, Now: fixedNow}

	var got []string
	cursor := ""
	for page := 0; page < 10; page++ {
		res, err := store.History("u_1", "", "", "Asia/Shanghai", cursor, 2, fixedNow())
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		for _, item := range res.Items {
			got = append(got, item.PlayID)
		}
		if !res.Pagination.HasMore || res.Pagination.NextCursor == nil {
			break
		}
		cursor = *res.Pagination.NextCursor
	}
	want := []string{"p-newest", "a-sec-800", "p-sec-200", "p-sec-0", "p-oldest"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("index %d: got %v, want %v", i, got, want)
		}
	}
}
