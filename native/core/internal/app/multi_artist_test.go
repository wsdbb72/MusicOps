package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

func TestSplitPlaylistArtistsSplitsFeaturedCredits(t *testing.T) {
	got := splitPlaylistArtists("Alec Benjamin feat. Alessia Cara")
	if len(got) != 2 || got[0] != "Alec Benjamin" || got[1] != "Alessia Cara" {
		t.Fatalf("splitPlaylistArtists(feat)=%q", got)
	}
	got = splitPlaylistArtists("Artist A featuring Artist B")
	if len(got) != 2 || got[0] != "Artist A" || got[1] != "Artist B" {
		t.Fatalf("splitPlaylistArtists(featuring)=%q", got)
	}
	if got := splitPlaylistArtists("Daft Punk"); len(got) != 1 || got[0] != "Daft Punk" {
		t.Fatalf("Daft Punk was split: %q", got)
	}
	if got := splitPlaylistArtists("Feather"); len(got) != 1 || got[0] != "Feather" {
		t.Fatalf("Feather was split: %q", got)
	}
}

func TestPrimaryAlbumArtistValuePicksSingleCredit(t *testing.T) {
	cases := []struct {
		values []string
		want   string
	}{
		{[]string{"Alec Benjamin", "Alessia Cara"}, "Alec Benjamin"},
		{[]string{"Alec Benjamin / Alessia Cara"}, "Alec Benjamin"},
		{[]string{"Artist A feat. Artist B"}, "Artist A"},
		{[]string{"Various Artists"}, "Various Artists"},
		{[]string{}, ""},
	}
	for _, tc := range cases {
		if got := primaryAlbumArtistValue(tc.values...); got != tc.want {
			t.Fatalf("primaryAlbumArtistValue(%q)=%q want %q", tc.values, got, tc.want)
		}
	}
}

func TestSyncArtistTagAliasesRemovesStaleSeparatorCredit(t *testing.T) {
	raw := map[string][]string{
		"ALBUM ARTIST":       {"Alec Benjamin / Alessia Cara"},
		"ALBUM_ARTIST":       {"Alec Benjamin / Alessia Cara"},
		"ALBUMARTIST_CREDIT": {"Alec Benjamin / Alessia Cara"},
		"ARTISTS":            {"Alec Benjamin;Alessia Cara"},
		"ARTIST_CREDIT":      {"Alec Benjamin / Alessia Cara"},
	}
	syncArtistTagAliases(raw, []string{"Alec Benjamin", "Alessia Cara"}, "Alec Benjamin")
	if got := raw["ARTIST"]; len(got) != 2 || got[0] != "Alec Benjamin" || got[1] != "Alessia Cara" {
		t.Fatalf("ARTIST=%q", got)
	}
	if got := raw["ALBUMARTIST"]; len(got) != 1 || got[0] != "Alec Benjamin" {
		t.Fatalf("ALBUMARTIST=%q", got)
	}
	for _, alias := range []string{"ALBUM ARTIST", "ALBUM_ARTIST", "ALBUMARTIST_CREDIT", "ARTISTS", "ARTIST_CREDIT"} {
		if _, ok := raw[alias]; ok {
			t.Fatalf("stale alias %s was kept", alias)
		}
	}
}

func TestWriteFLACTagsKeepsMultiArtistAndCleansAliases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "track.flac")
	if err := os.WriteFile(path, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := flactags.Write(path, flactags.Tags{Raw: map[string][]string{
		"TITLE":        {"Song"},
		"ARTIST":       {"Alec Benjamin / Alessia Cara"},
		"ALBUM ARTIST": {"Alec Benjamin / Alessia Cara"},
		"ALBUM_ARTIST": {"Alec Benjamin / Alessia Cara"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := writeFLACTags(path, map[string][]string{
		"ARTIST":      {"Alec Benjamin", "Alessia Cara"},
		"ALBUMARTIST": {"Alec Benjamin"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := flactags.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Artists) != 2 || got.Artists[0] != "Alec Benjamin" || got.Artists[1] != "Alessia Cara" {
		t.Fatalf("ARTIST=%q", got.Artists)
	}
	if len(got.Raw["ALBUMARTIST"]) != 1 || got.Raw["ALBUMARTIST"][0] != "Alec Benjamin" {
		t.Fatalf("ALBUMARTIST=%q", got.Raw["ALBUMARTIST"])
	}
	for _, alias := range []string{"ALBUM ARTIST", "ALBUM_ARTIST", "ALBUMARTIST_CREDIT", "ARTISTS", "ARTIST_CREDIT"} {
		if values := got.Raw[alias]; len(values) > 0 {
			t.Fatalf("stale alias %s=%q", alias, values)
		}
	}
	if got.Title != "Song" {
		t.Fatalf("title changed: %q", got.Title)
	}
}

func TestGenericVorbisTagKeyMapsCanonicalFields(t *testing.T) {
	cases := map[string]string{
		"ALBUMARTIST":  "ALBUMARTIST",
		"album_artist": "ALBUMARTIST",
		"ALBUM ARTIST": "ALBUMARTIST",
		"TRACK":        "TRACKNUMBER",
		"TRACKNUMBER":  "TRACKNUMBER",
		"DISC":         "DISCNUMBER",
		"YEAR":         "DATE",
		"DATE":         "DATE",
		"ARTIST":       "ARTIST",
		"title":        "TITLE",
	}
	for in, want := range cases {
		if got := genericVorbisTagKey(in); got != want {
			t.Fatalf("genericVorbisTagKey(%q)=%q want %q", in, got, want)
		}
	}
}

func TestNormalizedArtistValuesSplitsCreditsAndDropsEmpty(t *testing.T) {
	got := normalizedArtistValues([]string{"Alec Benjamin / Alessia Cara", " ", "Artist C feat. Artist D"})
	want := []string{"Alec Benjamin", "Alessia Cara", "Artist C", "Artist D"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("normalizedArtistValues=%q want %q", got, want)
	}
}

func TestPlaylistScrapeNormalizesMultiArtistCredits(t *testing.T) {
	application := newApp(t)
	dir := t.TempDir()
	name := "01 Song.flac"
	if err := os.WriteFile(filepath.Join(dir, name), syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	staged, _, _, err := application.scrapePlaylistIncoming(context.Background(), dir, name, "Alec Benjamin feat. Alessia Cara", "Alec Benjamin / Alessia Cara", "Album", "Song", 1)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := flactags.ReadFile(filepath.Join(dir, staged))
	if err != nil {
		t.Fatal(err)
	}
	if len(tags.Artists) != 2 || tags.Artists[0] != "Alec Benjamin" || tags.Artists[1] != "Alessia Cara" {
		t.Fatalf("ARTIST=%q", tags.Artists)
	}
	if len(tags.Raw["ALBUMARTIST"]) != 1 || tags.Raw["ALBUMARTIST"][0] != "Alec Benjamin" {
		t.Fatalf("ALBUMARTIST=%q", tags.Raw["ALBUMARTIST"])
	}
}

func TestPlaylistScrapePreservesSourceTrackArtists(t *testing.T) {
	application := newApp(t)
	dir := t.TempDir()
	name := "01 Song.flac"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := flactags.Write(path, flactags.Tags{
		Title: "Song", Artists: []string{"Original A", "Original B"}, Album: "Album", AlbumArtist: "Original A",
	}); err != nil {
		t.Fatal(err)
	}
	staged, _, _, err := application.scrapePlaylistIncoming(context.Background(), dir, name, "Planned X", "Planned AA", "Album", "Song", 1)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := flactags.ReadFile(filepath.Join(dir, staged))
	if err != nil {
		t.Fatal(err)
	}
	if len(tags.Artists) != 2 || tags.Artists[0] != "Original A" || tags.Artists[1] != "Original B" {
		t.Fatalf("source ARTIST was overwritten: %q", tags.Artists)
	}
	if len(tags.Raw["ALBUMARTIST"]) != 1 || tags.Raw["ALBUMARTIST"][0] != "Original A" {
		t.Fatalf("source ALBUMARTIST was overwritten: %q", tags.Raw["ALBUMARTIST"])
	}
}
