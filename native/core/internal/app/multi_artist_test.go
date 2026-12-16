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
		"ALBUM ARTIST":        {"Alec Benjamin / Alessia Cara"},
		"ALBUM_ARTIST":        {"Alec Benjamin / Alessia Cara"},
		"ALBUMARTIST_CREDIT":  {"Alec Benjamin / Alessia Cara"},
		"ALBUMARTISTS":        {"Various Artists"},
		"ALBUM_ARTISTS":       {"Various Artists"},
		"ALBUMARTISTS_CREDIT": {"Various Artists"},
		"ALBUMARTISTS_SORT":   {"Various Artists"},
		"ARTISTS":             {"Alec Benjamin;Alessia Cara"},
		"ARTIST_CREDIT":       {"Alec Benjamin / Alessia Cara"},
		"ARTISTS_CREDIT":      {"Alec Benjamin / Alessia Cara"},
		"ARTISTS_SORT":        {"Alec Benjamin"},
	}
	syncArtistTagAliases(raw, []string{"Alec Benjamin", "Alessia Cara"}, "Alec Benjamin")
	if got := raw["ARTIST"]; len(got) != 1 || got[0] != "Alec Benjamin" {
		t.Fatalf("ARTIST=%q", got)
	}
	if got := raw["ARTISTS"]; len(got) != 2 || got[0] != "Alec Benjamin" || got[1] != "Alessia Cara" {
		t.Fatalf("ARTISTS=%q", got)
	}
	if got := raw["ALBUMARTIST"]; len(got) != 1 || got[0] != "Alec Benjamin" {
		t.Fatalf("ALBUMARTIST=%q", got)
	}
	if got := raw["ALBUMARTISTS"]; len(got) != 2 || got[0] != "Alec Benjamin" || got[1] != "Alessia Cara" {
		t.Fatalf("ALBUMARTISTS=%q", got)
	}
	for _, alias := range []string{
		"ALBUM ARTIST", "ALBUM_ARTIST", "ALBUMARTIST_CREDIT",
		"ALBUM_ARTISTS", "ALBUMARTISTS_CREDIT", "ALBUMARTISTS_SORT",
		"ARTIST_CREDIT", "ARTISTS_CREDIT", "ARTISTS_SORT",
	} {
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
	if len(got.Raw["ARTIST"]) != 1 || got.Raw["ARTIST"][0] != "Alec Benjamin" {
		t.Fatalf("ARTIST=%q", got.Raw["ARTIST"])
	}
	if len(got.Raw["ARTISTS"]) != 2 || got.Raw["ARTISTS"][0] != "Alec Benjamin" || got.Raw["ARTISTS"][1] != "Alessia Cara" {
		t.Fatalf("ARTISTS=%q", got.Raw["ARTISTS"])
	}
	if len(got.Raw["ALBUMARTIST"]) != 1 || got.Raw["ALBUMARTIST"][0] != "Alec Benjamin" {
		t.Fatalf("ALBUMARTIST=%q", got.Raw["ALBUMARTIST"])
	}
	if len(got.Raw["ALBUMARTISTS"]) != 2 || got.Raw["ALBUMARTISTS"][0] != "Alec Benjamin" || got.Raw["ALBUMARTISTS"][1] != "Alessia Cara" {
		t.Fatalf("ALBUMARTISTS=%q", got.Raw["ALBUMARTISTS"])
	}
	for _, alias := range []string{"ALBUM ARTIST", "ALBUM_ARTIST", "ALBUMARTIST_CREDIT", "ARTIST_CREDIT"} {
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
	if len(tags.Raw["ARTIST"]) != 1 || tags.Raw["ARTIST"][0] != "Alec Benjamin" {
		t.Fatalf("ARTIST=%q", tags.Raw["ARTIST"])
	}
	if len(tags.Raw["ARTISTS"]) != 2 || tags.Raw["ARTISTS"][0] != "Alec Benjamin" || tags.Raw["ARTISTS"][1] != "Alessia Cara" {
		t.Fatalf("ARTISTS=%q", tags.Raw["ARTISTS"])
	}
	if len(tags.Raw["ALBUMARTIST"]) != 1 || tags.Raw["ALBUMARTIST"][0] != "Alec Benjamin" {
		t.Fatalf("ALBUMARTIST=%q", tags.Raw["ALBUMARTIST"])
	}
	if len(tags.Raw["ALBUMARTISTS"]) != 2 || tags.Raw["ALBUMARTISTS"][0] != "Alec Benjamin" || tags.Raw["ALBUMARTISTS"][1] != "Alessia Cara" {
		t.Fatalf("ALBUMARTISTS=%q", tags.Raw["ALBUMARTISTS"])
	}
}

func TestSplitPlaylistArtistsKeepsBracketedGroupNamesIntact(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"ぷりますてら (転少女、祭屋、ノワール)", "ぷりますてら (転少女、祭屋、ノワール)"},
		{"トゲナシトゲアリ [井芹仁菜(CV.理名)、河原木桃香(CV.夕莉)]", "トゲナシトゲアリ [井芹仁菜(CV.理名)、河原木桃香(CV.夕莉)]"},
		{"讃州中学勇者部（照井春佳、三森すずこ）", "讃州中学勇者部（照井春佳、三森すずこ）"},
		{"灰原抚子 (CV: 和气あず未)、绯山樱司 (CV: 増田俊树)", "灰原抚子 (CV: 和气あず未)|绯山樱司 (CV: 増田俊树)"},
		{"halyosy feat.初音ミク、镜音リン", "halyosy|初音ミク|镜音リン"},
		{"¥$、Kanye West、Ty Dolla $ign", "¥$|Kanye West|Ty Dolla $ign"},
		{"A;B", "A|B"},
	}
	for _, tc := range cases {
		got := strings.Join(splitPlaylistArtists(tc.raw), "|")
		if got != tc.want {
			t.Fatalf("splitPlaylistArtists(%q)=%q want %q", tc.raw, got, tc.want)
		}
	}
}

func TestWriteFLACTagsNormalizesJoinedArtistCredits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "track.flac")
	if err := os.WriteFile(path, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := flactags.Write(path, flactags.Tags{Raw: map[string][]string{"TITLE": {"CARNIVAL"}}}); err != nil {
		t.Fatal(err)
	}
	if err := writeFLACTags(path, map[string][]string{
		"ARTIST":      {"¥$、Kanye West、Ty Dolla $ign"},
		"ALBUMARTIST": {"¥$、Kanye West、Ty Dolla $ign"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := flactags.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Raw["ARTIST"]) != 1 || got.Raw["ARTIST"][0] != "¥$" {
		t.Fatalf("ARTIST=%q", got.Raw["ARTIST"])
	}
	if strings.Join(got.Raw["ARTISTS"], "|") != "¥$|Kanye West|Ty Dolla $ign" {
		t.Fatalf("ARTISTS=%q", got.Raw["ARTISTS"])
	}
	if len(got.Raw["ALBUMARTIST"]) != 1 || got.Raw["ALBUMARTIST"][0] != "¥$" {
		t.Fatalf("ALBUMARTIST=%q", got.Raw["ALBUMARTIST"])
	}
	if strings.Join(got.Raw["ALBUMARTISTS"], "|") != "¥$|Kanye West|Ty Dolla $ign" {
		t.Fatalf("ALBUMARTISTS=%q", got.Raw["ALBUMARTISTS"])
	}
}

func TestDesiredTagsNeverWritesJoinedAlbumArtist(t *testing.T) {
	view := &catalogReleaseView{Title: "VULTURES 1", AlbumArtist: "¥$、Kanye West、Ty Dolla $ign"}
	track := catalogReleaseTrack{Title: "CARNIVAL", Artists: []string{"¥$、Kanye West、Ty Dolla $ign"}, Position: 1}
	desired := desiredTags(view, track)
	if len(desired["ALBUMARTIST"]) != 1 || desired["ALBUMARTIST"][0] != "¥$" {
		t.Fatalf("ALBUMARTIST=%q", desired["ALBUMARTIST"])
	}
	if len(desired["ARTIST"]) != 1 || desired["ARTIST"][0] != "¥$" {
		t.Fatalf("ARTIST=%q", desired["ARTIST"])
	}
	if strings.Join(desired["ARTISTS"], "|") != "¥$|Kanye West|Ty Dolla $ign" {
		t.Fatalf("ARTISTS=%q", desired["ARTISTS"])
	}
	if strings.Join(desired["ALBUMARTISTS"], "|") != "¥$|Kanye West|Ty Dolla $ign" {
		t.Fatalf("ALBUMARTISTS=%q", desired["ALBUMARTISTS"])
	}
	if got := sanitizeNonCompilationAlbumArtist(nil, "¥$、Kanye West、Ty Dolla $ign", "", ""); got != "¥$" {
		t.Fatalf("sanitizeNonCompilationAlbumArtist=%q", got)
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
	if len(tags.Raw["ARTIST"]) != 1 || tags.Raw["ARTIST"][0] != "Original A" {
		t.Fatalf("source ARTIST was overwritten: %q", tags.Raw["ARTIST"])
	}
	if len(tags.Raw["ARTISTS"]) != 2 || tags.Raw["ARTISTS"][0] != "Original A" || tags.Raw["ARTISTS"][1] != "Original B" {
		t.Fatalf("source ARTISTS was overwritten: %q", tags.Raw["ARTISTS"])
	}
	if len(tags.Raw["ALBUMARTIST"]) != 1 || tags.Raw["ALBUMARTIST"][0] != "Original A" {
		t.Fatalf("source ALBUMARTIST was overwritten: %q", tags.Raw["ALBUMARTIST"])
	}
	if len(tags.Raw["ALBUMARTISTS"]) != 2 || tags.Raw["ALBUMARTISTS"][0] != "Original A" || tags.Raw["ALBUMARTISTS"][1] != "Original B" {
		t.Fatalf("ALBUMARTISTS=%q", tags.Raw["ALBUMARTISTS"])
	}
}
