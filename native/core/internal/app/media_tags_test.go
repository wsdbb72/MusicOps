package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMediaTagsDiffPreview(t *testing.T) {
	application := newApp(t)
	root := application.libraryDir()
	dir := filepath.Join(root, "tag-artist", "tag-album")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "playback", "flac-16-44100.flac"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.flac"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	rel := "tag-artist/tag-album/sample.flac"

	parsed := post(t, application, "/v1/media/parse", map[string]any{"path": rel})
	observation, _ := parsed["observation"].(map[string]any)
	if observation == nil {
		t.Fatalf("unexpected parse response: %v", parsed)
	}
	currentTitle, _ := observation["title"].(string)

	body := post(t, application, "/v1/media/tags/diff", map[string]any{
		"path": rel,
		"desired": map[string]any{
			"title":         currentTitle,
			"artist":        "期望歌手",
			"year":          2024,
			"unknown_field": "ignored",
		},
	})
	if body["ok"] != true || body["changed"] != true {
		t.Fatalf("unexpected diff response: %v", body)
	}
	changes, _ := body["changes"].([]any)
	if len(changes) != 2 {
		t.Fatalf("expected 2 changes, got %v", changes)
	}
	first, _ := changes[0].(map[string]any)
	second, _ := changes[1].(map[string]any)
	if first["field"] != "artist" || first["after"] != "期望歌手" {
		t.Fatalf("unexpected first change: %v", first)
	}
	if second["field"] != "year" || second["after"] != "2024" {
		t.Fatalf("unexpected second change: %v", second)
	}
	unchanged, _ := body["unchanged"].([]any)
	if len(unchanged) != 1 || unchanged[0] != "title" {
		t.Fatalf("unexpected unchanged: %v", unchanged)
	}
	unknown, _ := body["unknown_fields"].([]any)
	if len(unknown) != 1 || unknown[0] != "unknown_field" {
		t.Fatalf("unexpected unknown_fields: %v", unknown)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/media/tags/diff", strings.NewReader(`{"path":"../escape.flac","desired":{"title":"x"}}`))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("escaping path must be rejected: %d %s", recorder.Code, recorder.Body.String())
	}
}
