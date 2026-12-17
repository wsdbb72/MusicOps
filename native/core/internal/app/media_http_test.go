package app

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeLimitRejectsOversizedBody(t *testing.T) {
	payload := `{"title":"` + strings.Repeat("a", 1024) + `"}`
	request := httptest.NewRequest("POST", "/x", strings.NewReader(payload))
	request.Header.Set("Content-Type", "application/json")
	var body struct {
		Title string `json:"title"`
	}
	if err := decodeLimit(request, &body, 512); err == nil {
		t.Fatal("oversized body must be rejected")
	}
	request = httptest.NewRequest("POST", "/x", strings.NewReader(`{"title":"ok"}`))
	request.Header.Set("Content-Type", "application/json")
	body.Title = ""
	if err := decodeLimit(request, &body, 512); err != nil || body.Title != "ok" {
		t.Fatalf("normal body decode failed: %v %q", err, body.Title)
	}
}
