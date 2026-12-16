package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
)

func indexCompilationTestFile(t *testing.T, application *App, library, relative string, tags flactags.Tags, cover []byte) string {
	t.Helper()
	path := filepath.Join(library, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := flactags.WriteBytes(syntheticFLAC(t, false), tags)
	if err != nil {
		t.Fatal(err)
	}
	if len(cover) > 0 {
		body, err = flactags.EmbedFrontCover(body, cover)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(relative))
	requestID := "compilation-test-" + hex.EncodeToString(sum[:8])
	if added, err := audiorelease.IndexExisting(application.engine, audiorelease.Existing{
		RequestID: requestID, RootID: requestID + "-root", Track: 1,
		Path: path, Library: library, Format: "flac", SourceName: "reindex", MetadataOnly: true,
	}); err != nil || !added {
		t.Fatalf("index %s: added=%v err=%v", path, added, err)
	}
	return path
}

func TestPlaylistPresenceDoesNotLetCompilationSatisfyOriginalAlbumRow(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	indexCompilationTestFile(t, application, library,
		"群星/80、90网络歌曲/T.R.Y. - 不是因为寂寞才想你.flac",
		flactags.Tags{
			Artists: []string{"T.R.Y."}, AlbumArtist: "群星",
			Album: "80、90网络歌曲", Title: "不是因为寂寞才想你",
		}, nil)
	application.invalidatePlaylistLibraryCache()
	index := application.playlistLibrary()
	row := playlistTrack{
		Artist: "T.R.Y.", Album: "精彩TRY", Title: "不是因为寂寞才想你",
		Duration: "200", NeteaseSongID: 42,
	}
	if index.hasPlaylistRow(row) {
		t.Fatal("compilation copy wrongly satisfied a playlist row that names the original album")
	}
	explicitCompilation := row
	explicitCompilation.Album = "80、90网络歌曲"
	if !index.hasPlaylistRow(explicitCompilation) {
		t.Fatal("playlist row explicitly naming the compilation album was reported missing")
	}

	indexCompilationTestFile(t, application, library,
		"T.R.Y./精彩TRY/T.R.Y. - 不是因为寂寞才想你.flac",
		flactags.Tags{
			Artists: []string{"T.R.Y."}, AlbumArtist: "T.R.Y.",
			Album: "精彩TRY", Title: "不是因为寂寞才想你",
		}, nil)
	application.invalidatePlaylistLibraryCache()
	if !application.playlistLibrary().hasPlaylistRow(row) {
		t.Fatal("original album copy was not found after it entered the library")
	}
}

func TestCompilationFolderCoverWrittenOnceAndPreserved(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	firstCover := jpegBody()
	secondCover := solidJPEG(colorRGBA(20, 40, 180))
	compilationDir := filepath.Join(library, "群星", "80、90网络歌曲")
	first := indexCompilationTestFile(t, application, library,
		"群星/80、90网络歌曲/01 不是因为寂寞才想你.flac",
		flactags.Tags{
			Artists: []string{"T.R.Y."}, AlbumArtist: "群星",
			Album: "80、90网络歌曲", Title: "不是因为寂寞才想你",
		}, firstCover)
	indexCompilationTestFile(t, application, library,
		"群星/80、90网络歌曲/02 下一首.flac",
		flactags.Tags{
			Artists: []string{"Other Artist"}, AlbumArtist: "群星",
			Album: "80、90网络歌曲", Title: "下一首",
		}, secondCover)
	single := indexCompilationTestFile(t, application, library,
		"T.R.Y./精彩TRY/01 不是因为寂寞才想你.flac",
		flactags.Tags{
			Artists: []string{"T.R.Y."}, AlbumArtist: "T.R.Y.",
			Album: "精彩TRY", Title: "不是因为寂寞才想你",
		}, firstCover)

	application.ensureCompilationCoverForPath(first)
	coverPath := filepath.Join(compilationDir, "cover.jpg")
	written, err := os.ReadFile(coverPath)
	if err != nil {
		t.Fatalf("compilation cover.jpg not written: %v", err)
	}
	if !bytes.Equal(written, firstCover) {
		t.Fatal("compilation cover did not use the deterministic first track artwork")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(single), "cover.jpg")); err == nil {
		t.Fatal("a non-compilation single album received a folder-level compilation cover")
	}

	// 已有合法目录封面时不能被后续曲目的内嵌封面覆盖。
	application.ensureCompilationCoverForPath(filepath.Join(compilationDir, "02 下一首.flac"))
	again, err := os.ReadFile(coverPath)
	if err != nil || !bytes.Equal(again, firstCover) {
		t.Fatalf("existing compilation cover was replaced: err=%v", err)
	}

	// 自动扫描能在缺失时补齐。
	if err := os.Remove(coverPath); err != nil {
		t.Fatal(err)
	}
	application.ensureLibraryCompilationCovers(t.Context(), map[string][]string{
		compilationDir:       {first},
		filepath.Dir(single): {single},
	})
	rebuilt, err := os.ReadFile(coverPath)
	if err != nil || !bytes.Equal(rebuilt, firstCover) {
		t.Fatalf("automation scan did not rebuild missing compilation cover: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(single), "cover.jpg")); err == nil {
		t.Fatal("automation scan added folder cover to a non-compilation album")
	}
}

func colorRGBA(r, g, b uint8) color.RGBA {
	return color.RGBA{R: r, G: g, B: b, A: 255}
}

func qobuzDirectFakeServer(t *testing.T, audio []byte, tracks []map[string]any) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api.json/0.2/track/search":
			if r.Header.Get("X-User-Auth-Token") != "qobuz-valid-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": map[string]any{"items": tracks}})
		case "/api.json/0.2/track/getFileUrl":
			if r.Header.Get("X-User-Auth-Token") != "qobuz-valid-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"url":           srv.URL + "/media/qobuz.flac",
				"format_id":     27,
				"bit_depth":     24,
				"sampling_rate": 96.0,
				"mime_type":     "audio/flac",
				"sample":        false,
			})
		case "/media/qobuz.flac":
			w.Header().Set("Content-Type", "audio/flac")
			_, _ = w.Write(audio)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func setupQobuzDirectTest(t *testing.T) (*App, []byte) {
	t.Helper()
	vaultKey(t)
	application := newApp(t)
	audio := append(syntheticFLAC(t, false), bytes.Repeat([]byte{0xcd}, 2048)...)
	tracks := []map[string]any{
		{
			"id": 329362612, "title": "Wake Me Up", "duration": 247,
			"maximum_bit_depth": 24, "maximum_sampling_rate": 96.0,
			"streamable": true, "hires_streamable": true,
			"performer": map[string]any{"name": "Tim Bergling"},
			"album": map[string]any{
				"id": "alb-true", "title": "True",
				"artist": map[string]any{"name": "Avicii"},
			},
		},
	}
	srv := qobuzDirectFakeServer(t, audio, tracks)
	application.qobuzClient = qobuz.NewClient(qobuz.Config{
		WebBaseURL: srv.URL,
		APIBaseURL: srv.URL + "/api.json/0.2",
		HTTPClient: srv.Client(),
		AppID:      "798273057",
		AppSecrets: []string{"test-qobuz-secret-123456"},
		Now:        func() time.Time { return time.Unix(1796400000, 0) },
	})
	rec := postCode(t, application, "/v1/settings/streaming/qobuz", map[string]any{
		"enabled":         true,
		"user_auth_token": "qobuz-valid-token",
		"user_id":         "16136588",
		"max_format_id":   27,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save qobuz settings failed: %d %s", rec.Code, rec.Body.String())
	}
	return application, audio
}

func directDownloadRequest(t *testing.T, application *App, method, target, user, password string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	} else {
		reader = bytes.NewReader(nil)
	}
	request := httptest.NewRequest(method, target, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if user != "" || password != "" {
		request.SetBasicAuth(user, password)
	}
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	return recorder
}

func TestQobuzDirectDownloadBasicAuthAcceptsAnyUsername(t *testing.T) {
	application, audio := setupQobuzDirectTest(t)

	for _, user := range []string{"musicops", "anyuser", "curl"} {
		rec := directDownloadRequest(t, application, http.MethodGet,
			"/v1/qobuz/direct-download?track_id=329362612&format_id=27", user, "test-password-16b", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("user %q rejected: %d %s", user, rec.Code, rec.Body.String())
		}
		if !bytes.Equal(rec.Body.Bytes(), audio) {
			t.Fatalf("user %q did not receive the Qobuz audio bytes", user)
		}
		if got := rec.Header().Get("X-MusicOps-Bit-Depth"); got != "24" {
			t.Fatalf("bit depth header = %q", got)
		}
	}
	bad := directDownloadRequest(t, application, http.MethodGet,
		"/v1/qobuz/direct-download?track_id=329362612", "anyuser", "wrong-password", nil)
	if bad.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password returned %d, want 401", bad.Code)
	}
	missing := directDownloadRequest(t, application, http.MethodGet,
		"/v1/qobuz/direct-download?track_id=329362612", "", "", nil)
	if missing.Code != http.StatusUnauthorized {
		t.Fatalf("missing credentials returned %d, want 401", missing.Code)
	}
}

func TestQobuzDirectDownloadGETAndPOSTArtistAliases(t *testing.T) {
	application, audio := setupQobuzDirectTest(t)

	cases := []struct {
		name   string
		method string
		target string
		body   []byte
	}{
		{name: "GET query", method: http.MethodGet, target: "/v1/qobuz/direct-download?q=Avicii%20Wake%20Me%20Up"},
		{name: "GET artist title", method: http.MethodGet, target: "/v1/qobuz/direct-download?artist=Avicii&title=Wake%20Me%20Up&format_id=27"},
		{name: "GET artist title with alias", method: http.MethodGet, target: "/v1/qobuz/direct-download?artist=Tim%20Bergling&title=Wake%20Me%20Up"},
		{
			name:   "POST JSON",
			method: http.MethodPost,
			target: "/v1/qobuz/direct-download",
			body:   []byte(`{"artist":"Avicii","title":"Wake Me Up","format_id":27}`),
		},
		{
			name:   "POST query",
			method: http.MethodPost,
			target: "/v1/qobuz/direct-download",
			body:   []byte(`{"q":"Avicii Wake Me Up","format_id":27}`),
		},
	}
	for _, tc := range cases {
		rec := directDownloadRequest(t, application, tc.method, tc.target, "anyuser", "test-password-16b", tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s failed: %d %s", tc.name, rec.Code, rec.Body.String())
		}
		if !bytes.Equal(rec.Body.Bytes(), audio) {
			t.Fatalf("%s returned unexpected audio payload", tc.name)
		}
		if disposition := rec.Header().Get("Content-Disposition"); !strings.Contains(disposition, "filename*=UTF-8''") {
			t.Fatalf("%s missing UTF-8 Content-Disposition: %q", tc.name, disposition)
		}
	}

	notFound := directDownloadRequest(t, application, http.MethodPost, "/v1/qobuz/direct-download", "anyuser", "test-password-16b",
		[]byte(`{"artist":"Nobody At All","title":"Completely Different Song"}`))
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("unmatched explicit title returned %d, want 404", notFound.Code)
	}
	// Qobuz 只登记艺人本名时，严格匹配失败后允许按唯一标题回落。
	relaxed := directDownloadRequest(t, application, http.MethodPost, "/v1/qobuz/direct-download", "anyuser", "test-password-16b",
		[]byte(`{"artist":"Avicii","title":"Wake Me Up"}`))
	if relaxed.Code != http.StatusOK {
		t.Fatalf("relaxed title match returned %d: %s", relaxed.Code, relaxed.Body.String())
	}
}
