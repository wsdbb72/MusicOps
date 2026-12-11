package app

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/roon"
)

func TestHasVolumeRangeAcceptsDBOutputs(t *testing.T) {
	cases := []struct {
		name   string
		volume *roon.Volume
		want   bool
	}{
		{"absent", nil, false},
		{"percent", &roon.Volume{Type: "number", Min: 0, Max: 100}, true},
		{"db", &roon.Volume{Type: "db", Min: -80, Max: 0}, true},
		{"fixed", &roon.Volume{Type: "number", Min: 0, Max: 0}, false},
		{"inverted", &roon.Volume{Type: "number", Min: 100, Max: 0}, false},
	}
	for _, tc := range cases {
		if got := hasVolumeRange(tc.volume); got != tc.want {
			t.Fatalf("%s: hasVolumeRange = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRFC5987EncodeAndUTF8SafeFilename(t *testing.T) {
	got := rfc5987Encode("中文 (1).flac")
	want := "%E4%B8%AD%E6%96%87%20%281%29.flac"
	if got != want {
		t.Fatalf("rfc5987Encode = %q, want %q", got, want)
	}
	if strings.ContainsAny(got, " \"();,") {
		t.Fatalf("encoded value still has characters RFC 5987 requires escaped: %q", got)
	}

	long := strings.Repeat("中", 60) + ".flac"
	name := sanitizeDownloadFilename(long)
	if !utf8.ValidString(name) {
		t.Fatalf("sanitized name is not valid UTF-8: %q", name)
	}
	if len(name) > 160 {
		t.Fatalf("sanitized name is not truncated: %d bytes", len(name))
	}
	if short := sanitizeDownloadFilename("Artist - Title"); short != "Artist - Title" {
		t.Fatalf("normal name changed: %q", short)
	}
}

func multipartBody(t *testing.T, payload []byte) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "list.m3u")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, writer.FormDataContentType()
}

func TestReadPlaylistUploadRejectsOversizedMultipart(t *testing.T) {
	body, contentType := multipartBody(t, bytes.Repeat([]byte("a"), maxPlaylistBytes+1024))
	req := httptest.NewRequest(http.MethodPost, "/v1/playlists", body)
	req.Header.Set("Content-Type", contentType)
	if _, _, _, err := readPlaylistUpload(req); err == nil || !strings.Contains(err.Error(), "20MB") {
		t.Fatalf("oversized multipart upload error = %v, want the 20MB limit", err)
	}

	body, contentType = multipartBody(t, []byte("#EXTM3U\nArtist - Title\n"))
	req = httptest.NewRequest(http.MethodPost, "/v1/playlists", body)
	req.Header.Set("Content-Type", contentType)
	data, name, _, err := readPlaylistUpload(req)
	if err != nil || name != "list" || !bytes.Contains(data, []byte("Artist - Title")) {
		t.Fatalf("normal upload = %q name=%q err=%v", data, name, err)
	}
}

func TestClampedIntervalHours(t *testing.T) {
	cases := []struct{ in, fallback, want int }{
		{0, 6, 6}, {-5, 6, 6}, {6, 24, 6}, {168, 6, 168}, {169, 6, 168}, {1 << 40, 24, 168},
	}
	for _, tc := range cases {
		if got := clampedIntervalHours(tc.in, tc.fallback); got != tc.want {
			t.Fatalf("clampedIntervalHours(%d, %d) = %d, want %d", tc.in, tc.fallback, got, tc.want)
		}
	}
}

func TestOversizedLyricsSidecarIsPreserved(t *testing.T) {
	dir := t.TempDir()
	audio := filepath.Join(dir, "01 Title.flac")
	if err := os.WriteFile(audio, []byte("fLaC"), 0o600); err != nil {
		t.Fatal(err)
	}
	big := lyricsSidecarPath(audio)
	if err := os.WriteFile(big, bytes.Repeat([]byte("a"), 4<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if !lyricsSidecarUsable(audio) {
		t.Fatal("an oversized existing sidecar was reported as missing lyrics")
	}
	if hasLyricsSidecar(audio) == false {
		t.Fatal("hasLyricsSidecar disagreed with lyricsSidecarUsable")
	}
}
