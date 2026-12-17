package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMediaFingerprint(t *testing.T) {
	application := newApp(t)
	root := application.libraryDir()
	dir := filepath.Join(root, "fp-artist", "fp-album")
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
	rel := "fp-artist/fp-album/sample.flac"
	body := post(t, application, "/v1/media/fingerprint", map[string]any{"path": rel})
	fp, _ := body["fingerprint"].(string)
	if body["ok"] != true || fp == "" || !strings.Contains(fp, ":") {
		t.Fatalf("unexpected fingerprint response: %v", body)
	}
	if body["algorithm"] == "" {
		t.Fatalf("missing algorithm: %v", body)
	}

	batch := post(t, application, "/v1/media/fingerprint", map[string]any{"paths": []string{rel, rel}})
	items, _ := batch["items"].([]any)
	if batch["ok"] != true || len(items) != 2 {
		t.Fatalf("unexpected batch fingerprint response: %v", batch)
	}
	if first, _ := items[0].(map[string]any); first["fingerprint"] != fp {
		t.Fatalf("batch fingerprint mismatch: %v", first)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/media/fingerprint", strings.NewReader(`{"path":"../escape.flac"}`))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("escaping path must be rejected: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestMediaMetadataNormalize(t *testing.T) {
	application := newApp(t)
	body := post(t, application, "/v1/media/metadata/normalize", map[string]any{
		"title":        "Symphony No. 9 in D minor, Op. 125",
		"artist":       "周杰伦 feat. 方文山 / 温岚",
		"album":        "范特西 - Single",
		"album_artist": "群星",
		"album_types":  []string{"single", "Compilation"},
		"genres":       []string{"Pop; Classical、Pop"},
	})
	if body["ok"] != true {
		t.Fatalf("unexpected normalize response: %v", body)
	}
	artists, _ := body["canonical_artists"].([]any)
	if len(artists) < 2 {
		t.Fatalf("expected split artists: %v", body)
	}
	if body["compilation_placeholder"] != true {
		t.Fatalf("expected compilation placeholder: %v", body)
	}
	if body["album_display"] != "范特西" {
		t.Fatalf("unexpected album display: %v", body)
	}
	if body["album_types_valid"] != true {
		t.Fatalf("expected valid album types: %v", body)
	}
	types, _ := body["album_types"].([]any)
	if len(types) != 2 || types[0] != "Single" {
		t.Fatalf("unexpected album types: %v", body)
	}
	genres, _ := body["genres"].([]any)
	if len(genres) != 2 {
		t.Fatalf("unexpected genres: %v", body)
	}
	if body["classical_genre"] != true {
		t.Fatalf("expected classical genre flag: %v", body)
	}
	catalogs, _ := body["classical_catalogs"].([]any)
	if len(catalogs) == 0 {
		t.Fatalf("expected classical catalog detection: %v", body)
	}
	featured, ok := body["title_featured_artists"].([]any)
	if !ok || len(featured) != 0 {
		t.Fatalf("unexpected title_featured_artists: %v", body)
	}
}

func TestMediaTitlesCompare(t *testing.T) {
	application := newApp(t)
	body := post(t, application, "/v1/media/titles/compare", map[string]any{
		"expected_title":  "NIGHT DANCER",
		"candidate_title": "NIGHT DANCER (粤语版)",
	})
	if body["ok"] != true || body["title_conflict"] != true || body["title_equal"] != false {
		t.Fatalf("unexpected conflict response: %v", body)
	}
	tokens, _ := body["candidate_tokens"].([]any)
	if len(tokens) != 1 || tokens[0] != "lang-yue" {
		t.Fatalf("unexpected candidate tokens: %v", body)
	}

	body = post(t, application, "/v1/media/titles/compare", map[string]any{
		"expected_title":  "NIGHT DANCER",
		"candidate_title": "NIGHT DANCER (Live)",
		"candidate_album": "NIGHT DANCER (粤语版)",
	})
	if body["album_conflict"] != true {
		t.Fatalf("expected album conflict: %v", body)
	}

	body = post(t, application, "/v1/media/titles/compare", map[string]any{
		"expected_title":  "晴天",
		"candidate_title": "晴天",
		"candidate_album": "叶惠美",
	})
	if body["title_conflict"] != false || body["album_conflict"] != false {
		t.Fatalf("expected no conflict: %v", body)
	}
}
