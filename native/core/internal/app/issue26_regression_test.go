package app

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

func TestIssue26_N1_StreamValidationFailsClosedWithoutFFmpeg(t *testing.T) {
	prevLook := streamAudioFFmpegLookPath
	prevDecoder := streamAudioDecoder
	streamAudioFFmpegLookPath = func(string) (string, error) { return "", errors.New("not found") }
	streamAudioDecoder = nil
	t.Cleanup(func() {
		streamAudioFFmpegLookPath = prevLook
		streamAudioDecoder = prevDecoder
	})
	good := append([]byte(nil), syntheticFLAC(t, false)...)
	for len(good) < 1200 {
		good = append(good, 0)
	}
	err := validStreamAudio(good, "", "", 0)
	if err == nil || !strings.Contains(err.Error(), "ffmpeg") {
		t.Fatalf("expected fail-closed missing ffmpeg error, got %v", err)
	}
}

func saveLyricsServiceMode(t *testing.T, application *App, base, mode string) {
	t.Helper()
	body := map[string]any{
		"base_url": base, "lyrics_path": "/lyrics", "candidates_path": "/jsonapi",
		"cover_path": "/cover", "auth_header": "", "write_mode": mode,
	}
	if recorder := postCode(t, application, "/v1/settings/lyrics", body); recorder.Code != http.StatusOK {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
}

func TestIssue26_N2_AutomationEmbeddedModeDoesNotKeepSidecarJPG(t *testing.T) {
	application := newApp(t)
	cover := jpegBody()
	server, _ := lrcAPIFake(t, "[00:01.00]auto lyrics", cover, "", "")
	saveLyricsServiceMode(t, application, server.URL, "embedded")
	_, full := writeScrapeFLAC(t, application, "embedded-mode.flac", 2, flactags.Tags{
		Title: "Song", Artists: []string{"Artist"}, AlbumArtist: "Artist", Album: "Album",
		TrackNumber: 1, Date: "2026", Genre: "Pop",
	})
	coverPath := strings.TrimSuffix(full, filepath.Ext(full)) + ".jpg"
	if err := os.WriteFile(coverPath, jpegBody(), 0o600); err != nil {
		t.Fatal(err)
	}
	wrote, err := application.writeAutomationArtworkMode(context.Background(), full, false)
	if err != nil || !wrote {
		t.Fatalf("wrote=%v err=%v", wrote, err)
	}
	if _, err := os.Stat(coverPath); !os.IsNotExist(err) {
		t.Fatalf("embedded mode left sidecar jpg: err=%v", err)
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(flactags.FrontCover(raw), cover) {
		t.Fatal("embedded mode did not embed front cover")
	}
	if !hasLyricsSidecar(full) {
		t.Fatal("lyrics sidecar was not written")
	}
}

func TestIssue26_N3_AutomationRollsBackSidecarsWhenEmbedFails(t *testing.T) {
	application := newApp(t)
	cover := jpegBody()
	server, _ := lrcAPIFake(t, "[00:01.00]auto lyrics", cover, "", "")
	saveLyricsService(t, application, server.URL, "", "")
	_, full := writeScrapeFLAC(t, application, "rollback-embed.flac", 2, flactags.Tags{
		Title: "Song", Artists: []string{"Artist"}, AlbumArtist: "Artist", Album: "Album",
		TrackNumber: 1, Date: "2026", Genre: "Pop",
	})
	beforeAudio, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	prevEmbed := automationEmbedCover
	automationEmbedCover = func(string, []byte) (bool, error) {
		return false, errors.New("simulated embed failure")
	}
	t.Cleanup(func() { automationEmbedCover = prevEmbed })

	wrote, err := application.writeAutomationArtworkMode(context.Background(), full, false)
	if err == nil || wrote {
		t.Fatalf("expected failure, got wrote=%v err=%v", wrote, err)
	}
	afterAudio, _ := os.ReadFile(full)
	if !bytes.Equal(beforeAudio, afterAudio) {
		t.Fatal("audio changed despite embed failure")
	}
	if hasLyricsSidecar(full) {
		t.Fatal("lyrics sidecar left behind after rollback")
	}
	coverPath := strings.TrimSuffix(full, filepath.Ext(full)) + ".jpg"
	if _, err := os.Stat(coverPath); !os.IsNotExist(err) {
		t.Fatalf("cover sidecar left behind after rollback: err=%v", err)
	}
}

func TestIssue26_R3_ExistingLyricsSidecarIsNotOverwrittenWithoutOverwrite(t *testing.T) {
	application := newApp(t)
	fake := newFakeCompletionCatalog(t, catalogCompletionDetail, "")
	apiPath, full := writeTaggedFLAC(t, application, "keep-lyrics.flac", flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", TrackNumber: 1,
	})
	lyricsServer, _ := lrcAPIFake(t, "[00:02.00] catalog lyrics", nil, "", "")
	saveLyricsService(t, application, lyricsServer.URL, "", "")
	lyricsPath := lyricsSidecarPath(full)
	userLyrics := []byte("[00:01.00] user lyrics\n")
	if err := os.WriteFile(lyricsPath, userLyrics, 0o600); err != nil {
		t.Fatal(err)
	}
	code, decoded := mediaPost(t, application, "/v1/library/metadata", map[string]any{
		"path": apiPath, "artist": "Some Artist", "album": "First Album", "title": "Opening",
		"catalog_base_url": fake.server.URL,
	})
	if code != http.StatusOK || decoded["written"] != true {
		t.Fatal(code, decoded)
	}
	if decoded["lyrics_sidecar"] != false {
		t.Fatalf("lyrics_sidecar should be false, got %v", decoded["lyrics_sidecar"])
	}
	got, err := os.ReadFile(lyricsPath)
	if err != nil || !bytes.Equal(got, userLyrics) {
		t.Fatalf("existing user lyrics sidecar was overwritten: %q err=%v", got, err)
	}
	tags := readTags(t, full)
	if firstTagValue(tags.Raw, "LYRICS") == "" {
		t.Fatal("missing embedded LYRICS tag should still be filled")
	}
}
