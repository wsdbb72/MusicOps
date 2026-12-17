package app

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/trackersearch"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestNeteaseEmptySongDetailsRejectedAndSavedPlaylistPreserved(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/playlist/detail", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "playlist": map[string]any{
			"id": 562, "name": "空详情", "trackCount": 2,
			"trackIds": []map[string]any{{"id": 1}, {"id": 2}},
		}})
	})
	mux.HandleFunc("/api/v3/song/detail", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": []any{}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	application := newApp(t)
	if _, err := application.fetchRemotePlaylist(context.Background(), "netease", "562", server.URL); err == nil || !strings.Contains(err.Error(), "没有可读曲目") {
		t.Fatalf("empty songs response error = %v", err)
	}

	slug := "netease-562"
	saved := []playlistTrack{
		{Artist: "甲", Album: "专", Title: "一", Duration: "200"},
		{Artist: "乙", Album: "专", Title: "二", Duration: "180"},
	}
	if err := application.writeSavedPlaylist(slug, "本地完整", saved); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(application.savedPlaylistsDir(), slug+".m3u")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rec := postCode(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "netease", "playlist_id": "562", "base_url": server.URL, "save": true, "subscribe": true,
	})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("empty detail fetch code=%d body=%s", rec.Code, rec.Body.String())
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("empty detail overwrote saved playlist: %q err=%v", after, err)
	}
	subscriptions, err := application.loadSubscriptions()
	if err != nil || len(subscriptions) != 0 {
		t.Fatalf("empty detail registered subscription: %+v err=%v", subscriptions, err)
	}
}

func TestGenuinelyEmptyRemotePlaylistDoesNotOverwriteSavedList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "playlist": map[string]any{
			"id": 563, "name": "空歌单", "trackCount": 0, "tracks": []any{}, "trackIds": []any{},
		}})
	}))
	defer server.Close()
	application := newApp(t)
	slug := "netease-563"
	saved := []playlistTrack{
		{Artist: "甲", Album: "专", Title: "一", Duration: "200"},
		{Artist: "乙", Album: "专", Title: "二", Duration: "180"},
	}
	if err := application.writeSavedPlaylist(slug, "本地完整", saved); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(application.savedPlaylistsDir(), slug+".m3u")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fetched := post(t, application, "/v1/playlists/fetch", map[string]any{
		"platform": "netease", "playlist_id": "563", "base_url": server.URL, "save": true, "subscribe": true,
	})
	if fetched["ok"] != true || fetched["track_count"] != float64(2) || fetched["canonical_reused"] != true {
		t.Fatalf("empty remote did not reuse local list: %v", fetched)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("empty remote overwrote saved playlist: %q err=%v", after, err)
	}
}

func TestGelatoAliasRejectsDifferentSongNameAndAlbum(t *testing.T) {
	plan := SearchPlan{ExpectedArtist: "Gelato", ExpectedTitle: "野狼王的士高", PlaylistTrack: "兔子舞", ExpectedDuration: 241}
	other := streamSong{Name: "另一首歌 (Remix)", Artist: "Gelato", Album: "野狼王的士高", Duration: 241}
	if streamTitleIdentityMatches(plan, other) || streamPlaylistCardMatches(plan, other) {
		t.Fatal("Gelato alias admitted a same-length unrelated song")
	}
	wrongAlbum := streamSong{Name: "兔子舞 (Remix)", Artist: "Gelato", Album: "别的专辑", Duration: 241}
	if streamTitleIdentityMatches(plan, wrongAlbum) || streamPlaylistCardMatches(plan, wrongAlbum) {
		t.Fatal("Gelato alias admitted a different album")
	}
}

func installFakeFFmpegStreamHash(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake ffmpeg is unix-only")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\necho '0,a,SHA256=0000000000000000000000000000000000000000000000000000000000000000'\n"
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestWriteGenericFLACTagsReportsArtistFieldsAndNormalizesKeys(t *testing.T) {
	installFakeFFmpegStreamHash(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "track.flac")
	if err := os.WriteFile(path, syntheticFLAC(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	written, err := writeGenericFLACTags(context.Background(), path, map[string][]string{"artist": {"New Artist"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(written, ",") != "artist" {
		t.Fatalf("ARTIST write fields = %v", written)
	}
	tags, err := flactags.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := firstTagValue(tags.Raw, "ARTIST"); got != "New Artist" {
		t.Fatalf("ARTIST = %q", got)
	}
	written, err = writeGenericFLACTags(context.Background(), path, map[string][]string{"ArtIsTs": {"A", "B"}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(written, ",")
	if !strings.Contains(joined, "artist") || !strings.Contains(joined, "artists") {
		t.Fatalf("ARTISTS update fields = %v", written)
	}
	tags, err = flactags.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := tags.Raw["ARTISTS"]; len(got) != 2 || got[0] != "A" || got[1] != "B" {
		t.Fatalf("ARTISTS = %q", got)
	}
}

func TestGenericFFmpegMetadataArgsSkipARTISTS(t *testing.T) {
	args := genericFFmpegMetadataArgs("/music/song.mp3", "/music/.tmp.mp3", map[string][]string{
		"ARTISTS": {"A", "B"}, "TITLE": {"Song"},
	})
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "artists=") || strings.Contains(joined, "-metadata artists") {
		t.Fatalf("non-FLAC args wrote ARTISTS: %v", args)
	}
	if !strings.Contains(joined, "title=Song") {
		t.Fatalf("title missing: %v", args)
	}
}

type deadlineRoundTripper struct {
	calls atomic.Int32
}

func (d *deadlineRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	d.calls.Add(1)
	return nil, context.DeadlineExceeded
}

func TestAITranslateStopsOnDeadlineAndDoesNotFanOut(t *testing.T) {
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeAIResponsesOutput(w, "ok")
	}))
	transport := &deadlineRoundTripper{}
	application.aiHTTPClient = &http.Client{Transport: transport}
	rec := postCode(t, application, "/v1/ai/translate", map[string]any{
		"texts": []string{"deadline-a", "deadline-b"},
	})
	if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), "AI_TIMEOUT") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := transport.calls.Load(); got != 1 {
		t.Fatalf("deadline caused %d upstream attempts, want 1", got)
	}

	if !aiTranslateStopError(context.DeadlineExceeded) || !aiTranslateStopError(timeoutError{}) || !aiTranslateStopError(context.Canceled) {
		t.Fatal("timeouts/cancellation must stop translation retries")
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

var _ net.Error = timeoutError{}

func TestWriteLyricsSidecarNoOverwriteRepairsUnusableSidecar(t *testing.T) {
	dir := t.TempDir()
	audio := filepath.Join(dir, "track.flac")
	if err := os.WriteFile(audio, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	standard := lyricsSidecarPath(audio)
	if err := os.WriteFile(standard, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeLyricsSidecarNoOverwrite(audio, "[00:01.00]clean lyric"); err != nil {
		t.Fatalf("zero-byte sidecar was not repaired: %v", err)
	}
	body, err := os.ReadFile(standard)
	if err != nil || !strings.Contains(string(body), "clean lyric") {
		t.Fatalf("sidecar=%q err=%v", body, err)
	}
	if err := os.WriteFile(standard, []byte("f***ing masked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeLyricsSidecarNoOverwrite(audio, "[00:02.00]repaired"); err != nil {
		t.Fatalf("placeholder sidecar was not repaired: %v", err)
	}
	body, err = os.ReadFile(standard)
	if err != nil || !strings.Contains(string(body), "repaired") {
		t.Fatalf("sidecar=%q err=%v", body, err)
	}
}

func TestRebuildReviewReportSetsQualityImprovedForUpgrade(t *testing.T) {
	application := newApp(t)
	seeders := 5
	plan := SearchPlan{
		Scene: "upgrade", ExpectedTitle: "Album", ExpectedArtist: "Artist",
		EnabledSites:  []string{"dicmusic"},
		LibraryTracks: []localWorkflowTrack{{Path: "/lib/01.mp3", Codec: "mp3", Title: "Album"}},
	}
	observations := map[string]trackersearch.Observation{
		"dicmusic": {
			Status: "OK",
			Candidates: []trackersearch.Candidate{{
				CandidateID: "cand-flac", Title: "Album", Artists: []string{"Artist"},
				Seeders: &seeders, Media: map[string]any{"format": "FLAC"},
				Release: map[string]any{"edition": ""},
			}},
		},
	}
	report := application.rebuildReviewReport(workflow.Job{Scene: "upgrade"}, plan, observations, "dicmusic", "cand-flac")
	if !report.QualityImproved {
		t.Fatalf("upgrade review report lost QualityImproved: %+v", report)
	}
}

func TestPlaylistSlugPureChineseIsDeterministicASCII(t *testing.T) {
	first := playlistSlug("华语精选")
	second := playlistSlug("华语精选")
	if first == "" || first != second || !playlistSlugPattern.MatchString(first) {
		t.Fatalf("slug=%q/%q", first, second)
	}
	if first == playlistSlug("日语精选") {
		t.Fatal("different Chinese names collided")
	}
	application := newApp(t)
	saved := post(t, application, "/v1/playlists", map[string]any{
		"name": "华语精选", "content": "#EXTM3U\n#EXTINF:180,甲 - 一\n/media/song.flac\n",
	})
	playlist, _ := saved["playlist"].(map[string]any)
	if saved["ok"] != true || playlist["id"] != first {
		t.Fatalf("pure Chinese playlist save failed: %v", saved)
	}
}

func TestIntakeURLPlaylistSlugifiesUppercaseRemoteID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items":    []any{map[string]any{"snippet": map[string]any{"title": "Song", "videoOwnerChannelTitle": "Artist"}}},
			"pageInfo": map[string]any{"totalResults": 1},
		})
	}))
	defer server.Close()
	application := newApp(t)
	application.playlistBases = map[string]string{"youtube": server.URL}
	resp := post(t, application, "/v1/intake/url", map[string]any{
		"url": "https://music.youtube.com/playlist?list=PLABCdef1234567", "subscribe": false,
	})
	wantSlug := playlistSlug("youtube-PLABCdef1234567")
	if resp["ok"] != true || resp["playlist_id"] != wantSlug || !playlistSlugPattern.MatchString(wantSlug) {
		t.Fatalf("resp=%v wantSlug=%q", resp, wantSlug)
	}
	if err := application.writeSavedPlaylist(wantSlug, "YouTube 歌单", []playlistTrack{{Artist: "Artist", Title: "Song"}}); err != nil {
		t.Fatalf("slugified remote id could not be saved: %v", err)
	}
}

func TestAllSameAlbumFalseWhenFirstTrackMissingAlbumID(t *testing.T) {
	application := newApp(t)
	jobID := "sub-netease-777-badalbum"
	tracks := []playlistTrack{
		{Artist: "Artist", Title: "One", Album: "Album", Duration: "180", NeteaseSongID: 1, NeteaseAlbumID: 0},
		{Artist: "Artist", Title: "Two", Album: "Album", Duration: "200", NeteaseSongID: 2, NeteaseAlbumID: 42},
	}
	if err := application.queueSubscriptionAlbum(jobID, "netease-777", "Album", tracks, true); err != nil {
		t.Fatal(err)
	}
	job, err := application.flows.Job(jobID)
	if err != nil || job == nil || job.ActiveTaskID == "" {
		t.Fatal(job, err)
	}
	task, err := application.tasks.Get(job.ActiveTaskID)
	if err != nil || task == nil {
		t.Fatal(task, err)
	}
	raw, found, err := application.tasks.Data(task.ID, "arguments", 0)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	plan, err := decodePlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	if plan.NeteaseAlbumID != 0 || strings.HasPrefix(plan.Identity.SubjectID, "netease:album:") {
		t.Fatalf("mixed album IDs were treated as one album: %+v", plan)
	}
}
