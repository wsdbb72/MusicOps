package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

// neteaseFake serves the three calls the built-in source makes: search, URL
// resolution and the media file. kind is what the URL call reports.
// catalogDurationMS keeps the fake catalogue row physically consistent with
// the supplied audio, so the download-time duration reconciliation is exercised
// with realistic evidence instead of being bypassed by the fixture.
func neteaseFake(t *testing.T, kind string, audio []byte) *httptest.Server {
	return neteaseFakeCatalogDuration(t, kind, audio, 200000)
}

func neteaseFakeCatalogDuration(t *testing.T, kind string, audio []byte, catalogDurationMS int) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	var server *httptest.Server
	mux.HandleFunc("/api/search/get/web", func(w http.ResponseWriter, r *http.Request) {
		payload := map[string]any{"code": 200, "result": map[string]any{"songs": []map[string]any{
			{"id": 42, "name": "夏恋慕", "duration": catalogDurationMS, "album": map[string]any{"name": "夏恋慕"},
				"artists": []map[string]any{{"name": "kobasolo"}, {"name": "春茶"}}},
			{"id": 43, "name": "别的歌", "duration": 100000, "album": map[string]any{"name": "别的"},
				"artists": []map[string]any{{"name": "别人"}}},
		}}}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	})
	mux.HandleFunc("/api/song/enhance/player/url/v1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{
			{"id": 42, "url": server.URL + "/media/42.flac", "type": kind, "code": 200, "level": "lossless"},
		}})
	})
	mux.HandleFunc("/api/song/enhance/player/url", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{
			{"id": 42, "url": "", "type": kind, "code": 200},
		}})
	})
	mux.HandleFunc("/media/42.flac", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/flac")
		_, _ = w.Write(audio)
	})
	server = httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// saveNeteaseTestCookie stores a Cookie-Editor export for music.163.com.
func saveNeteaseTestCookie(t *testing.T, application *App) {
	t.Helper()
	export := `[{"name":"MUSIC_U","value":"test-session","domain":"music.163.com","path":"/","secure":true,"httpOnly":true,"sameSite":"unspecified","hostOnly":true}]`
	recorder := postCode(t, application, "/v1/settings/streaming/netease", map[string]any{"cookie_json": export})
	if recorder.Code != http.StatusOK {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
	if application.neteaseCookie() == "" {
		t.Fatal("the cookie was not stored")
	}
}

// The built-in source searches, resolves a lossless URL, keeps the FLAC and
// writes the identity the search confirmed.
func TestNeteaseStreamKeepsLosslessAudio(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	saveNeteaseTestCookie(t, application)
	// The fixture is a header-only FLAC; a real file is larger than the
	// 1024-byte sanity floor the download check applies.
	audio := append(syntheticFLAC(t, false), bytes.Repeat([]byte{0xaa}, 4096)...)
	server := neteaseFake(t, "flac", audio)
	application.neteaseBases = map[string]string{"api": server.URL}
	path, note, class, handled := application.tryNeteaseStream(context.Background(), SearchPlan{
		RootJobID: "root-1", Query: "夏恋慕 kobasolo", ExpectedTitle: "夏恋慕", ExpectedArtist: "kobasolo",
	})
	if !handled || class != downloadpolicy.ClassDownload || path == "" {
		t.Fatal(handled, class, note)
	}
	if !strings.Contains(note, "无损") {
		t.Fatal(note)
	}
	body, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(body[:4]), "fLaC") {
		t.Fatal(err)
	}
	if realPath(t, filepath.Dir(path)) != realPath(t, filepath.Join(application.Dir, "incoming")) {
		t.Fatal(path)
	}
	tags := readTags(t, path)
	if tags.Title != "夏恋慕" || tags.Album != "夏恋慕" || len(fileArtistValues(tags)) != 2 || len(tags.Raw["ARTIST"]) != 1 {
		t.Fatalf("%q %q artist=%q artists=%v", tags.Title, tags.Album, tags.Raw["ARTIST"], fileArtistValues(tags))
	}
}

// A 320k mp3 is what an account without lossless permission gets. NetEase is
// the final fallback for a NetEase playlist, so the source is converted into
// the library's FLAC container and keeps explicit lossy provenance.
func TestNeteaseStreamConvertsLossyFallback(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	saveNeteaseTestCookie(t, application)
	mp3 := filepath.Join(t.TempDir(), "fallback.mp3")
	command := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-c:a", "libmp3lame", mp3)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate mp3: %v %s", err, output)
	}
	audio, err := os.ReadFile(mp3)
	if err != nil {
		t.Fatal(err)
	}
	server := neteaseFakeCatalogDuration(t, "mp3", audio, 1000)
	application.neteaseBases = map[string]string{"api": server.URL}
	path, note, class, handled := application.tryNeteaseStream(context.Background(), SearchPlan{
		RootJobID: "root-2", ExpectedTitle: "夏恋慕", ExpectedArtist: "kobasolo",
	})
	if !handled || path == "" || class != downloadpolicy.ClassDownload || !strings.Contains(note, "有损") || !strings.Contains(note, "转换") {
		t.Fatal(handled, path, class, note)
	}
	body, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(body[:4]), "fLaC") {
		t.Fatal(err)
	}
	if !strings.Contains(filepath.Base(path), "lossy-") {
		t.Fatalf("lossy provenance missing from %s", path)
	}
	tags := readTags(t, path)
	if tags.Title != "夏恋慕" || tags.Album != "夏恋慕" || len(fileArtistValues(tags)) != 2 || len(tags.Raw["ARTIST"]) != 1 {
		t.Fatalf("%q %q artist=%q artists=%v", tags.Title, tags.Album, tags.Raw["ARTIST"], fileArtistValues(tags))
	}
	if comment := strings.Join(tags.Raw["COMMENT"], "\n"); !strings.Contains(comment, "source=netease-lossy") {
		t.Fatalf("lossy provenance tag missing: %q", comment)
	}
}

// Without a saved cookie the source is not "handled": the walk keeps the
// historical engine path instead of reporting a failure for an unconfigured
// source.
func TestNeteaseStreamWithoutCookieDefers(t *testing.T) {
	application := newApp(t)
	if _, _, _, handled := application.tryNeteaseStream(context.Background(), SearchPlan{ExpectedTitle: "x"}); handled {
		t.Fatal("an unconfigured source was handled")
	}
	view := getAuth(t, application, "/v1/settings/streaming/netease")
	if view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"saved":false`) {
		t.Fatal(view.Body.String())
	}
}

// The media URL comes from a remote document, so only NetEase's own hosts are
// fetched.
func TestNeteaseMediaHostAllowlist(t *testing.T) {
	application := newApp(t)
	for _, raw := range []string{
		"https://m701.music.126.net/a.flac", "http://music.163.com/a.flac", "https://p1.music.126.net/x",
	} {
		if !application.neteaseMediaAllowed(raw) {
			t.Fatal("rejected", raw)
		}
	}
	for _, raw := range []string{
		"https://evil.example/a.flac", "ftp://m701.music.126.net/a.flac",
		"https://music.163.com.evil.example/a.flac", "https://user:pw@music.163.com/a.flac",
	} {
		if application.neteaseMediaAllowed(raw) {
			t.Fatal("accepted", raw)
		}
	}
}

// Saving the cookie also records the playlist credential, so reading a
// playlist and falling back to a track share one paste.
func TestNeteaseCookieIsSharedWithPlaylists(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	saveNeteaseTestCookie(t, application)
	header, err := application.playlistCookie("netease", "music.163.com")
	if err != nil || !strings.Contains(header, "MUSIC_U=") {
		t.Fatal(header, err)
	}
	if dirContains(t, application.Dir, "test-session") {
		t.Fatal("the cookie was written to the state directory in plaintext")
	}
}

func TestNeteaseSearchAcceptsCurrentResponseWithoutCode(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	saveNeteaseTestCookie(t, application)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":{"songs":[{"id":42,"name":"Havana","duration":216896,"album":{"id":35829532,"name":"Havana"},"artists":[{"name":"Camila Cabello"},{"name":"Young Thug"}]}]}}`)
	}))
	defer server.Close()
	application.neteaseBases = map[string]string{"api": server.URL}
	song, err := application.neteaseSearchSong(context.Background(), SearchPlan{ExpectedTitle: "Havana", ExpectedArtist: "Camila Cabello;Young Thug"})
	if err != nil || song == nil || song.ID != 42 || song.AlbumID != 35829532 {
		t.Fatalf("song=%+v err=%v", song, err)
	}
}

func TestNeteaseURLForFallsBackToOfficialOuterRedirect(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	saveNeteaseTestCookie(t, application)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/song/enhance/player/url/v1", "/api/song/enhance/player/url":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{{"id": 42, "url": "", "code": 200}}})
		case "/song/media/outer/url":
			if r.URL.Query().Get("id") == "43.mp3" {
				http.Redirect(w, r, "http://music.163.com/404", http.StatusFound)
				return
			}
			http.Redirect(w, r, server.URL+"/media/42.mp3", http.StatusFound)
		case "/media/42.mp3":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("audio"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	application.neteaseBases = map[string]string{"api": server.URL}
	mediaURL, format, err := application.neteaseURLFor(context.Background(), &neteaseSong{ID: 42})
	if err != nil || format != "mp3" || mediaURL != server.URL+"/media/42.mp3" {
		t.Fatalf("mediaURL=%q format=%q err=%v", mediaURL, format, err)
	}
	mediaURL, _, err = application.neteaseURLFor(context.Background(), &neteaseSong{ID: 43})
	if err == nil || mediaURL != "" {
		t.Fatalf("a 404 outer redirect was accepted: mediaURL=%q err=%v", mediaURL, err)
	}
}

func TestNeteaseMediaURLAllowlistRejectsUntrustedHosts(t *testing.T) {
	application := &App{neteaseBases: map[string]string{"api": "http://127.0.0.1:12345"}}
	tests := []struct {
		raw  string
		want bool
	}{
		{raw: "http://m701.music.126.net/media.mp3", want: true},
		{raw: "https://music.163.com/song.mp3", want: true},
		{raw: "http://127.0.0.1:12345/media.mp3", want: true},
		{raw: "https://example.com/song.mp3"},
		{raw: "javascript:alert(1)"},
	}
	for _, test := range tests {
		target, err := url.Parse(test.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := application.neteaseMediaURLAllowed(target); got != test.want {
			t.Errorf("allowed(%q)=%v want %v", test.raw, got, test.want)
		}
	}
}

func TestStageNeteaseLossyPreservesExistingTagsAndEmbedsCover(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	saveNeteaseTestCookie(t, application)
	coverBytes := jpegBody()
	// 构造不含封面但自带 GENRE 与 LYRICS 的 FLAC（模拟音乐引擎下载或无封面 FLAC）。
	audio, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{
		Title: "Ordinary Track", Artists: []string{"Artist"}, Album: "Regular Album",
		Genre: "Acoustic",
		Raw: map[string][]string{
			"GENRE":   {"Acoustic"},
			"LYRICS":  {"[00:01.00]keep lyrics"},
			"COMMENT": {"原有的歌曲介绍"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	audio = append(audio, bytes.Repeat([]byte{0xbb}, 2048)...)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/song/enhance/player/url/v1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": []map[string]any{{"id": 888, "url": srv.URL + "/media/888.flac", "type": "flac", "code": 200}},
			})
		case "/media/888.flac":
			w.Header().Set("Content-Type", "audio/flac")
			_, _ = w.Write(audio)
		case "/cover.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(coverBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	application.neteaseBases = map[string]string{"api": srv.URL}

	pubTime := time.Date(2024, 5, 20, 0, 0, 0, 0, time.UTC).UnixMilli()
	path, note, class, handled := application.stageNeteaseSong(
		context.Background(),
		SearchPlan{RootJobID: "job-ne-regular"},
		&neteaseSong{
			ID: 888, Name: "Ordinary Track", Artists: []string{"Artist"}, Album: "Regular Album",
			AlbumID: 99, TrackNumber: 5, PublishTime: pubTime, CoverURL: srv.URL + "/cover.jpg",
		},
	)
	if !handled || class != downloadpolicy.ClassDownload || path == "" {
		t.Fatalf("stageNeteaseSong=(%q, %q, %q, %v)", path, note, class, handled)
	}
	tags := readTags(t, path)
	if firstTagValue(tags.Raw, "GENRE") != "Acoustic" || firstTagValue(tags.Raw, "LYRICS") != "[00:01.00]keep lyrics" {
		t.Fatalf("existing tags erased: %+v", tags.Raw)
	}
	if tags.TrackNumber != 5 || firstTagValue(tags.Raw, "DATE") != "2024-05-20" {
		t.Fatalf("missing backfilled track/date: track=%d date=%q", tags.TrackNumber, firstTagValue(tags.Raw, "DATE"))
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(flactags.FrontCover(rawBytes), coverBytes) {
		t.Fatalf("ordinary netease track cover not embedded: err=%v len=%d", err, len(flactags.FrontCover(rawBytes)))
	}

	// 验证 lossy 写入合并保留全部已有标签且仅将 source 标记置底。
	merged := mergedRawWithMusicOpsSource(path, "MusicOps source=netease-lossy")
	if err := flactags.Write(path, flactags.Tags{Raw: merged}); err != nil {
		t.Fatal(err)
	}
	afterLossy := readTags(t, path)
	if firstTagValue(afterLossy.Raw, "GENRE") != "Acoustic" || afterLossy.TrackNumber != 5 || firstTagValue(afterLossy.Raw, "DATE") != "2024-05-20" {
		t.Fatalf("merged lossy write lost existing tags: %+v", afterLossy.Raw)
	}
	if gotComment := firstTagValue(afterLossy.Raw, "COMMENT"); !strings.HasPrefix(gotComment, "原有的歌曲介绍\nMusicOps source=netease-lossy") {
		t.Fatalf("lossy comment order wrong: %q", gotComment)
	}
}
