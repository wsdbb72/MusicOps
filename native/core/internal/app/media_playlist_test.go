package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMediaPlaylistDraft(t *testing.T) {
	application := newApp(t)
	root := application.libraryDir()
	dir := filepath.Join(root, "pl-artist", "pl-album")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.flac", "b.flac"} {
		raw, err := os.ReadFile(filepath.Join("..", "testdata", "playback", "flac-16-44100.flac"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	body := post(t, application, "/v1/media/playlists/draft", map[string]any{
		"id": "draft-1", "title": "测试歌单",
		"paths": []string{"pl-artist/pl-album/a.flac", "pl-artist/pl-album/b.flac", "pl-artist/pl-album/a.flac"},
	})
	draft, _ := body["draft"].(map[string]any)
	if body["ok"] != true || draft == nil {
		t.Fatalf("unexpected draft response: %v", body)
	}
	if draft["track_count"] != float64(2) {
		t.Fatalf("unexpected track_count: %v", draft)
	}
	duplicates, _ := draft["duplicates"].([]any)
	if len(duplicates) != 1 {
		t.Fatalf("unexpected duplicates: %v", draft)
	}
	if duration, _ := draft["duration_seconds"].(float64); duration <= 0 {
		t.Fatalf("duration should be positive: %v", draft)
	}

	// 缺失文件整次拒绝并返回清单。
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/media/playlists/draft", strings.NewReader(`{"paths":["pl-artist/pl-album/a.flac","pl-artist/pl-album/missing.flac"]}`))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnprocessableEntity || !strings.Contains(recorder.Body.String(), "missing.flac") {
		t.Fatalf("missing file should be 422: %d %s", recorder.Code, recorder.Body.String())
	}
	// 越界路径在解析前拒绝。
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/v1/media/playlists/draft", strings.NewReader(`{"paths":["../escape.flac"]}`))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("escaping path must be 400: %d %s", recorder.Code, recorder.Body.String())
	}
}
