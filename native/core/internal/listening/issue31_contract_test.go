package listening

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIssue31ProfileSourcesEmptyArray(t *testing.T) {
	store := NewTokenStore(filepath.Join(t.TempDir(), "tokens.json"), fixedNow)
	tok, err := store.Issue("u_empty", "bob", "Bob", false, Profile{})
	if err != nil {
		t.Fatal(err)
	}
	prof, uid, ok := store.Authenticate(tok)
	if !ok || uid != "u_empty" {
		t.Fatalf("authenticate failed: %q %v", uid, ok)
	}
	raw, err := json.Marshal(prof)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"sources":[]`) {
		t.Fatalf("expected empty sources array, got %s", raw)
	}
}

func TestIssue31StrictDatesAndSingleSidedHistoryRange(t *testing.T) {
	for _, bad := range []string{"2026-W51-1", "2026-13-40", "20261222", "2026-12-2"} {
		if _, err := ParseDate(bad); err == nil {
			t.Fatalf("ParseDate accepted non YYYY-MM-DD value %q", bad)
		}
	}
	if _, err := ParseDate("2026-12-22"); err != nil {
		t.Fatalf("valid date rejected: %v", err)
	}
	if _, _, err := ValidateRange("2026-W51-1", "2026-12-24", false); err == nil {
		t.Fatal("ISO week date accepted in range")
	}
	if _, _, err := ValidateRange("", "", true); err == nil {
		t.Fatal("days accepted missing dates")
	}
	if _, _, err := ValidateRange("2026-12-24", "", true); err == nil {
		t.Fatal("days accepted missing to")
	}
	// from / to are independently optional on history.
	from, to, err := ValidateRange("2026-12-01", "", false)
	if err != nil || from.IsZero() || !to.IsZero() {
		t.Fatalf("from-only failed: %v %v %v", from, to, err)
	}
	from, to, err = ValidateRange("", "2026-12-24", false)
	if err != nil || !from.IsZero() || to.IsZero() {
		t.Fatalf("to-only failed: %v %v %v", from, to, err)
	}
}

func TestIssue31HTTPDateValidation(t *testing.T) {
	dir := t.TempDir()
	tokens := NewTokenStore(filepath.Join(dir, "tokens.json"), fixedNow)
	tok, err := tokens.Issue("u_1", "alice", "Alice", false, Profile{Timezone: "Asia/Shanghai"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.json")
	if err := os.WriteFile(path, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &Service{Tokens: tokens, Events: &EventStore{Path: path, Now: fixedNow}, Limit: NewRateLimiter(fixedNow), Now: fixedNow}
	for _, tc := range []struct {
		path  string
		field string
	}{
		{"/v1/open/listening/me/days?from=2026-W51-1&to=2026-12-24", "from/to"},
		{"/v1/open/listening/me/history?from=2026-W51-1", "from/to"},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		if strings.Contains(tc.path, "/days") {
			svc.Days(w, r)
		} else {
			svc.History(w, r)
		}
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusBadRequest || body["code"] != "INVALID_REQUEST" || body["field"] != tc.field {
			t.Fatalf("%s: unexpected response %d %s", tc.path, w.Code, w.Body.String())
		}
	}
	// Single-sided history ranges succeed.
	for _, q := range []string{"?from=2026-12-01", "?to=2026-12-24"} {
		r := httptest.NewRequest(http.MethodGet, "/v1/open/listening/me/history"+q, nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		svc.History(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("single-sided %s failed: %d %s", q, w.Code, w.Body.String())
		}
	}
}
