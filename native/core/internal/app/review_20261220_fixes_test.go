package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/trackersearch"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestSaveAIKeyRollbackRestoresOldHostOnSettingsFailure(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	old := defaultAISettings()
	old.BaseURL = "https://old.example/v1"
	old.Model = "old-model"
	if _, err := application.saveAISettings(old); err != nil {
		t.Fatal(err)
	}
	if _, err := application.vault.Set(aiKeyRef, "old-key", "old.example"); err != nil {
		t.Fatal(err)
	}
	original := persistAISettingsFromSave
	persistAISettingsFromSave = func(*App, func(*aiSettings) error) (aiSettings, error) {
		return aiSettings{}, errors.New("injected settings write failure")
	}
	defer func() { persistAISettingsFromSave = original }()

	rec := postCode(t, application, "/v1/settings/ai", map[string]any{
		"base_url": "https://new.example/v1", "api_key": "new-key",
	})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	saved, err := application.loadAISettings()
	if err != nil || saved.BaseURL != old.BaseURL {
		t.Fatalf("settings changed after failed save: %+v err=%v", saved, err)
	}
	key, found, err := application.vault.Get(aiKeyRef, "old.example")
	if err != nil || !found || key != "old-key" {
		t.Fatalf("old host key lost after rollback: key=%q found=%v err=%v", key, found, err)
	}
	if leaked, found, err := application.vault.Get(aiKeyRef, "new.example"); err == nil && found {
		t.Fatalf("old key bound to new host: %q", leaked)
	}
}

func seedCompletedRootWithLiveChild(t *testing.T, application *App, baseJobID string) string {
	t.Helper()
	application.mu.Lock()
	application.paused = true
	application.mu.Unlock()
	now := time.Now().UnixNano()
	plan, _ := json.Marshal(SearchPlan{RootJobID: baseJobID, Query: "Artist Album", ExpectedTitle: "Album", ExpectedArtist: "Artist"})
	if _, err := application.flows.Start("start-"+baseJobID, workflow.Start{
		JobID: baseJobID, BatchID: baseJobID, Scene: "playlist", Stage: "identifying", Label: "Artist - Album", Payload: plan,
		SourceTrackIDs: []string{"t1"}, MatchedCount: 1, NowNS: now,
	}); err != nil {
		t.Fatal(err)
	}
	token := claimAndBeginWorkflowTask(t, application, baseJobID, "identify", now+100)
	if _, err := application.flows.Complete("handoff-"+baseJobID, token, workflow.Complete{
		JobID: baseJobID, Edge: workflow.EdgeQueueSearch, TaskState: "completed", NowNS: now + 200,
		Evidence: []workflow.EvidenceInput{{ID: "identity-" + baseJobID, Kind: "api", Source: "musicbrainz", SubjectID: "release-sub", TracklistVerified: true, IdentityConfirmed: true, Payload: []byte("verified tracklist")}},
	}); err != nil {
		t.Fatal(err)
	}
	return "search:" + baseJobID
}

func TestSubscriptionReplacementFailureDoesNotCancelOldTask(t *testing.T) {
	application := newApp(t)
	playlistID, groupKey := "qqmusic-9001", "Album-A"
	baseJobID := subscriptionBaseJobID(playlistID, groupKey)
	liveChildID := seedCompletedRootWithLiveChild(t, application, baseJobID)
	// 让 queueSubscriptionAlbum 在写盘后读取站点设置时失败。
	if ok, err := application.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: siteSettingsKey, Absent: true}},
		[]dataengine.Mutation{{Key: siteSettingsKey, Value: []byte("{corrupt")}},
	); err != nil || !ok {
		t.Fatalf("seed corrupt site settings ok=%v err=%v", ok, err)
	}
	tracks := []playlistTrack{{Artist: "Artist", Album: "Album-A", Title: "Song", Duration: "180"}}
	if _, _, err := application.queueSubscriptionAlbumGroup(playlistID, groupKey, "Album-A", tracks, false, &subscriptionReusableCache{}); err == nil {
		t.Fatal("queueSubscriptionAlbumGroup unexpectedly succeeded")
	}
	child, err := application.flows.Job(liveChildID)
	if err != nil || child == nil {
		t.Fatalf("child=%+v err=%v", child, err)
	}
	if child.CancelRequested || child.Stage == "cancelled" {
		t.Fatalf("old task was cancelled before replacement creation succeeded: %+v", child)
	}
}

func TestSubscriptionReplacementConcurrentEnqueueIsSerialized(t *testing.T) {
	application := newApp(t)
	playlistID, groupKey := "qqmusic-9002", "Album-B"
	baseJobID := subscriptionBaseJobID(playlistID, groupKey)
	seedCompletedRootWithLiveChild(t, application, baseJobID)
	tracks := []playlistTrack{{Artist: "Artist", Album: "Album-B", Title: "Song", Duration: "180"}}
	type outcome struct {
		id  string
		err error
	}
	start := make(chan struct{})
	out := make(chan outcome, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			id, _, err := application.queueSubscriptionAlbumGroup(playlistID, groupKey, "Album-B", tracks, false, &subscriptionReusableCache{})
			out <- outcome{id: id, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(out)
	ids := map[string]bool{}
	for item := range out {
		if item.err != nil {
			t.Fatalf("concurrent replacement failed: %v", item.err)
		}
		ids[item.id] = true
	}
	if len(ids) != 1 {
		t.Fatalf("concurrent enqueue created multiple replacement ids: %v", ids)
	}
}

func TestRunAutomatedScrapeDoesNotResurrectInvalidatedOrReusedCache(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	path := filepath.Join(root, "Artist", "Album", "01 Song.flac")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	key := automationCacheKey(root, path)
	if err := application.saveLibraryAutomationScanCache(libraryAutomationScanDocument{
		Version: libraryAutomationScanVersion, Root: root,
		Files: map[string]cachedLibraryScan{key: {Title: "Old"}},
	}); err != nil {
		t.Fatal(err)
	}
	original := automationScanFile
	defer func() { automationScanFile = original }()

	scanned := make(chan struct{})
	release := make(chan struct{})
	registered := make(chan bool, 1)
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		application.scanInvalidMu.Lock()
		active := application.scanActivePaths[scanCacheInvalidationPath(input.path)] > 0
		application.scanInvalidMu.Unlock()
		registered <- active
		close(scanned)
		<-release
		return libraryAutomationScanResult{input: input, ok: true,
			entry: cachedLibraryScan{Title: "Fresh", MetadataVersion: libraryAutomationMetadataVersion}}
	}
	done := make(chan struct{})
	go func() {
		application.runAutomatedScrape(context.Background(), root, []string{path}, false)
		close(done)
	}()
	<-scanned
	if !<-registered {
		t.Fatal("scan worker started before scan cache invalidation tracking registered")
	}
	application.invalidateLibraryAutomationScanEntries(path)
	close(release)
	<-done
	loaded := application.loadLibraryAutomationScanCache(root)
	if _, exists := loaded.Files[key]; exists {
		t.Fatalf("invalidated scan cache entry was resurrected: %+v", loaded.Files)
	}

	// 复用旧缓存的结果只读不写回，不能把缓存里的旧值改写成另一个快照。
	if err := application.saveLibraryAutomationScanCache(libraryAutomationScanDocument{
		Version: libraryAutomationScanVersion, Root: root,
		Files: map[string]cachedLibraryScan{key: {Title: "Cached"}},
	}); err != nil {
		t.Fatal(err)
	}
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		return libraryAutomationScanResult{input: input, ok: true, reused: true, entry: cachedLibraryScan{Title: "MutatedReused"}}
	}
	application.runAutomatedScrape(context.Background(), root, []string{path}, false)
	loaded = application.loadLibraryAutomationScanCache(root)
	if got := loaded.Files[key].Title; got != "Cached" {
		t.Fatalf("reused result rewrote scan cache: %q", got)
	}
}

func TestGelatoPenguinsGameAliasRequiresFullIdentity(t *testing.T) {
	plan := SearchPlan{ExpectedArtist: "Gelato", ExpectedTitle: "野狼王的士高", PlaylistTrack: "兔子舞", ExpectedDuration: 241}
	good := streamSong{Name: "Penguin's Game", Artist: "Gelato", Album: "Penguin's Game", Duration: 241}
	if !streamTitleIdentityMatches(plan, good) || !streamPlaylistCardMatches(plan, good) {
		t.Fatal("valid Gelato bilingual release was rejected")
	}
	wrongArtist := good
	wrongArtist.Artist = "Other Artist"
	wrongAlbum := good
	wrongAlbum.Album = "Other Album"
	wrongDuration := good
	wrongDuration.Duration = 300
	for name, song := range map[string]streamSong{"artist": wrongArtist, "album": wrongAlbum, "duration": wrongDuration} {
		if streamTitleIdentityMatches(plan, song) || streamPlaylistCardMatches(plan, song) {
			t.Fatalf("Penguin's Game bypassed %s constraint", name)
		}
	}
}

func TestSaveCookieConcurrentSerializedAndRevisionConsistent(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	values := []string{"cookie-a", "cookie-b", "cookie-c", "cookie-d"}
	start := make(chan struct{})
	errs := make(chan error, len(values))
	var wg sync.WaitGroup
	for _, value := range values {
		wg.Add(1)
		go func(v string) {
			defer wg.Done()
			<-start
			payload := `[{"name":"session","value":"` + v + `","domain":"dicmusic.com","path":"/","secure":false,"httpOnly":false}]`
			raw, _ := json.Marshal(map[string]any{"site": "dicmusic", "cookie_json": payload})
			request := httptest.NewRequest(http.MethodPost, "/v1/settings/cookies", bytes.NewReader(raw))
			request.SetBasicAuth("musicops", "test-password-16b")
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			application.Handler().ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK {
				errs <- errors.New(recorder.Body.String())
				return
			}
			errs <- nil
		}(value)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	settings, err := application.loadCookieSettings()
	if err != nil {
		t.Fatal(err)
	}
	state := settings.Sites["dicmusic"]
	if !state.Saved {
		t.Fatal("cookie state not saved")
	}
	ref := cookieRef("dicmusic")
	if revision := application.vault.Revision(ref); state.Revision != revision {
		t.Fatalf("cookie state revision %d does not match vault revision %d", state.Revision, revision)
	}
	encoded, found, err := application.vault.Get(ref, "dicmusic.com")
	if err != nil || !found {
		t.Fatalf("saved cookie missing: found=%v err=%v", found, err)
	}
	if !strings.Contains(encoded, `"cookie-`) {
		t.Fatalf("saved cookie content unexpected: %q", encoded)
	}
}

func TestLegacyUnobservedSelectedCandidateIsNotInjected(t *testing.T) {
	plan := SearchPlan{SelectedSite: "dicmusic", SelectedCandidateID: "dicmusic:999"}
	observations := map[string]trackersearch.Observation{
		"dicmusic": {Source: "dicmusic", Status: "OK", Candidates: []trackersearch.Candidate{{CandidateID: "dicmusic:11", Title: "Album", Artists: []string{"Artist"}}}},
	}
	validated, ok := selectObservedPlanCandidate(plan, observations)
	if ok || validated.SelectedCandidateID != "" || len(acquireCandidateOrder(validated)) != 0 {
		t.Fatalf("unobserved selected candidate survived: plan=%+v order=%+v", validated, acquireCandidateOrder(validated))
	}
	// observations 缺少 SelectedSite 键同样失败关闭，不能放行外部注入 ID。
	missingSite, ok := selectObservedPlanCandidate(plan, map[string]trackersearch.Observation{})
	if ok || missingSite.SelectedCandidateID != "" || len(acquireCandidateOrder(missingSite)) != 0 {
		t.Fatalf("missing site observation kept selected candidate: plan=%+v order=%+v", missingSite, acquireCandidateOrder(missingSite))
	}
	if got := acquireCandidateOrder(SearchPlan{SelectedSite: "dicmusic", SelectedCandidateID: "dicmusic:999"}); len(got) != 0 {
		t.Fatalf("bare selected candidate was injected: %+v", got)
	}
	observed := SearchPlan{SelectedSite: "dicmusic", SelectedCandidateID: "dicmusic:11"}
	validated, ok = selectObservedPlanCandidate(observed, observations)
	if !ok || len(acquireCandidateOrder(validated)) != 1 || acquireCandidateOrder(validated)[0].CandidateID != "dicmusic:11" {
		t.Fatalf("observed candidate was not preserved: %+v order=%+v", validated, acquireCandidateOrder(validated))
	}
}

func TestGenericFFmpegMetadataArgsSkipALBUMARTISTS(t *testing.T) {
	args := genericFFmpegMetadataArgs("/music/song.mp3", "/music/.tmp.mp3", map[string][]string{
		"ARTISTS": {"A", "B"}, "ALBUMARTISTS": {"A", "B"}, "TITLE": {"Song"},
	})
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "artists=") || strings.Contains(joined, "albumartists=") {
		t.Fatalf("non-FLAC args wrote non-standard artist list keys: %v", args)
	}
	if !strings.Contains(joined, "title=Song") {
		t.Fatalf("title missing: %v", args)
	}
}

func TestWriteGenericTagsSkipsALBUMARTISTSReturnedFields(t *testing.T) {
	installFakeFFmpegStreamHash(t)
	path := filepath.Join(t.TempDir(), "song.mp3")
	if err := os.WriteFile(path, []byte("placeholder audio bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	written, err := writeGenericTags(context.Background(), path, map[string][]string{
		"ARTISTS": {"A", "B"}, "ALBUMARTISTS": {"A", "B"}, "TITLE": {"Song"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(written, ",") != "title" {
		t.Fatalf("non-FLAC written fields = %v, want only title", written)
	}
}

func TestRunAutomatedScrapeDeletesEntryInvalidatedBeforeFlushCASWhenKeyAbsent(t *testing.T) {
	application := newApp(t)
	root := t.TempDir()
	path := filepath.Join(root, "Artist", "Album", "01 Song.flac")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	key := automationCacheKey(root, path)
	otherPath := filepath.Join(root, "other.flac")
	if err := os.WriteFile(otherPath, []byte("other-audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 原缓存文档存在，但不包含该路径键。
	if err := application.saveLibraryAutomationScanCache(libraryAutomationScanDocument{
		Version: libraryAutomationScanVersion, Root: root,
		Files: map[string]cachedLibraryScan{"other.flac": {Title: "Other"}},
	}); err != nil {
		t.Fatal(err)
	}
	originalScan := automationScanFile
	originalHook := scanCacheBeforeCommit
	defer func() {
		automationScanFile = originalScan
		scanCacheBeforeCommit = originalHook
	}()
	automationScanFile = func(ctx context.Context, input libraryAutomationScanInput) libraryAutomationScanResult {
		return libraryAutomationScanResult{input: input, ok: true, entry: cachedLibraryScan{Title: "StaleSnapshot"}}
	}
	beforeCommit := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	scanCacheBeforeCommit = func() {
		once.Do(func() {
			close(beforeCommit)
			<-release
		})
	}
	done := make(chan struct{})
	go func() {
		application.runAutomatedScrape(context.Background(), root, []string{path, otherPath}, false)
		close(done)
	}()
	<-beforeCommit
	application.invalidateLibraryAutomationScanEntries(path)
	close(release)
	<-done
	loaded := application.loadLibraryAutomationScanCache(root)
	if _, exists := loaded.Files[key]; exists {
		t.Fatalf("stale entry was resurrected after invalidation before CAS: %+v", loaded.Files)
	}
	if _, exists := loaded.Files["other.flac"]; !exists {
		t.Fatalf("unrelated cache entry was lost: %+v", loaded.Files)
	}
	if application.scanCacheInvalidationGeneration(path) != 0 {
		t.Fatal("scan invalidation generation was not cleaned up after scan")
	}
}

func TestSubscriptionReusingReplacementSupersedesLeftoverOldFamily(t *testing.T) {
	application := newApp(t)
	playlistID, groupKey := "qqmusic-9003", "Album-C"
	baseJobID := subscriptionBaseJobID(playlistID, groupKey)
	liveChildID := seedCompletedRootWithLiveChild(t, application, baseJobID)
	existing, err := application.flows.Job(baseJobID)
	if err != nil || existing == nil {
		t.Fatalf("base job=%+v err=%v", existing, err)
	}
	replacementID, reused, err := application.replacementPlaylistJobID(baseJobID, existing.Revision)
	if err != nil || reused {
		t.Fatalf("replacement id=%q reused=%v err=%v", replacementID, reused, err)
	}
	tracks := []playlistTrack{{Artist: "Artist", Album: "Album-C", Title: "Song", Duration: "180"}}
	if err := application.queueSubscriptionAlbum(replacementID, playlistID, "Album-C", tracks, false); err != nil {
		t.Fatal(err)
	}
	childBefore, err := application.flows.Job(liveChildID)
	if err != nil || childBefore == nil || childBefore.CancelRequested || childBefore.Stage == "cancelled" {
		t.Fatalf("old child unexpectedly cancelled before reuse: %+v err=%v", childBefore, err)
	}
	reusedID, reusable, err := application.queueSubscriptionAlbumGroup(playlistID, groupKey, "Album-C", tracks, false, &subscriptionReusableCache{})
	if err != nil || !reusable || reusedID != replacementID {
		t.Fatalf("replacement reuse id=%q reusable=%v err=%v want=%q", reusedID, reusable, err, replacementID)
	}
	childAfter, err := application.flows.Job(liveChildID)
	if err != nil || childAfter == nil {
		t.Fatalf("old child=%+v err=%v", childAfter, err)
	}
	if !childAfter.CancelRequested && childAfter.Stage != "cancelled" {
		t.Fatalf("leftover old family task still live after replacement reuse: %+v", childAfter)
	}
}
