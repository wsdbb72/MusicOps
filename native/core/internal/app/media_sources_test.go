package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/egress"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/acoustid"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/coverartarchive"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/lrclib"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/musicbrainz"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/wikidata"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/wikipedia"
)

func mediaTestOptions(baseURL string, t *testing.T) sources.Options {
	t.Helper()
	return sources.Options{
		BaseURL: baseURL, DataDirectory: t.TempDir(),
		NewClient: func(egress.Options) (*http.Client, error) { return http.DefaultClient, nil },
	}
}

func TestMediaSourcesListsDeclarations(t *testing.T) {
	application := newApp(t)
	recorder := getAuth(t, application, "/v1/media/sources")
	if recorder.Code != http.StatusOK {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
	var body struct {
		OK      bool `json:"ok"`
		Sources []struct {
			ID           string   `json:"id"`
			Capabilities []string `json:"capabilities"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.OK || len(body.Sources) < 6 {
		t.Fatalf("unexpected declarations: %s", recorder.Body.String())
	}
	seen := map[string]bool{}
	for _, source := range body.Sources {
		seen[source.ID] = true
	}
	for _, want := range []string{"musicbrainz", "lrclib", "coverartarchive", "wikidata", "wikipedia", "commons", "fanarttv", "theaudiodb"} {
		if !seen[want] {
			t.Fatalf("missing source declaration %q", want)
		}
	}
}

func TestMediaLyricsLookupExactAndSearch(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/get":
			if r.URL.Query().Get("track_name") != "晴天" || r.URL.Query().Get("artist_name") != "周杰伦" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 123, "trackName": "晴天", "artistName": "周杰伦", "albumName": "叶惠美",
				"duration": 269, "instrumental": false,
				"syncedLyrics": "[00:00.00]故事的小黄花", "plainLyrics": "故事的小黄花",
			})
		case "/api/search":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 456, "trackName": "晴天", "artistName": "周杰伦", "albumName": "叶惠美",
				"duration": 269, "instrumental": false, "syncedLyrics": "[00:00.00]故事的小黄花", "plainLyrics": "故事的小黄花",
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	application := newApp(t)
	application.mediaSourcesOverride = &mediaSources{lrclib: lrclib.New(mediaTestOptions(upstream.URL, t))}

	body := post(t, application, "/v1/media/lyrics", map[string]any{
		"title": "晴天", "artist": "周杰伦", "duration": 269,
	})
	if body["ok"] != true || body["exact"] == nil {
		t.Fatalf("exact lyrics lookup failed: %v", body)
	}
	exact, _ := body["exact"].(map[string]any)
	if exact["synced"] != "[00:00.00]故事的小黄花" {
		t.Fatalf("unexpected exact lyrics: %v", exact)
	}

	// No duration skips the exact endpoint and returns search candidates.
	body = post(t, application, "/v1/media/lyrics", map[string]any{"title": "晴天", "artist": "周杰伦"})
	candidates, _ := body["candidates"].([]any)
	if len(candidates) != 1 {
		t.Fatalf("expected one search candidate: %v", body)
	}
}

func TestMediaReleasesLookupAndDetail(t *testing.T) {
	const releaseID = "11111111-1111-4111-8111-111111111111"
	const artistID = "22222222-2222-4222-8222-222222222222"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		release := map[string]any{
			"id": releaseID, "title": "叶惠美", "date": "2003-07-31", "country": "TW", "status": "Official",
			"track-count": 11,
			"artist-credit": []map[string]any{{
				"name": "周杰伦", "joinphrase": "", "artist": map[string]any{"id": artistID, "name": "周杰伦"},
			}},
			"release-group": map[string]any{
				"id": "33333333-3333-4333-8333-333333333333", "title": "叶惠美", "primary-type": "Album",
			},
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/release/"):
			detail := map[string]any{}
			for k, v := range release {
				detail[k] = v
			}
			detail["media"] = []map[string]any{{
				"position": 1, "format": "CD", "track-count": 1,
				"tracks": []map[string]any{{
					"id": "44444444-4444-4444-8444-444444444444", "position": 1, "number": "1", "title": "晴天", "length": 269000,
					"artist-credit": release["artist-credit"],
					"recording":     map[string]any{"id": "55555555-5555-4555-8555-555555555555", "title": "晴天", "isrcs": []string{"TWK970300101"}},
				}},
			}}
			_ = json.NewEncoder(w).Encode(detail)
		case r.URL.Path == "/release":
			_ = json.NewEncoder(w).Encode(map[string]any{"releases": []map[string]any{release}, "count": 1, "offset": 0})
		case r.URL.Path == "/recording":
			_ = json.NewEncoder(w).Encode(map[string]any{"recordings": []map[string]any{{
				"id": "55555555-5555-4555-8555-555555555555", "title": "晴天", "length": 269000,
				"artist-credit": release["artist-credit"], "isrcs": []string{"TWK970300101"},
			}}, "count": 1, "offset": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	application := newApp(t)
	application.mediaSourcesOverride = &mediaSources{musicbrainz: musicbrainz.New(mediaTestOptions(upstream.URL, t))}

	body := post(t, application, "/v1/media/releases", map[string]any{"title": "叶惠美", "artist": "周杰伦", "recording": true})
	releases, _ := body["releases"].([]any)
	recordings, _ := body["recordings"].([]any)
	if len(releases) != 1 || len(recordings) != 1 {
		t.Fatalf("unexpected release lookup: %v", body)
	}
	first, _ := releases[0].(map[string]any)
	if first["id"] != releaseID || first["cover_url"] == "" {
		t.Fatalf("unexpected release view: %v", first)
	}

	body = post(t, application, "/v1/media/releases", map[string]any{"release_id": releaseID})
	release, _ := body["release"].(map[string]any)
	if release["title"] != "叶惠美" || release["media"] == nil {
		t.Fatalf("unexpected release detail: %v", body)
	}
}

func TestMediaCoversLookup(t *testing.T) {
	const releaseID = "11111111-1111-4111-8111-111111111111"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/release/"+releaseID+"/":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"release": "http://coverartarchive.org/release/" + releaseID,
				"images": []map[string]any{{
					"id": 12345, "types": []string{"Front"}, "front": true, "back": false,
					"image":      "http://coverartarchive.org/release/" + releaseID + "/12345.jpg",
					"thumbnails": map[string]string{"250": "http://coverartarchive.org/release/" + releaseID + "/12345-250.jpg"},
				}},
			})
		case strings.HasPrefix(r.URL.Path, "/release/"+releaseID+"/12345"):
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("\xff\xd8\xff\xe0FAKEJPEG"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	application := newApp(t)
	application.mediaSourcesOverride = &mediaSources{coverart: coverartarchive.New(coverartarchive.Options{
		BaseURL: upstream.URL, DataDirectory: t.TempDir(),
		NewClient: func(egress.Options) (*http.Client, error) { return http.DefaultClient, nil },
	})}
	body := post(t, application, "/v1/media/covers", map[string]any{"kind": "release", "id": releaseID, "fetch": true})
	covers, _ := body["covers"].([]any)
	if len(covers) != 1 || body["front"] == nil {
		t.Fatalf("unexpected covers response: %v", body)
	}
	front, _ := body["front"].(map[string]any)
	if front["content_type"] != "image/jpeg" || front["data_base64"] == "" {
		t.Fatalf("unexpected front cover: %v", front)
	}
}

func TestMediaArtistMediaLookup(t *testing.T) {
	const artistID = "22222222-2222-4222-8222-222222222222"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/w/api.php":
			if r.URL.Query().Get("action") != "wbgetentities" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"entities": map[string]any{"Q123": map[string]any{
				"id": "Q123",
				"claims": map[string]any{"P18": []map[string]any{{
					"rank": "preferred", "mainsnak": map[string]any{"datavalue": map[string]any{"value": "Artist portrait.jpg"}},
				}}},
				"sitelinks": map[string]any{
					"zhwiki": map[string]any{"title": "周杰伦"},
					"enwiki": map[string]any{"title": "Jay Chou"},
				},
			}}})
		case "/zh/api/rest_v1/page/summary/周杰伦":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title": "周杰伦", "lang": "zh",
				"extract": "周杰伦，台湾流行音乐歌手、词曲作家、唱片制作人。",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	options := mediaTestOptions(upstream.URL, t)
	application := newApp(t)
	application.mediaSourcesOverride = &mediaSources{
		wikidata:  wikidata.New(options),
		wikipedia: wikipedia.New(options),
	}
	body := post(t, application, "/v1/media/artist-media", map[string]any{"mbid": artistID, "wikidata_id": "Q123", "lang": "zh"})
	bio, _ := body["bio"].(map[string]any)
	if bio == nil || !strings.Contains(bio["text"].(string), "周杰伦") {
		t.Fatalf("unexpected artist media response: %v", body)
	}
	links, _ := body["links"].(map[string]any)
	if links["wikipedia_zh"] != "周杰伦" || links["commons_file"] != "Artist portrait.jpg" {
		t.Fatalf("unexpected artist links: %v", links)
	}
}

func TestMediaParseLibraryFile(t *testing.T) {
	application := newApp(t)
	root := application.libraryDir()
	if err := os.MkdirAll(filepath.Join(root, "test-artist", "test-album"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join("..", "testdata", "playback", "flac-16-44100.flac")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "test-artist", "test-album", "sample.flac"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	body := post(t, application, "/v1/media/parse", map[string]any{"path": "test-artist/test-album/sample.flac"})
	observation, _ := body["observation"].(map[string]any)
	if body["ok"] != true || observation == nil || observation["sample_rate"] == nil {
		t.Fatalf("unexpected parse response: %v", body)
	}
	if observation["codec"] == "" || observation["format"] == "" {
		t.Fatalf("missing format facts: %v", observation)
	}

	// Paths escaping the library root must be refused before any read.
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/media/parse", strings.NewReader(`{"path":"../escape.flac"}`))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("escaping path must be rejected: %d %s", recorder.Code, recorder.Body.String())
	}

	// A symlink inside the library pointing outside must also be rejected.
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.flac")
	if err := os.WriteFile(outside, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(root, "link-dir")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(linkDir, "escape.flac")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/v1/media/parse", strings.NewReader(`{"path":"link-dir/escape.flac"}`))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("symlink escape must be rejected: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestMediaAnalyzeRejectsEscapingPath(t *testing.T) {
	application := newApp(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/media/analyze", strings.NewReader(`{"path":"../../etc/passwd"}`))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("escaping path must be rejected: %d %s", recorder.Code, recorder.Body.String())
	}

	if runtime.GOOS == "windows" {
		return // Windows 构建暂不支持响度/静音分析后端，接口返回 503 unsupported_platform。
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return // ffmpeg is optional in the test environment; availability is reported as 503.
	}
	root := application.libraryDir()
	if err := os.MkdirAll(filepath.Join(root, "analysis"), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "playback", "wav-16-44100.wav"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "analysis", "tone.wav"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	body := post(t, application, "/v1/media/analyze", map[string]any{"path": "analysis/tone.wav"})
	if body["ok"] != true || body["integrated_lufs"] == nil {
		t.Fatalf("unexpected analysis response: %v", body)
	}
}

func TestMediaIdentifyAcoustID(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/lookup" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"results": []map[string]any{{
				"id": "acoustid-1", "score": 0.97,
				"recordings": []map[string]any{{
					"id": "55555555-5555-4555-8555-555555555555", "title": "晴天", "duration": 269,
					"artists":  []map[string]any{{"id": "22222222-2222-4222-8222-222222222222", "name": "周杰伦"}},
					"releases": []map[string]any{{"id": "11111111-1111-4111-8111-111111111111", "title": "叶惠美", "country": "TW"}},
				}},
			}},
		})
	}))
	defer upstream.Close()
	application := newApp(t)
	application.mediaSourcesOverride = &mediaSources{acoustid: acoustid.New(acoustid.Options{
		BaseURL: upstream.URL, DataDirectory: t.TempDir(),
		NewClient: func(egress.Options) (*http.Client, error) { return http.DefaultClient, nil },
		Keys: func(context.Context) (map[string]string, error) {
			return map[string]string{"application": "test-app", "user": "test-user"}, nil
		},
	})}
	body := post(t, application, "/v1/media/identify", map[string]any{
		"fingerprint": "AQADtEmi", "duration": 269,
	})
	matches, _ := body["matches"].([]any)
	if body["ok"] != true || len(matches) != 1 {
		t.Fatalf("unexpected identify response: %v", body)
	}
}

func TestMediaOrganizePreview(t *testing.T) {
	application := newApp(t)
	root := application.libraryDir()
	dir := filepath.Join(root, "organize-artist", "organize-album")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"flac-16-44100.flac", "flac-24-48000.flac"} {
		raw, err := os.ReadFile(filepath.Join("..", "testdata", "playback", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	body := post(t, application, "/v1/media/organize", map[string]any{
		"paths": []string{"organize-artist/organize-album/flac-16-44100.flac", "organize-artist/organize-album/flac-24-48000.flac"},
	})
	candidates, _ := body["candidates"].([]any)
	if body["ok"] != true || len(candidates) == 0 {
		t.Fatalf("unexpected organize response: %v", body)
	}
	first, _ := candidates[0].(map[string]any)
	if first["kind"] == nil || first["mediums"] == nil {
		t.Fatalf("missing organizer fields: %v", first)
	}
}

func TestMediaFieldsResolve(t *testing.T) {
	application := newApp(t)
	body := post(t, application, "/v1/media/fields/resolve", map[string]any{
		"object": map[string]any{
			"type":       "track",
			"scan_basis": map[string]any{"title": map[string]any{"tag": "扫描原文", "revision": 2}},
		},
		"candidates": []map[string]any{
			{"field": "title", "layer": "scan", "source": "scan", "value": "扫描标题"},
			{"field": "title", "layer": "manual", "source": "manual", "value": "人工标题"},
		},
	})
	rows, _ := body["rows"].([]any)
	if body["ok"] != true || len(rows) == 0 {
		t.Fatalf("unexpected fields resolve response: %v", body)
	}
	foundShown := false
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if row["field"] == "title" && row["shown"] == true && row["layer"] == "manual" && row["value"] == "人工标题" {
			foundShown = true
		}
	}
	if !foundShown {
		t.Fatalf("manual layer should be shown: %v", rows)
	}
}

func TestMediaCoversCacheArtwork(t *testing.T) {
	const releaseID = "11111111-1111-4111-8111-111111111111"
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 8, 6))); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/release/"+releaseID+"/":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"release": "http://coverartarchive.org/release/" + releaseID,
				"images": []map[string]any{{
					"id": 12345, "types": []string{"Front"}, "front": true,
					"image": "http://coverartarchive.org/release/" + releaseID + "/12345.png",
				}},
			})
		case strings.HasPrefix(r.URL.Path, "/release/"+releaseID+"/12345"):
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngData.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	application := newApp(t)
	application.mediaSourcesOverride = &mediaSources{coverart: coverartarchive.New(coverartarchive.Options{
		BaseURL: upstream.URL, DataDirectory: t.TempDir(),
		NewClient: func(egress.Options) (*http.Client, error) { return http.DefaultClient, nil },
	})}
	body := post(t, application, "/v1/media/covers", map[string]any{"kind": "release", "id": releaseID, "fetch": true, "cache": true})
	artworkURL, _ := body["artwork_url"].(string)
	if artworkURL == "" {
		t.Fatalf("missing artwork_url: %v", body)
	}
	front, _ := body["front"].(map[string]any)
	cache, _ := front["cache"].(map[string]any)
	if cache == nil || cache["width"] != float64(8) || cache["height"] != float64(6) || cache["mime_type"] != "image/png" {
		t.Fatalf("unexpected cache info: %v", front)
	}
	recorder := getAuth(t, application, artworkURL)
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "image/png" || !bytes.Equal(recorder.Body.Bytes(), pngData.Bytes()) {
		t.Fatalf("unexpected artwork GET: code=%d type=%s len=%d", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.Len())
	}
	etag := recorder.Header().Get("ETag")
	if etag == "" || !strings.Contains(recorder.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("missing cache headers: etag=%q cache=%q", etag, recorder.Header().Get("Cache-Control"))
	}
	conditional := httptest.NewRecorder()
	conditionalRequest := httptest.NewRequest(http.MethodGet, artworkURL, nil)
	conditionalRequest.SetBasicAuth("musicops", "test-password-16b")
	conditionalRequest.Header.Set("If-None-Match", etag)
	application.Handler().ServeHTTP(conditional, conditionalRequest)
	if conditional.Code != http.StatusNotModified || conditional.Body.Len() != 0 {
		t.Fatalf("conditional GET should return 304: %d len=%d", conditional.Code, conditional.Body.Len())
	}
	bad := getAuth(t, application, "/v1/media/artwork/..%2Fescape")
	if bad.Code != http.StatusBadRequest && bad.Code != http.StatusNotFound {
		t.Fatalf("unsafe artwork key must fail: %d", bad.Code)
	}
}
