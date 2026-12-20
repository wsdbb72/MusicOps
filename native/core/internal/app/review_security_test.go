package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestArtworkBodyOverrideRejectsLocalPrivateAndMetadataHosts(t *testing.T) {
	application := newApp(t)
	bad := []string{
		"http://127.0.0.1:8080",
		"http://localhost:8080",
		"http://[::1]:8080",
		"http://10.0.0.1",
		"http://192.168.1.10",
		"http://169.254.169.254",
		"https://169.254.169.254",
		"https://metadata.google.internal",
		"https://lrcapi",
		"https://127.1",
		"https://2130706433",
		"https://0x7f000001",
		"https://0177.0.0.1",
		"https://169.254.169.254",
		"https://100.64.1.1",
	}
	for _, base := range bad {
		if _, _, err := application.artworkTargets(base, ""); err == nil {
			t.Fatalf("lyrics override accepted non-public base %q", base)
		}
		if _, _, err := application.artworkTargets("", base); err == nil {
			t.Fatalf("cover override accepted non-public base %q", base)
		}
	}
	if _, _, err := application.artworkTargets("https://lyrics.example.com", ""); err != nil {
		t.Fatalf("public override rejected: %v", err)
	}
}

func TestArtworkPublicOverrideRejectsLoopbackDNSAndEnvProxy(t *testing.T) {
	proxyCalled := atomic.Bool{}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalled.Store(true)
		http.Error(w, "proxy should not be used", http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("HTTP_PROXY", proxy.URL)
	previous := artworkLookupNetIP
	artworkLookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	t.Cleanup(func() { artworkLookupNetIP = previous })
	target := artworkTarget{URL: "https://loopback-resolve.example/lyrics", PublicOnly: true}
	if _, _, err := artworkGET(context.Background(), target, url.Values{}); err == nil {
		t.Fatal("public override accepted a domain resolving to 127.0.0.1")
	}
	if proxyCalled.Load() {
		t.Fatal("public override request went through environment proxy")
	}
	artworkLookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	target.URL = "https://metadata-resolve.example/lyrics"
	if _, _, err := artworkGET(context.Background(), target, url.Values{}); err == nil {
		t.Fatal("public override accepted a domain resolving to metadata address")
	}
	if proxyCalled.Load() {
		t.Fatal("public override request unexpectedly used environment proxy")
	}
}

func TestArtworkRedirectRejectsPrivateMetadataHop(t *testing.T) {
	application := newApp(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/lyrics" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer server.Close()
	saveLyricsService(t, application, server.URL, "", "")
	if _, _, err := application.fetchArtwork("", "", "Artist", "Album", "Song"); err == nil {
		t.Fatal("redirect to link-local metadata address was accepted")
	}
}

func TestSearchCredentialRollbackKeepsNewerVersion(t *testing.T) {
	application := newApp(t)
	oldCookie := application.remember("job-cas", "session=old")
	oldDic := application.rememberDownload("job-cas", "dicmusic", "dic-old")
	oldOrpheus := application.rememberDownload("job-cas", "orpheus", "orp-old")
	if got := application.remember("job-cas", "session=new"); got <= oldCookie {
		t.Fatalf("generation did not advance: old=%d new=%d", oldCookie, got)
	}
	application.forgetSearchVersions("job-cas", oldCookie, oldDic, oldOrpheus)
	if got := application.secret("job-cas"); got != "session=new" {
		t.Fatalf("stale rollback deleted newer cookie: %q", got)
	}
}

func TestConcurrentStartSearchSerializesCredentialRollback(t *testing.T) {
	application := newApp(t)
	application.mu.Lock()
	application.paused = true
	application.mu.Unlock()
	cookies := []string{"session=race-one", "session=race-two"}
	codes := make([]int, len(cookies))
	var wg sync.WaitGroup
	for i := range cookies {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := searchBody("album-race", "http://127.0.0.1:9", []string{"dicmusic"}, false)
			body["cookie"] = cookies[i]
			raw, _ := json.Marshal(body)
			request := httptest.NewRequest(http.MethodPost, "/v1/search", bytes.NewReader(raw))
			request.SetBasicAuth("musicops", "test-password-16b")
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			application.Handler().ServeHTTP(recorder, request)
			codes[i] = recorder.Code
		}()
	}
	wg.Wait()
	sort.Ints(codes)
	if codes[0] != http.StatusAccepted || codes[1] != http.StatusConflict {
		t.Fatalf("concurrent start codes = %v, want [202 409]", codes)
	}
	if got := application.secret("album-race"); got != cookies[0] && got != cookies[1] {
		t.Fatalf("winning credential was lost: %q", got)
	}
}

func TestConcurrentDownloadJobSerializesCredentials(t *testing.T) {
	application := newApp(t)
	wav := pcmWAV(100)
	torrent := buildTestTorrent(t, []testTorrentFile{{"01.wav", wav}})
	job := candidateJob(t, application, "album-dl-race", torrent)
	application.mu.Lock()
	application.paused = true
	application.mu.Unlock()
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range codes {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, _ := json.Marshal(downloadBody("http://127.0.0.1:1", "secret-pass"))
			request := httptest.NewRequest(http.MethodPost, "/v1/jobs/"+job.ID+"/download", bytes.NewReader(raw))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/jobs/{id}/download", application.downloadJob)
			mux.ServeHTTP(recorder, request)
			codes[i] = recorder.Code
		}()
	}
	wg.Wait()
	sort.Ints(codes)
	if codes[0] != http.StatusOK || codes[1] != http.StatusAccepted {
		t.Fatalf("concurrent download codes = %v, want [200 202]", codes)
	}
	if _, ok := application.qbittorrentSecret(job.ID); !ok {
		t.Fatal("winning download credentials were lost")
	}
}

func TestAutomationLyricsOnlySkipsAudioBackup(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	cover := jpegBody()
	server, _ := lrcAPIFake(t, "[00:01.00] auto lyrics", cover, "", "")
	saveLyricsServiceMode(t, application, server.URL, "embedded")
	_, full := writeScrapeFLAC(t, application, "automation-lyrics-only.flac", 2, flactags.Tags{
		Title: "Song", Artists: []string{"Artist"}, AlbumArtist: "Artist", Album: "Album",
		TrackNumber: 1, Date: "2026", Genre: "Pop",
	})
	raw, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := flactags.EmbedFrontCover(raw, cover)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, embedded, 0o600); err != nil {
		t.Fatal(err)
	}
	var backups atomic.Int32
	previous := backupFileHook
	backupFileHook = func(string) { backups.Add(1) }
	t.Cleanup(func() { backupFileHook = previous })

	if _, err := application.writeAutomationArtworkMode(context.Background(), full, false); err != nil {
		t.Fatal(err)
	}
	if backups.Load() != 0 {
		t.Fatalf("lyrics-only automation backed up the audio %d times", backups.Load())
	}
	if !hasLyricsSidecar(full) {
		t.Fatal("lyrics sidecar was not written")
	}
	after, err := os.ReadFile(full)
	if err != nil || !bytes.Equal(after, embedded) {
		t.Fatalf("lyrics-only automation changed the FLAC bytes: %v", err)
	}
}

func TestScrapeBatchLyricsOnlySkipsAudioBackup(t *testing.T) {
	application := newApp(t)
	fake := newFakeMusicBrainz(t, catalogCompletionSearch, scrapeDetailJSON, http.StatusOK)
	lyricsServer, _ := lrcAPIFake(t, "", nil, "", "")
	saveLyricsService(t, application, lyricsServer.URL, "", "")
	apiPath, full := writeScrapeFLAC(t, application, "scrape-lyrics-only.flac", 240.25, flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", AlbumArtist: "Some Artist",
		TrackNumber: 1, Date: "2019-01-02", Genre: "Ambient", Lyrics: "[00:01.00] user embedded lyric",
		// 目录身份标签已写入：这样本次刮削就是纯歌词补全，才符合
		// “不触碰音频字节”的断言。
		Raw: map[string][]string{
			"MUSICBRAINZ_RELEASEID":      {"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"},
			"MUSICBRAINZ_RELEASEGROUPID": {"bbbbbbbb-cccc-dddd-eeee-ffffffffffff"},
		},
	})
	var backups atomic.Int32
	previous := backupFileHook
	backupFileHook = func(string) { backups.Add(1) }
	t.Cleanup(func() { backupFileHook = previous })
	code, decoded := scrapePost(t, application, map[string]any{
		"paths": []string{apiPath}, "catalog_base_url": fake.server.URL,
		"with_artwork": true, "overwrite": false,
	})
	if code != http.StatusOK || decoded["failed"] != float64(0) {
		t.Fatal(code, decoded)
	}
	if backups.Load() != 0 {
		t.Fatalf("lyrics-only scrape backed up the audio %d times", backups.Load())
	}
	if !hasLyricsSidecar(full) {
		t.Fatal("lyrics sidecar was not written")
	}
}

func TestLibraryFilePageCacheInvalidatesOnLibraryChange(t *testing.T) {
	application := newApp(t)
	library := t.TempDir()
	first := filepath.Join(library, "01 first.flac")
	if err := os.WriteFile(first, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	post(t, application, "/v1/settings/library", map[string]any{"library_dir": library})
	files, total, _, err := application.libraryFilePage(0, 10)
	if err != nil || total != 1 || len(files) != 1 {
		t.Fatalf("initial page: total=%d files=%v err=%v", total, files, err)
	}
	second := filepath.Join(library, "02 second.flac")
	if err := os.WriteFile(second, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	application.invalidatePlaylistLibraryCache()
	files, total, _, err = application.libraryFilePage(0, 10)
	if err != nil || total != 2 || len(files) != 2 {
		t.Fatalf("page after invalidation: total=%d files=%v err=%v", total, files, err)
	}
}

func TestRelocationIndexFindsAlbumEntries(t *testing.T) {
	application := &App{}
	entries := []audiorelease.Entry{
		{RequestID: "r1", LibraryDir: "/music", File: "Old Album/01.flac"},
		{RequestID: "r2", LibraryDir: "/music", File: "Other Album/02.flac"},
	}
	index := buildRelocationIndex(application, entries)
	got := index.entriesUnder("/music/Old Album")
	if len(got) != 1 || got[0].entry.RequestID != "r1" {
		t.Fatalf("entriesUnder = %+v", got)
	}
}

func TestCatalogBaseURLOverrideRejectedInProduction(t *testing.T) {
	var called atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Store(true)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer server.Close()
	application := newApp(t)
	application.allowCatalogLoopbackOverride = false
	apiPath, _ := writeTaggedFLAC(t, application, "catalog-guard.flac", flactags.Tags{
		Title: "Opening", Artists: []string{"Some Artist"}, Album: "First Album", TrackNumber: 1,
	})
	code, decoded := mediaPost(t, application, "/v1/library/metadata", map[string]any{
		"path": apiPath, "artist": "Some Artist", "album": "First Album", "title": "Opening",
		"catalog_base_url": server.URL,
	})
	if code != http.StatusBadRequest || called.Load() {
		t.Fatalf("metadata override: code=%d called=%v body=%v", code, called.Load(), decoded)
	}
	scrapeCode, scrapeDecoded := scrapePost(t, application, map[string]any{
		"paths": []string{apiPath}, "catalog_base_url": server.URL,
	})
	if scrapeCode != http.StatusBadRequest || called.Load() {
		t.Fatalf("scrape override: code=%d called=%v body=%v", scrapeCode, called.Load(), scrapeDecoded)
	}
	if _, err := application.catalogOverrideBase("https://musicbrainz.org"); err == nil {
		t.Fatal("production accepted public catalog override")
	}
}

func TestFlacHasValidFrontCoverReadsOnlyMetadata(t *testing.T) {
	raw := syntheticFLAC(t, false)
	embedded, err := flactags.EmbedFrontCover(raw, jpegBody())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "large-cover.flac")
	if err := os.WriteFile(path, embedded, 0o600); err != nil {
		t.Fatal(err)
	}
	// 追加 64 MiB 稀疏音频区；旧实现 os.ReadFile 会整文件分配，新实现只读 metadata。
	if err := os.Truncate(path, 64<<20); err != nil {
		t.Fatal(err)
	}
	before, after := new(runtime.MemStats), new(runtime.MemStats)
	runtime.GC()
	runtime.ReadMemStats(before)
	if !flacHasValidFrontCover(path) {
		t.Fatal("valid embedded front cover was not detected")
	}
	runtime.ReadMemStats(after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 8<<20 {
		t.Fatalf("cover check allocated %d bytes, likely read the entire FLAC", allocated)
	}
	if flacHasValidFrontCover(filepath.Join(t.TempDir(), "missing.flac")) {
		t.Fatal("missing file reported a valid cover")
	}
}

func TestCloseCancelsLifecycleAndWaitsForBackgroundJobs(t *testing.T) {
	root := t.TempDir()
	application, err := Open(filepath.Join(root, "state"), filepath.Join(root, "backups"), "test-password-16b")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	application.startBackgroundContext("lifecycle-test", func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release
	})
	<-started
	closed := make(chan error, 1)
	go func() { closed <- application.Close() }()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not cancel the App lifecycle context")
	}
	close(release)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close after background finished: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Close did not wait for background job")
	}
}

func TestWorkflowJobViewReusesProvidedTaskRead(t *testing.T) {
	job := workflow.Job{ID: "job-view", ActiveTaskID: "task-view", Stage: "identifying", ReviewKind: "search"}
	task := &taskrepo.Task{Spec: taskrepo.Spec{ID: "task-view"}, State: "running", Progress: 42.5, Phase: "search_phase", Message: "searching", UpdatedNS: 99}
	view := (&App{}).workflowJobViewWithTask(job, task, nil)
	if view.ExecutionState != "running" || view.TaskProgress != 42.5 || view.TaskPhase != "search_phase" || view.TaskMessage != "searching" || view.UpdatedNS != 99 {
		t.Fatalf("view = %+v", view)
	}
}

func TestSecretGenerationBoundedAndReuseSafe(t *testing.T) {
	application := newApp(t)
	for i := 0; i < maxSecretGenerations+200; i++ {
		jobID := "job-gen-" + strconv.Itoa(i)
		_ = application.remember(jobID, "session=one")
		_ = application.rememberDownload(jobID, "dicmusic", "dic")
	}
	application.mu.Lock()
	capSize := len(application.secretGen)
	application.mu.Unlock()
	if capSize > maxSecretGenerations+4 {
		t.Fatalf("secretGen grew unbounded with active entries: %d", capSize)
	}
	for i := 0; i < maxSecretGenerations+200; i++ {
		application.forget("job-gen-" + strconv.Itoa(i))
	}
	old := application.remember("job-reuse", "session=old")
	application.forget("job-reuse")
	fresh := application.remember("job-reuse", "session=new")
	if fresh <= old {
		t.Fatalf("generation reused after forget: old=%d new=%d", old, fresh)
	}
	application.forgetSearchVersions("job-reuse", old, 0, 0)
	if got := application.secret("job-reuse"); got != "session=new" {
		t.Fatalf("stale rollback after reuse deleted new cookie: %q", got)
	}
}

func TestStartBackgroundRejectedAfterLifecycleClosed(t *testing.T) {
	root := t.TempDir()
	application, err := Open(filepath.Join(root, "state"), filepath.Join(root, "backups"), "test-password-16b")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	application.startBackgroundContext("hold-close", func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		<-release
	})
	<-started
	closed := make(chan error, 1)
	go func() { closed <- application.Close() }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		application.lifeMu.Lock()
		isClosed := application.lifeClosed
		application.lifeMu.Unlock()
		if isClosed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Close did not mark lifecycle closed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	ran := atomic.Bool{}
	application.startBackgroundContext("late", func(context.Context) { ran.Store(true) })
	close(release)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Close did not finish")
	}
	if ran.Load() {
		t.Fatal("background task started after Close closed the lifecycle")
	}
	if snap := application.backgroundSnapshot(); len(snap) != 0 {
		t.Fatalf("late background task was tracked: %v", snap)
	}
}

func TestReviewWorkflowJobsProjectsReviewIDsAndExecutionState(t *testing.T) {
	application := newApp(t)
	torrent := buildTestTorrent(t, []testTorrentFile{{"01.wav", pcmWAV(100)}})
	job := candidateJob(t, application, "review-view", torrent)
	views, _, err := application.reviewWorkflowJobs(nil, 10)
	if err != nil || len(views) == 0 {
		t.Fatalf("reviewWorkflowJobs views=%v err=%v", views, err)
	}
	found := false
	for _, view := range views {
		for _, id := range view.NeedsReviewJobIDs {
			if id == job.ID {
				found = true
				if view.AIReviewEligible != (len(view.ReviewJobIDs) > 0) {
					t.Fatalf("AIReviewEligible=%v ReviewJobIDs=%v", view.AIReviewEligible, view.ReviewJobIDs)
				}
			}
		}
	}
	if !found {
		t.Fatalf("needs-review job %s missing from projected review list: %+v", job.ID, views)
	}
}

func TestConcurrentPlaylistReplacementCreatesSingleJob(t *testing.T) {
	application := newApp(t)
	application.mu.Lock()
	application.paused = true
	application.mu.Unlock()
	row := playlistTrack{Artist: "Artist", Album: "Album", Title: "Song", NeteaseSongID: 1, NeteaseAlbumID: 2}
	first, err := application.startPlaylistAlbumJob(context.Background(), nil, "pl-race-replace", []string{"dicmusic"}, 0, row, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.flows.Control("cancel-first-race", first, "cancel", application.now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range ids {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids[i], errs[i] = application.startPlaylistAlbumJob(context.Background(), nil, "pl-race-replace", []string{"dicmusic"}, 0, row, true, false)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if ids[0] == "" || ids[0] != ids[1] || ids[0] == first {
		t.Fatalf("replacement IDs = %v, first=%s", ids, first)
	}
	if !strings.Contains(ids[0], "-r-") {
		t.Fatalf("unexpected replacement ID %q", ids[0])
	}
}
