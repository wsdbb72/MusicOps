package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestRetryRemainingUsesTheRecordedBackoff(t *testing.T) {
	now := time.Unix(0, 1_000)
	if got := RetryRemaining(1_000, 600, now); got != 600*time.Second {
		t.Fatal(got)
	}
	if got := RetryRemaining(1_000, 600, now.Add(601*time.Second)); got != 0 {
		t.Fatal(got)
	}
}

func TestSearchHitQueuesAcquisitionWithoutADownloadExecutor(t *testing.T) {
	hits := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-MusicOps-Site") {
		case "dicmusic":
			switch r.URL.Query().Get("action") {
			case "torrent":
				io.WriteString(w, `{"status":"success","response":{"group":{"id":10},"torrent":{"id":"11","isPersonalFreeleech":true}}}`)
			case "download":
				io.WriteString(w, sampleTorrent)
			default:
				if strings.HasPrefix(r.URL.Path, "/download.php") {
					io.WriteString(w, sampleTorrent)
					return
				}
				io.WriteString(w, `{"status":"success","response":{"currentPage":1,"pages":1,"results":[{"groupId":10,"groupName":"Example &amp; Test","artist":"Artist","torrents":[{"torrentId":11,"format":"FLAC","encoding":"Lossless","seeders":3}]}]}}`)
			}
		case "open.cd":
			io.WriteString(w, `<html><a href="logout.php">logout</a><div>没有种子</div></html>`)
		default:
			io.WriteString(w, `{"status":"success","response":{"results":[],"pages":1}}`)
		}
	}))
	defer hits.Close()
	application := newApp(t)
	body := searchBody("album-exact", hits.URL, []string{"open.cd", "dicmusic", "orpheus", "redacted"}, false)
	body["dicmusic_authkey"] = "sentinel-dic-auth"
	response := post(t, application, "/v1/search", body)
	if response["downloaded"] != false || response["python"] != false || response["production_verified"] != false {
		t.Fatal(response)
	}
	searchJob := waitJob(t, application, "search:album-exact", "completed")
	if searchJob.SearchAction != "queue_request" {
		t.Fatal(searchJob)
	}
	child := waitJob(t, application, "process:search:album-exact", "needs_review")
	if child.ReviewKind != "candidate" || !strings.Contains(child.Message, "尚未下载") || strings.Contains(child.Message, "已入库") {
		t.Fatal(child)
	}
	if dirContains(t, application.Dir, "cookie-secret-not-stored") {
		t.Fatal("cookie was written to the native store")
	}
}

func TestRateLimitSchedulesPersistedRetryWithoutBlockingWorker(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	application := newApp(t)
	var waited time.Duration
	application.Wait = func(_ context.Context, delay time.Duration) error {
		waited = delay
		return nil
	}
	post(t, application, "/v1/search", searchBody("album-limit", server.URL, []string{"dicmusic"}, false))
	deadline := time.Now().Add(10 * time.Second)
	var job workflow.Job
	for time.Now().Before(deadline) {
		inspection := inspect(t, application, "search:album-limit")
		job = inspection.Job
		if job.SearchRetryCount == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if job.Stage != "searching" || job.SearchRetryCount != 1 || job.SearchRetryAfterSec < 30 || waited != 0 || calls.Load() != 1 {
		t.Fatal(job.Stage, job.SearchRetryCount, job.SearchRetryAfterSec, waited, calls.Load())
	}
	page, err := application.tasks.List("identify", "queued", nil, 200)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, task := range page.Tasks {
		if task.ID == "stage:search:album-limit:retry:1" {
			found = task.NotBeforeNS > time.Now().UnixNano()
		}
	}
	if !found {
		t.Fatalf("future retry not persisted in queued lane: %+v", page.Tasks)
	}
}

func TestAuthFailureStaysInReview(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	application := newApp(t)
	post(t, application, "/v1/search", searchBody("album-auth", server.URL, []string{"dicmusic"}, false))
	job := waitJob(t, application, "search:album-auth", "needs_review")
	if job.SearchAction != "review_search" || job.ReviewKind != "search" {
		t.Fatal(job)
	}
	inspection := inspect(t, application, "search:album-auth")
	if len(inspection.Children) != 0 {
		t.Fatal(inspection.Children)
	}
}

func TestAlbumSceneStartsWithoutPlaylistCounts(t *testing.T) {
	application := newApp(t)
	body := searchBody("album-upgrade", "http://127.0.0.1:9", nil, false)
	body["scene"] = "upgrade"
	body["source_track_ids"] = []string{}
	body["cookie"] = ""
	accepted := post(t, application, "/v1/search", body)
	if accepted["downloaded"] != false || accepted["python"] != false {
		t.Fatal(accepted)
	}
	job := waitJob(t, application, "search:album-upgrade", "needs_review")
	if job.SearchAction != "review_search" {
		t.Fatal(job)
	}
}

func TestFreeTorrentIsStoredWithoutPublishingTheAlbum(t *testing.T) {
	torrent := []byte(sampleTorrent)
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/download.php") {
			downloads.Add(1)
			if r.URL.Query().Get("usetoken") != "" {
				t.Fatal("free download used a token")
			}
			w.Write(torrent)
			return
		}
		if r.URL.Path == "/details.php" {
			io.WriteString(w, `<tr id="torrent11"><td><strong class="tl_free">免费</strong></td></tr>`)
			return
		}
		io.WriteString(w, `<html><a href="logout.php">logout</a><table><tr><td><table><tr><td><a href="details.php?id=11" title="Album">Album</a></td></tr></table></td><td>100 MiB</td></tr></table></html>`)
	}))
	defer server.Close()
	application := newApp(t)
	body := searchBody("album-free", server.URL, []string{"open.cd"}, false)
	body["expected_title"] = "Album"
	body["free_confirmed"] = false
	post(t, application, "/v1/search", body)
	searchJob := waitJob(t, application, "search:album-free", "completed")
	if searchJob.SearchAction != "queue_request" {
		t.Fatal(searchJob)
	}
	job := waitJob(t, application, "process:search:album-free", "needs_review")
	if downloads.Load() != 1 || job.ReviewKind != "candidate" || !strings.Contains(job.Message, "尚未入库") || strings.Contains(job.Message, "已入库") {
		t.Fatal(downloads.Load(), job)
	}
	matches, err := filepath.Glob(filepath.Join(application.Dir, "torrents", "*.torrent"))
	if err != nil || len(matches) != 1 {
		t.Fatal(matches, err)
	}
}

func TestUnknownBalanceDoesNotRequestATokenDownload(t *testing.T) {
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if noteTokenEvidence(w, r) {
			return
		}
		if r.URL.Query().Get("action") == "download" {
			downloads.Add(1)
		}
		io.WriteString(w, gazelleHit("11"))
	}))
	defer server.Close()
	application := newApp(t)
	body := searchBody("album-token", server.URL, []string{"dicmusic"}, false)
	body["token_cost"] = 1
	body["budget"] = 1
	post(t, application, "/v1/search", body)
	job := waitJob(t, application, "process:search:album-token", "needs_review")
	if downloads.Load() != 0 || job.ReviewKind != "token" || !strings.Contains(job.Message, "尚未下载") {
		t.Fatal(downloads.Load(), job)
	}
}

func TestTokenFetchStaysUnreconciled(t *testing.T) {
	torrent := []byte("d8:announce12:http://a.com4:infod6:lengthi1e4:name4:test12:piece lengthi16384e6:pieces20:01234567890123456789ee")
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if noteTokenEvidence(w, r) {
			return
		}
		if r.URL.Query().Get("action") == "index" {
			if r.URL.Query().Get("usetoken") != "" {
				t.Fatal("balance read used a token")
			}
			io.WriteString(w, `{"status":"success","response":{"id":7,"userstats":{"tokens":4}}}`)
			return
		}
		if r.URL.Query().Get("action") == "download" {
			query = r.URL.RawQuery
			w.Write(torrent)
			return
		}
		io.WriteString(w, gazelleHit("11"))
	}))
	defer server.Close()
	application := newApp(t)
	body := searchBody("album-spend", server.URL, []string{"dicmusic"}, false)
	body["token_cost"] = 1
	body["budget"] = 1
	body["balance_known"] = false
	body["balance"] = 0
	body["dicmusic_authkey"] = "sentinel-dic-auth"
	post(t, application, "/v1/search", body)
	job := waitJob(t, application, "process:search:album-spend", "needs_review")
	parsed, err := url.ParseQuery(query)
	if err != nil || parsed.Get("action") != "download" || parsed.Get("id") != "11" || parsed.Get("usetoken") != "1" || parsed.Get("authkey") != "sentinel-dic-auth" || parsed.Get("torrent_pass") != "" || job.ErrorClass != "TOKEN_PENDING_RECONCILE" || job.ReviewKind != "candidate" || !strings.Contains(job.Message, "尚未下载") {
		t.Fatal(job.ErrorClass, job.ReviewKind, job.Message)
	}
	if dirContains(t, application.Dir, "sentinel-dic-auth") {
		t.Fatal("download authenticator was written")
	}
	matches, err := filepath.Glob(filepath.Join(application.Dir, "torrents", "*.torrent"))
	if err != nil || len(matches) != 1 {
		t.Fatal(matches, err)
	}
}

// realPath resolves a path the way the handlers report it: Windows temp
// directories can come back with an 8.3 short name (RUNNER~1), so comparing a
// constructed path with a returned one needs both sides resolved.
func realPath(t *testing.T, path string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != "" {
		return resolved
	}
	return filepath.Clean(path)
}

func newApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	application, err := Open(filepath.Join(dir, "state"), filepath.Join(dir, "backups"), "test-password-16b")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(application.Backup, 0700); err != nil {
		t.Fatal(err)
	}
	// Tests use the bundled bridge seam; direct JOOX resolution is exercised
	// separately with an injected transport.
	application.jooxAPIBaseURL = "http://127.0.0.1:1"
	application.lyricsFallbackBase = "http://127.0.0.1:1"
	application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}
	application.allowCatalogLoopbackOverride = true
	t.Cleanup(func() {
		if err := application.Close(); err != nil {
			t.Errorf("close application: %v", err)
		}
	})
	return application
}

func TestOpenReportsStartupStagesAndHealthReadsStore(t *testing.T) {
	root := t.TempDir()
	var mu sync.Mutex
	stages := map[string]bool{}
	application, err := OpenWithLogger(filepath.Join(root, "state"), filepath.Join(root, "backups"), "test-password-16b", func(stage, detail string) {
		if strings.Contains(detail, "test-password") {
			t.Errorf("startup log leaked the password")
		}
		mu.Lock()
		stages[stage] = true
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	mu.Lock()
	copied := make(map[string]bool, len(stages))
	for stage, ok := range stages {
		copied[stage] = ok
	}
	mu.Unlock()
	for _, stage := range []string{"native_store_open", "native_store_ready", "scheduler_start", "ready"} {
		if !copied[stage] {
			t.Fatalf("missing startup stage %s: %v", stage, copied)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"scheduler_stopping":false`) || !strings.Contains(recorder.Body.String(), `"auto_review"`) {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
}

func searchBody(jobID, base string, sites []string, streaming bool) map[string]any {
	return map[string]any{
		"job_id": jobID, "batch_id": "batch-1", "scene": "playlist", "query": "Artist Album",
		"expected_title": "Example & Test", "source_track_ids": []string{"track-1"},
		"enabled_sites": sites, "streaming_enabled": streaming, "synthetic": true, "base_url": base,
		"cookie":   "session=cookie-secret-not-stored",
		"identity": map[string]any{"evidence_id": "ev-catalog", "kind": "catalog", "source": "musicbrainz", "subject_id": "release-1", "tracklist_verified": true, "identity_confirmed": true, "payload": "catalogue-row"},
	}
}

func post(t *testing.T, application *App, path string, body map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(body)
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusAccepted && recorder.Code != http.StatusOK {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func waitJob(t *testing.T, application *App, id, stage string) workflow.Job {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var last workflow.Inspection
	for time.Now().Before(deadline) {
		last = inspect(t, application, id)
		if last.Job.Stage == stage {
			return last.Job
		}
		if last.Job.Stage == "failed" || last.Job.Stage == "needs_review" && stage != "needs_review" {
			t.Fatal(last.Job)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(id, last.Job)
	return workflow.Job{}
}

func inspect(t *testing.T, application *App, id string) workflow.Inspection {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/v1/jobs/"+id, nil)
	request.SetBasicAuth("musicops", "test-password-16b")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code == http.StatusNotFound {
		return workflow.Inspection{}
	}
	if recorder.Code != http.StatusOK {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
	var decoded struct {
		Inspection workflow.Inspection `json:"inspection"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded.Inspection
}

func dirContains(t *testing.T, dir, needle string) bool {
	t.Helper()
	found := false
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte(needle)) {
			found = true
		}
		return nil
	})
	return found
}

func TestEffectiveEnabledSitesHonorsGlobalDisableAndIntersection(t *testing.T) {
	application := newApp(t)
	legacy := SearchPlan{
		SelectedSite:        "open.cd",
		SelectedCandidateID: "open.cd:1",
		AcquireCandidates:   []AcquireCandidate{{Site: "open.cd", CandidateID: "open.cd:1"}},
	}
	if got := application.effectiveEnabledSites(legacy); len(got) != 1 || got[0] != "open.cd" {
		t.Fatalf("legacy candidate site without saved settings = %v", got)
	}
	if got := application.effectiveEnabledSites(SearchPlan{EnabledSites: []string{"open.cd"}}); len(got) != 1 || got[0] != "open.cd" {
		t.Fatalf("explicit plan without saved settings = %v", got)
	}
	post(t, application, "/v1/sites", map[string]any{"enabled_sites": []string{"open.cd"}})
	if got := application.effectiveEnabledSites(SearchPlan{EnabledSites: []string{"open.cd", "dicmusic"}}); len(got) != 1 || got[0] != "open.cd" {
		t.Fatalf("saved/plan intersection = %v", got)
	}
	candidates := application.allowedAcquireCandidateOrder(SearchPlan{
		EnabledSites:        []string{"open.cd", "dicmusic"},
		SelectedSite:        "dicmusic",
		SelectedCandidateID: "dicmusic:9",
		AcquireCandidates: []AcquireCandidate{
			{Site: "open.cd", CandidateID: "open.cd:1"},
			{Site: "dicmusic", CandidateID: "dicmusic:9"},
		},
	})
	if len(candidates) != 1 || candidates[0].Site != "open.cd" {
		t.Fatalf("acquisition did not honor the saved/plan intersection: %v", candidates)
	}
	post(t, application, "/v1/sites", map[string]any{"enabled_sites": []string{}})
	if got := application.effectiveEnabledSites(SearchPlan{EnabledSites: []string{"open.cd", "dicmusic"}}); len(got) != 0 {
		t.Fatalf("global empty allowlist did not override an old plan: %v", got)
	}
	if application.siteEnabledForPlan(SearchPlan{EnabledSites: []string{"open.cd"}}, "open.cd") {
		t.Fatal("global empty allowlist did not block an old persisted site")
	}
	if got := application.allowedAcquireCandidateOrder(SearchPlan{
		EnabledSites:        []string{"open.cd"},
		SelectedSite:        "open.cd",
		SelectedCandidateID: "open.cd:1",
	}); len(got) != 0 {
		t.Fatalf("old persisted candidate survived global disable: %v", got)
	}
	if _, err := application.fetchTorrent(context.Background(), nil, SearchPlan{
		RootJobID: "global-disable-fetch", EnabledSites: []string{"open.cd"}, Synthetic: true,
	}, "open.cd", "1", false); err != errTrackerGloballyDisabled {
		t.Fatalf("torrent fetch crossed the global disable: %v", err)
	}
}

func TestLargeQueuedBacklogDoesNotDelaySchedulerStart(t *testing.T) {
	previousDelay := startupQueuedReconcilePageDelay
	startupQueuedReconcilePageDelay = 200 * time.Millisecond
	defer func() { startupQueuedReconcilePageDelay = previousDelay }()

	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	backupDir := filepath.Join(root, "backups")

	seed, err := Open(stateDir, backupDir, "test-password-16b")
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour).UnixNano()
	for i := 0; i < 1200; i++ {
		id := "backlog-" + strconv.Itoa(i)
		spec := taskrepo.Spec{
			ID: id, Command: workflow.CommandSearch, Lane: "identify",
			Priority: workflow.DefaultPriority, CreatedNS: int64(1000 + i), NotBeforeNS: future,
		}
		if _, err := seed.tasks.Enqueue("seed-backlog-"+strconv.Itoa(i), spec, []byte(`{"schema":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	stages := map[string]bool{}
	reconcileDone := make(chan struct{})
	var finishOnce sync.Once
	logger := func(stage, detail string) {
		mu.Lock()
		stages[stage] = true
		mu.Unlock()
		if strings.Contains(detail, "queued reconciliation finished") || strings.Contains(detail, "queued reconciliation failed") || strings.Contains(detail, "superseded queued task") {
			finishOnce.Do(func() { close(reconcileDone) })
		}
	}
	application, err := OpenWithLogger(stateDir, backupDir, "test-password-16b", logger)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	schedulerStarted := stages["scheduler_start"] && stages["ready"]
	mu.Unlock()
	if !schedulerStarted {
		t.Fatalf("scheduler_start/ready missing at Open return: %v", stages)
	}
	select {
	case <-reconcileDone:
		t.Fatal("queued backlog reconciliation finished synchronously before Open returned")
	default:
	}
	closed := make(chan error, 1)
	startedClose := time.Now()
	go func() { closed <- application.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("close: %v", err)
		}
		if elapsed := time.Since(startedClose); elapsed > 5*time.Second {
			t.Fatalf("Close waited %s for canceled background reconciliation", elapsed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not cancel background queued reconciliation promptly")
	}
}
