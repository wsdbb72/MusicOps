package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

func TestInstrumentalLyricsGeneratedAsFixedTwoLines(t *testing.T) {
	application := newApp(t)
	got, cover, err := application.fetchArtworkContext(context.Background(), "", "", "Artist", "Album", "Song (Instrumental)")
	if err != nil || cover != nil {
		t.Fatalf("fetchArtworkContext err=%v cover=%d", err, len(cover))
	}
	if got != lrc.InstrumentalLyricsText {
		t.Fatalf("instrumental lyrics = %q", got)
	}
	if got != "纯音乐,敬请欣赏\n- Presented by : MusicOps -" {
		t.Fatalf("unexpected instrumental template: %q", got)
	}
}

func TestInstrumentalLyricsFromLRCLIBInstrumentalFlag(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"trackName": "No Lyrics Song", "artistName": "Artist", "albumName": "Album",
			"instrumental": true, "syncedLyrics": "", "plainLyrics": "",
		}})
	}))
	defer upstream.Close()
	application := newApp(t)
	application.lyricsFallbackBase = upstream.URL
	got, _, err := application.fetchArtworkContext(context.Background(), "", "", "Artist", "Album", "No Lyrics Song")
	if err != nil {
		t.Fatal(err)
	}
	if got != lrc.InstrumentalLyricsText {
		t.Fatalf("LRCLIB instrumental lyrics = %q", got)
	}
}

func TestInstrumentalPlaceholderLyricsRepairedOnWrite(t *testing.T) {
	if lyricsTextUsable("纯音乐") || lyricsTextUsable("Instrumental") || lyricsTextUsable("纯音乐,敬请欣赏") {
		t.Fatal("legacy instrumental placeholder must not count as usable lyrics")
	}
	if !lyricsTextUsable(lrc.InstrumentalLyricsText) {
		t.Fatal("normalized instrumental template must be usable")
	}
	dir := t.TempDir()
	audio := filepath.Join(dir, "track.flac")
	if err := writeLyricsSidecar(audio, "Instrumental"); err != nil {
		t.Fatalf("write instrumental placeholder: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "track.lrc"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimRight(string(body), "\n"); got != lrc.InstrumentalLyricsText {
		t.Fatalf("repaired instrumental sidecar = %q", got)
	}
}
