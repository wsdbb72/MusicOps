package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
	"github.com/wsdbb72/MusicOps/native/core/internal/searchdecision"
)

func qobuzFakeServer(t *testing.T, audio []byte, hit bool) *httptest.Server {
	t.Helper()
	secret := "test-qobuz-secret-123456"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api.json/0.2/track/search":
			if r.Header.Get("X-User-Auth-Token") != "qobuz-valid-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			items := []map[string]any{}
			if hit {
				items = append(items, map[string]any{
					"id":                    9001,
					"title":                 "晴天",
					"duration":              0,
					"track_number":          3,
					"maximum_bit_depth":     24,
					"maximum_sampling_rate": 96.0,
					"streamable":            true,
					"hires_streamable":      true,
					"performer":             map[string]any{"name": "周杰伦"},
					"album": map[string]any{
						"id":     "alb-9001",
						"title":  "叶惠美",
						"artist": map[string]any{"name": "周杰伦"},
					},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": map[string]any{"items": items}})
		case "/api.json/0.2/track/getFileUrl":
			if r.Header.Get("X-User-Auth-Token") != "qobuz-valid-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"url":           srv.URL + "/media/9001.flac",
				"format_id":     qobuz.FormatFLAC24_96,
				"bit_depth":     24,
				"sampling_rate": 96.0,
				"sample":        false,
			})
		case "/media/9001.flac":
			w.Header().Set("Content-Type", "audio/flac")
			_, _ = w.Write(audio)
		default:
			_ = secret
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestQobuzSettingsVaultAndRedact(t *testing.T) {
	vaultKey(t)
	application := newApp(t)

	rec := postCode(t, application, "/v1/settings/streaming/qobuz", map[string]any{
		"user_auth_token": "qobuz-secret-token-xyz",
		"user_id":         "16136588",
		"max_format_id":   27,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save qobuz failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "qobuz-secret-token-xyz") {
		t.Fatalf("qobuz token leaked in save response: %s", rec.Body.String())
	}
	if !application.qobuzEnabledAndSaved() {
		t.Fatalf("expected qobuz enabled and saved")
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/settings/streaming/qobuz", nil)
	req.SetBasicAuth("musicops", "test-password-16b")
	getRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(getRec, req)
	if getRec.Code != http.StatusOK {
		t.Fatalf("get qobuz failed: %d %s", getRec.Code, getRec.Body.String())
	}
	if strings.Contains(getRec.Body.String(), "qobuz-secret-token-xyz") {
		t.Fatalf("qobuz token leaked in get response: %s", getRec.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(getRec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view["enabled"] != true || view["saved"] != true || view["has_token"] != true || view["priority"] != "highest" {
		t.Fatalf("unexpected qobuz view: %+v", view)
	}
}

func TestQobuzTryStreamAndDecisionPriority(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	audio := append(syntheticFLAC(t, false), bytes.Repeat([]byte{0xbb}, 4096)...)
	srv := qobuzFakeServer(t, audio, true)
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
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save qobuz failed: %d %s", rec.Code, rec.Body.String())
	}

	// Test /v1/settings/streaming/qobuz/test endpoint.
	testRec := postCode(t, application, "/v1/settings/streaming/qobuz/test", map[string]any{})
	if testRec.Code != http.StatusOK {
		t.Fatalf("test qobuz failed: %d %s", testRec.Code, testRec.Body.String())
	}

	plan := SearchPlan{
		RootJobID:      "job-qobuz-1",
		Scene:          "playlist",
		Query:          "周杰伦 晴天",
		ExpectedTitle:  "叶惠美",
		ExpectedArtist: "周杰伦",
		PlaylistTrack:  "晴天",
		Identity:       Identity{IdentityConfirmed: true},
	}
	path, note, class, handled := application.tryQobuzStream(context.Background(), plan)
	if !handled || class != downloadpolicy.ClassDownload || path == "" {
		t.Fatalf("tryQobuzStream = (%q, %q, %q, %v)", path, note, class, handled)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("staged qobuz file missing: %v", err)
	}

	// Verify searchdecision prioritizes Qobuz hit ahead of trackers even when all
	// four tracker sites are disabled (server mode).
	sites := make([]searchdecision.SiteReport, 0, len(searchdecision.TrackerSites))
	for _, s := range searchdecision.TrackerSites {
		sites = append(sites, searchdecision.SiteReport{Site: s, Status: "DISABLED", ExpectedTitle: "叶惠美"})
	}
	dec, err := searchdecision.Decide(searchdecision.Report{
		Scene:             "playlist",
		IdentityConfirmed: true,
		StreamingEnabled:  true,
		QobuzPriorityHit:  true,
		Query:             "周杰伦 晴天",
		Sites:             sites,
	})
	if err != nil {
		t.Fatalf("Decide error: %v", err)
	}
	if dec.Action != searchdecision.ActionFallback || dec.Reason != "qobuz_priority" {
		t.Fatalf("unexpected decision: %+v", dec)
	}
}

func TestStageQobuzAudioPreservesExistingTagsAndBackfillsMetadata(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	coverBytes := jpegBody()
	coverSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(coverBytes)
	}))
	t.Cleanup(coverSrv.Close)

	// 场景 1：原始 FLAC 已有 DATE/GENRE/TRACKNUMBER/COMMENT，应全部保留，仅将 MusicOps source 置底。
	taggedAudio, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{
		Title: "Old Title", Artists: []string{"Old Artist"}, Album: "Old Album",
		Date: "2003-07-31", Genre: "Mandopop", TrackNumber: 3,
		Raw: map[string][]string{
			"DATE":        {"2003-07-31"},
			"GENRE":       {"Mandopop"},
			"TRACKNUMBER": {"3"},
			"COMMENT":     {"原有专辑简介第一行"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	taggedAudio = append(taggedAudio, bytes.Repeat([]byte{0xbb}, 2048)...)
	path1, err := application.stageQobuzAudio(
		context.Background(),
		SearchPlan{RootJobID: "job-qobuz-keep"},
		qobuz.Track{
			ID: "9001", Title: "晴天", Artist: "周杰伦", Album: "叶惠美", AlbumArtist: "周杰伦",
			TrackNumber: 9, DiscNumber: 1, ReleaseDate: "2020-01-01", Genre: "Pop", ISRC: "TW123",
			CoverURL: coverSrv.URL + "/cover.jpg",
		},
		qobuz.FileURLResult{FormatID: qobuz.FormatFLAC24_96},
		taggedAudio,
	)
	if err != nil {
		t.Fatalf("stageQobuzAudio tagged failed: %v", err)
	}
	tags1 := readTags(t, path1)
	if firstTagValue(tags1.Raw, "DATE") != "2003-07-31" || firstTagValue(tags1.Raw, "GENRE") != "Mandopop" || tags1.TrackNumber != 3 {
		t.Fatalf("existing tags lost: %+v", tags1.Raw)
	}
	comment1 := firstTagValue(tags1.Raw, "COMMENT")
	if !strings.HasPrefix(comment1, "原有专辑简介第一行\nMusicOps source=qobuz format=7") {
		t.Fatalf("comment did not keep intro above marker: %q", comment1)
	}
	if firstTagValue(tags1.Raw, "ISRC") != "TW123" {
		t.Fatalf("missing backfilled ISRC: %+v", tags1.Raw)
	}

	// 场景 2：原始 FLAC 缺少所有标签与封面，应自动补写元数据并嵌入 Qobuz 封面。
	bareAudio := append(syntheticFLAC(t, false), bytes.Repeat([]byte{0xcc}, 2048)...)
	path2, err := application.stageQobuzAudio(
		context.Background(),
		SearchPlan{RootJobID: "job-qobuz-fill"},
		qobuz.Track{
			ID: "9002", Title: "夜曲", Artist: "周杰伦", Album: "十一月的萧邦", AlbumArtist: "周杰伦",
			TrackNumber: 1, DiscNumber: 1, ReleaseDate: "2005-11-01", Genre: "Mandopop", ISRC: "TW456",
			CoverURL: coverSrv.URL + "/cover.jpg",
		},
		qobuz.FileURLResult{FormatID: qobuz.FormatFLAC16},
		bareAudio,
	)
	if err != nil {
		t.Fatalf("stageQobuzAudio bare failed: %v", err)
	}
	tags2 := readTags(t, path2)
	if firstTagValue(tags2.Raw, "DATE") != "2005-11-01" || firstTagValue(tags2.Raw, "GENRE") != "Mandopop" ||
		tags2.TrackNumber != 1 || firstTagValue(tags2.Raw, "DISCNUMBER") != "1" || firstTagValue(tags2.Raw, "ISRC") != "TW456" {
		t.Fatalf("missing backfilled metadata: %+v", tags2.Raw)
	}
	raw2, err := os.ReadFile(path2)
	if err != nil || !bytes.Equal(flactags.FrontCover(raw2), coverBytes) {
		t.Fatalf("qobuz cover not embedded: err=%v len=%d", err, len(flactags.FrontCover(raw2)))
	}
}

func TestStageQobuzAudioPreventsCompilationVariousArtistsOverwrite(t *testing.T) {
	vaultKey(t)
	application := newApp(t)

	// 场景 1：非合辑单曲入库（ExpectedArtist 为明确歌手），上游返回合辑 Various Artists 且原音频含 COMPILATION=1 时，应写回真实歌手并清除 COMPILATION。
	srcAudio, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{
		Title: "野孩子", Artists: []string{"楊千嬅"}, Album: "Nights of Missing You", AlbumArtist: "Various Artists",
		Raw: map[string][]string{
			"COMPILATION":  {"1"},
			"ALBUM_ARTIST": {"Various Artists"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srcAudio = append(srcAudio, bytes.Repeat([]byte{0xdd}, 2048)...)
	outSingle, err := application.stageQobuzAudio(
		context.Background(),
		SearchPlan{RootJobID: "job-va-single", ExpectedArtist: "楊千嬅"},
		qobuz.Track{ID: "9101", Title: "野孩子", Artist: "楊千嬅", Album: "Nights of Missing You", AlbumArtist: "Various Artists"},
		qobuz.FileURLResult{FormatID: qobuz.FormatFLAC16},
		srcAudio,
	)
	if err != nil {
		t.Fatalf("stageQobuzAudio single failed: %v", err)
	}
	tagsSingle := readTags(t, outSingle)
	if tagsSingle.AlbumArtist != "楊千嬅" {
		t.Fatalf("expected non-compilation ALBUMARTIST 楊千嬅, got %q", tagsSingle.AlbumArtist)
	}
	if len(tagsSingle.Raw["COMPILATION"]) != 0 || len(tagsSingle.Raw["ALBUM_ARTIST"]) != 0 {
		t.Fatalf("expected stale compilation tags cleared, got %+v", tagsSingle.Raw)
	}

	// 场景 2：显式请求 Various Artists 合辑时，应完整保留 Various Artists 与 COMPILATION=1。
	outComp, err := application.stageQobuzAudio(
		context.Background(),
		SearchPlan{RootJobID: "job-va-comp", ExpectedArtist: "Various Artists"},
		qobuz.Track{ID: "9102", Title: "野孩子", Artist: "楊千嬅", Album: "Nights of Missing You", AlbumArtist: "Various Artists"},
		qobuz.FileURLResult{FormatID: qobuz.FormatFLAC16},
		srcAudio,
	)
	if err != nil {
		t.Fatalf("stageQobuzAudio compilation failed: %v", err)
	}
	tagsComp := readTags(t, outComp)
	if tagsComp.AlbumArtist != "Various Artists" || firstTagValue(tagsComp.Raw, "COMPILATION") != "1" {
		t.Fatalf("compilation tags should be preserved, got aa=%q raw=%+v", tagsComp.AlbumArtist, tagsComp.Raw)
	}
}

func TestRankQobuzTracksRejectsVersionDrift(t *testing.T) {
	plan := SearchPlan{ExpectedTitle: "Album", ExpectedArtist: "Artist", PlaylistTrack: "Song", ExpectedDuration: 200}
	ranked := rankQobuzTracks(plan, []qobuz.Track{
		{ID: "live", Title: "Song", Version: "Live", Artist: "Artist", Album: "Album", Duration: 200, Streamable: true},
		{ID: "remix", Title: "Song", Version: "Remix", Artist: "Artist", Album: "Album", Duration: 200, Streamable: true},
		{ID: "studio", Title: "Song", Version: "", Artist: "Artist", Album: "Album", Duration: 200, Streamable: true},
	})
	if len(ranked) != 1 || ranked[0].ID != "studio" {
		t.Fatalf("ranked = %+v, want only studio version", ranked)
	}
	// Requesting Live must match Live, not a bare/remixed track.
	livePlan := SearchPlan{ExpectedTitle: "Album", ExpectedArtist: "Artist", PlaylistTrack: "Song (Live)", ExpectedDuration: 200}
	liveRanked := rankQobuzTracks(livePlan, []qobuz.Track{
		{ID: "studio", Title: "Song", Version: "", Artist: "Artist", Album: "Album", Duration: 200, Streamable: true},
		{ID: "live", Title: "Song", Version: "Live", Artist: "Artist", Album: "Album", Duration: 200, Streamable: true},
	})
	if len(liveRanked) != 1 || liveRanked[0].ID != "live" {
		t.Fatalf("liveRanked = %+v, want only live version", liveRanked)
	}
}
