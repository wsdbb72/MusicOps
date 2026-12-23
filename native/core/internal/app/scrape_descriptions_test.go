package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/wikidata"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources/wikipedia"
)

// TestScrapeDescriptionTagsWritesChineseDescriptions 用假百科上游验证：
// 专辑简介与歌手简介都能取到、译成/保持简体中文，并带上来源署名；
// 任何来源不可用时静默跳过，不产生空标签。
func TestScrapeDescriptionTagsWritesChineseDescriptions(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case strings.HasSuffix(path, "/w/api.php"): // wikidata 与 wikipedia 的 query 接口共用此 mock（按参数分流）
			if r.URL.Query().Get("action") == "wbgetentities" {
				_ = json.NewEncoder(w).Encode(map[string]any{"entities": map[string]any{
					"Q1111": map[string]any{"id": "Q1111", "sitelinks": map[string]any{
						"zhwiki": map[string]any{"title": "测试艺人"},
						"enwiki": map[string]any{"title": "Test Artist"},
					}},
				}})
				return
			}
			query := r.URL.Query().Get("srsearch")
			if strings.Contains(query, "P434=") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"query": map[string]any{"search": []map[string]any{{"title": "Q1111"}}},
				})
				return
			}
			if strings.Contains(query, "Test Album") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"query": map[string]any{"search": []map[string]any{
						{"title": "Test Album (EP)"},
						{"title": "无关条目"},
					}},
				})
				return
			}
			http.NotFound(w, r)
		case path == "/zh/api/rest_v1/page/summary/测试艺人":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title": "测试艺人", "lang": "zh",
				"extract": "测试艺人是一位华语流行歌手与制作人。",
			})
		case path == "/zh/api/rest_v1/page/summary/Test Album (EP)":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title": "Test Album (EP)", "lang": "zh",
				"extract": "《Test Album》是测试艺人在2020年发行的录音室专辑。",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	application := newApp(t)
	application.mediaSourcesOverride = &mediaSources{
		wikidata:  wikidata.New(mediaTestOptions(upstream.URL, t)),
		wikipedia: wikipedia.New(mediaTestOptions(upstream.URL, t)),
	}
	out := application.scrapeDescriptionTags(t.Context(), "测试艺人", "Test Album", []string{"33333333-4444-5555-6666-777777777777"})
	description := strings.Join(out["DESCRIPTION"], "\n")
	artist := strings.Join(out["ARTISTDESCRIPTION"], "\n")
	if !strings.Contains(description, "录音室专辑") || !strings.Contains(description, "wikipedia") {
		t.Fatalf("album description missing or unsourced: %q", out["DESCRIPTION"])
	}
	if !strings.HasSuffix(description, "\n- Presented by : MusicOps") {
		t.Fatalf("album description missing attribution: %q", out["DESCRIPTION"])
	}
	if !strings.Contains(artist, "华语流行歌手") || !strings.Contains(artist, "wikipedia") {
		t.Fatalf("artist description missing or unsourced: %q", out["ARTISTDESCRIPTION"])
	}
	if !strings.HasSuffix(artist, "\n- Presented by : MusicOps") {
		t.Fatalf("artist description missing attribution: %q", out["ARTISTDESCRIPTION"])
	}

	// 来源不可用时静默跳过：不得写出空值或占位文本。
	application.mediaSourcesOverride = &mediaSources{wikipedia: wikipedia.New(mediaTestOptions("http://127.0.0.1:1", t))}
	empty := application.scrapeDescriptionTags(t.Context(), "测试艺人", "Test Album", nil)
	if len(empty["DESCRIPTION"]) != 0 || len(empty["ARTISTDESCRIPTION"]) != 0 {
		t.Fatalf("unavailable source produced tags: %v", empty)
	}
}

func TestDesiredTagsCarriesIdentityAndStyleFields(t *testing.T) {
	view := &catalogReleaseView{
		ReleaseID: "mbid:aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", Title: "First Album", Date: "2019-01-02",
		ReleaseGroupID: "bbbbbbbb-cccc-dddd-eeee-ffffffffffff",
		ArtistIDs:      []string{"33333333-4444-5555-6666-777777777777"},
		Genres:         []string{"Ambient", "Electronic"},
	}
	track := catalogReleaseTrack{Title: "Opening", Artists: []string{"Some Artist"}, Position: 1, RecordingMBID: "22222222-3333-4444-5555-666666666666"}
	desired := desiredTags(view, track)
	if got := strings.Join(desired["MUSICBRAINZ_RELEASEID"], "|"); got != "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" {
		t.Fatalf("MUSICBRAINZ_RELEASEID=%q", got)
	}
	if got := strings.Join(desired["MUSICBRAINZ_RELEASEGROUPID"], "|"); got != "bbbbbbbb-cccc-dddd-eeee-ffffffffffff" {
		t.Fatalf("MUSICBRAINZ_RELEASEGROUPID=%q", got)
	}
	if got := strings.Join(desired["MUSICBRAINZ_TRACKID"], "|"); got != "22222222-3333-4444-5555-666666666666" {
		t.Fatalf("MUSICBRAINZ_TRACKID=%q", got)
	}
	if got := strings.Join(desired["MUSICBRAINZ_ARTISTID"], "|"); got != "33333333-4444-5555-6666-777777777777" {
		t.Fatalf("MUSICBRAINZ_ARTISTID=%q", got)
	}
	if strings.Join(desired["GENRE"], "|") != "Ambient" || strings.Join(desired["STYLE"], "|") != "Electronic" {
		t.Fatalf("classification tags: GENRE=%v STYLE=%v", desired["GENRE"], desired["STYLE"])
	}
}

// 最详尽刮削字段：原始日期/厂牌/目录号/条码/ISRC/MOOD/演职员/简介都必须传递，
// 空值不得生成标签。
func TestDesiredTagsCarriesDetailedScrapeFields(t *testing.T) {
	view := &catalogReleaseView{
		ReleaseID: "mbid:aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", Title: "First Album", Date: "2019-01-02",
		OriginalDate: "2018-12-01", Label: "Example Label", CatalogNumber: "TOCT-1", Barcode: "4988001000001",
		Mood: "Calm", AlbumDescription: "专辑简介", ArtistBio: "歌手简介",
	}
	track := catalogReleaseTrack{
		Title: "Opening", Position: 1, ISRC: "JPABCD1900001",
		Artists: []string{"Some Artist", "Guest"},
	}
	desired := desiredTags(view, track)
	checks := map[string]string{
		"ORIGINALDATE":      "2018-12-01",
		"LABEL":             "Example Label",
		"CATALOGNUMBER":     "TOCT-1",
		"BARCODE":           "4988001000001",
		"ISRC":              "JPABCD1900001",
		"MOOD":              "Calm",
		"DESCRIPTION":       "专辑简介\n- Presented by : MusicOps",
		"ARTISTDESCRIPTION": "歌手简介\n- Presented by : MusicOps",
		"CREDITS":           "Some Artist; Guest",
	}
	for key, want := range checks {
		if got := strings.Join(desired[key], "; "); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	empty := desiredTags(&catalogReleaseView{Title: "Album"}, catalogReleaseTrack{Title: "Song", Position: 1})
	for _, key := range []string{"ORIGINALDATE", "LABEL", "CATALOGNUMBER", "BARCODE", "ISRC", "MOOD", "DESCRIPTION", "ARTISTDESCRIPTION", "CREDITS"} {
		if _, exists := empty[key]; exists {
			t.Errorf("empty catalog produced %s tag: %v", key, empty[key])
		}
	}
}

func TestLyricsSidecarEndsWithAttribution(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "attributed.flac")
	if err := os.WriteFile(path, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	readLyricsSidecarText := func(t *testing.T) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, "attributed.lrc"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimRight(string(raw), "\n")
	}
	timed := "[ti:Song]\n[00:01.00]第一句\n[04:12.34]最后一句"
	if err := writeLyricsSidecar(path, timed); err != nil {
		t.Fatal(err)
	}
	body := readLyricsSidecarText(t)
	if !strings.HasSuffix(body, "[04:13.34]- Presented by : MusicOps -") {
		t.Fatalf("timed sidecar missing attribution: %q", body)
	}
	// 幂等：再次写入同一份已带署名的歌词不得重复。
	if err := writeLyricsSidecar(path, body); err != nil {
		t.Fatal(err)
	}
	if again := readLyricsSidecarText(t); again != body {
		t.Fatalf("second write duplicated the attribution: %q", again)
	}
	plain := "第一行\n第二行"
	if err := writeLyricsSidecar(path, plain); err != nil {
		t.Fatal(err)
	}
	if body := readLyricsSidecarText(t); !strings.HasSuffix(body, "\n- Presented by : MusicOps -") {
		t.Fatalf("plain sidecar missing attribution: %q", body)
	}
}
