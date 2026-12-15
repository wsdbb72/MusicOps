package app

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/musicbrainz"
)

func TestRunScrapeBatchAlignsFilesContractAndOnlyReleasesFailedPaths(t *testing.T) {
	application := newApp(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ws/2/release":
			if strings.Contains(r.URL.Query().Get("query"), "Missing Album") {
				_, _ = w.Write([]byte(`{"releases":[]}`))
				return
			}
			_, _ = w.Write([]byte(catalogCompletionSearch))
		case strings.HasPrefix(r.URL.Path, "/ws/2/release-group/"):
			w.WriteHeader(http.StatusNotFound)
		case strings.HasPrefix(r.URL.Path, "/ws/2/release/"):
			_, _ = w.Write([]byte(catalogCompletionDetail))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := musicbrainz.NewClient()
	client.BaseURL = server.URL
	client.HTTPClient = server.Client()
	client.Now = (&catalogFakeClock{t: time.Unix(1_800_000_000, 0)}).Now
	withCatalogClient(t, client)

	goodPath, _ := writeScrapeFLAC(t, application, "good.flac", 240.25, flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, AlbumArtist: "Some Artist", Album: "First Album", TrackNumber: 1,
	})
	badPath, _ := writeScrapeFLAC(t, application, "bad.flac", 200, flactags.Tags{
		Title: "Missing Song", Artists: []string{"Missing Artist"}, AlbumArtist: "Missing Artist", Album: "Missing Album", TrackNumber: 1,
	})
	counts, err := application.runScrapeBatch(context.Background(), []string{goodPath, badPath}, false)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Written != 1 || counts.Failed != 1 {
		t.Fatalf("counts=%+v", counts)
	}
	if len(counts.FailedPaths) != 1 || counts.FailedPaths[0] != badPath {
		t.Fatalf("failed paths=%v want [%s]", counts.FailedPaths, badPath)
	}
}

func TestWriteScrapeArtworkSidecarsHonorsLyricsLock(t *testing.T) {
	application := newApp(t)
	dir := filepath.Join(application.Dir, "incoming", "locked")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "song.flac")
	if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := application.updateGuards(func(doc *guardDocument) error {
		doc.Albums[guardKey(dir)] = albumGuard{Dir: dir, Fields: []string{"lyrics"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lyrics, cover, err := application.writeScrapeArtworkSidecars(path, scrapeArtworkData{
		Lyrics: "[00:01.00]fetched", Cover: jpegBody(),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if lyrics || !cover {
		t.Fatalf("lyrics=%v cover=%v", lyrics, cover)
	}
	if hasLyricsSidecar(path) {
		t.Fatal("lyrics lock was not applied to automatic sidecar writer")
	}
	if !validCoverSidecar(strings.TrimSuffix(path, filepath.Ext(path)) + ".jpg") {
		t.Fatal("cover sidecar was not written")
	}
}

func completeFlacTags() flactags.Tags {
	return flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, AlbumArtist: "Some Artist",
		Album: "First Album", TrackNumber: 1, Date: "2019-01-02", Genre: "Ambient",
	}
}

func TestScrapeBatchCoverOnlySidecarModeRefusesHardlink(t *testing.T) {
	application := newApp(t)
	catalog := newFakeCompletionCatalog(t, catalogCompletionDetail, "")
	path, full := writeScrapeFLAC(t, application, "hardlink-sidecar.flac", 240.25, completeFlacTags())
	service, _ := lrcAPIFake(t, "", jpegBody(), "", "")
	saveLyricsService(t, application, service.URL, "", "")
	alias := full + ".alias.flac"
	if err := os.Link(full, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	before, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	code, decoded := scrapePost(t, application, map[string]any{
		"paths": []string{path}, "catalog_base_url": catalog.server.URL, "with_artwork": true,
	})
	if code != http.StatusOK || decoded["failed"] != float64(1) {
		t.Fatal(code, decoded)
	}
	files, _ := decoded["files"].([]any)
	row, _ := files[0].(map[string]any)
	if row["code"] != "HARDLINK_EDIT_FORBIDDEN" {
		t.Fatalf("row=%v", row)
	}
	after, err := os.ReadFile(full)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("hardlinked audio was modified by sidecar-mode cover embed", err)
	}
	info, err := os.Stat(full)
	if err != nil {
		t.Fatal(err)
	}
	aliasInfo, err := os.Stat(alias)
	if err != nil || !os.SameFile(info, aliasInfo) {
		t.Fatal("hard link was split", err)
	}
}

func TestCompleteMetadataCoverOnlySidecarModeRefusesHardlink(t *testing.T) {
	application := newApp(t)
	catalog := newFakeCompletionCatalog(t, catalogCompletionDetail, "")
	apiPath, full := writeTaggedFLAC(t, application, "hardlink-meta.flac", completeFlacTags())
	service, _ := lrcAPIFake(t, "", jpegBody(), "", "")
	saveLyricsService(t, application, service.URL, "", "")
	alias := full + ".alias.flac"
	if err := os.Link(full, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	before, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	code, decoded := mediaPost(t, application, "/v1/library/metadata", map[string]any{
		"path": apiPath, "artist": "Some Artist", "album": "First Album", "title": "Opening",
		"catalog_base_url": catalog.server.URL,
	})
	if code != http.StatusConflict || decoded["code"] != "HARDLINK_EDIT_FORBIDDEN" {
		t.Fatalf("code=%d body=%v", code, decoded)
	}
	after, err := os.ReadFile(full)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("hardlinked audio was modified by sidecar-mode cover embed", err)
	}
	info, err := os.Stat(full)
	if err != nil {
		t.Fatal(err)
	}
	aliasInfo, err := os.Stat(alias)
	if err != nil || !os.SameFile(info, aliasInfo) {
		t.Fatal("hard link was split", err)
	}
}

func TestAutomationRecognizesFolderLevelCover(t *testing.T) {
	application := newApp(t)
	_, full := writeScrapeFLAC(t, application, "folder-cover.flac", 2, flactags.Tags{
		Title: "Song", Artists: []string{"Artist"}, AlbumArtist: "Artist", Album: "Album", TrackNumber: 1,
		Date: "2026", Genre: "Pop",
	})
	if err := writeLyricsSidecar(full, "[00:01.00]lyrics"); err != nil {
		t.Fatal(err)
	}
	if !maintenanceMissingSidecars(full) {
		t.Fatal("missing cover should be detected before folder cover exists")
	}
	cover := filepath.Join(filepath.Dir(full), "Cover.jpg")
	if err := os.WriteFile(cover, jpegBody(), 0o600); err != nil {
		t.Fatal(err)
	}
	if maintenanceMissingSidecars(full) {
		t.Fatal("valid folder-level Cover.jpg was treated as missing")
	}
	if maintenanceMissingArtwork(full, &flactags.Tags{HasFrontCover: false, Raw: map[string][]string{"LYRICS": {"[00:01.00]lyrics"}}}) {
		t.Fatal("expected folder cover to satisfy artwork check when embedded lyrics present")
	}
}

func TestSingleQuestionMarkArtistIsGarbage(t *testing.T) {
	for _, value := range []string{"?", "？", "???"} {
		if !isGarbageTagValue("ARTIST", value) || !isGarbageTagValue("ALBUMARTIST", value) {
			t.Fatalf("artist garbage %q not detected", value)
		}
	}
	if isGarbageTagValue("TITLE", "?") {
		t.Fatal("legitimate single-question song title must stay allowed")
	}
	if isGarbageTagValue("ALBUM", "?") || isGarbageTagValue("ALBUM", "？") {
		t.Fatal("legitimate question-mark album titles must stay allowed")
	}
}
