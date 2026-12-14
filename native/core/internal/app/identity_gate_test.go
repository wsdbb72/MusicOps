package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

// An unconfirmed identity is the default state of a search started from a bare
// album name. The identify executor must stop at a human checkpoint instead of
// asking the workflow for a search edge it cannot grant: before the fix that
// request was rejected, the scheduler interrupted the task and the job sat in
// recovery_required with "执行已退出" (P0-1).
func TestUnconfirmedIdentityLandsInReviewWithoutReadingSites(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		http.Error(w, "the search must not run without a confirmed identity", http.StatusInternalServerError)
	}))
	defer server.Close()
	application := newApp(t)
	body := tokenBody("album-unconfirmed", server.URL, []string{"dicmusic"})
	body["identity"] = map[string]any{
		"evidence_id": "ev-album-unconfirmed", "kind": "catalog", "source": "musicbrainz",
		"tracklist_verified": false, "identity_confirmed": false, "payload": "catalogue-row",
	}
	post(t, application, "/v1/search", body)
	job := waitJob(t, application, "album-unconfirmed", "needs_review")
	if job.ReviewKind != "metadata" || job.ErrorClass != "IDENTITY_UNCONFIRMED" {
		t.Fatal(job.ReviewKind, job.ErrorClass, job.Message)
	}
	if reads.Load() != 0 {
		t.Fatal("sites were read without a confirmed identity:", reads.Load())
	}
	if strings.Contains(job.Message, "执行已退出") {
		t.Fatal(job.Message)
	}
	task, err := application.tasks.Get("album-unconfirmed")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	if task.State != "blocked" {
		t.Fatal(task.State, task.Message)
	}
	// No search child may exist: the identity checkpoint is upstream of search.
	if inspection := inspect(t, application, "search:album-unconfirmed"); inspection.Job.ID != "" {
		t.Fatal(inspection.Job)
	}
}

// The metadata checkpoint is resolvable by the user: a job parked there can be
// skipped, so it never becomes an unresolvable dead end in the review queue.
func TestUnconfirmedIdentityReviewCanBeSkipped(t *testing.T) {
	application := newApp(t)
	body := tokenBody("album-unconfirmed-skip", "http://127.0.0.1:9", []string{"dicmusic"})
	body["identity"] = map[string]any{
		"evidence_id": "ev-album-unconfirmed-skip", "kind": "catalog", "source": "musicbrainz",
		"tracklist_verified": false, "identity_confirmed": false, "payload": "catalogue-row",
	}
	post(t, application, "/v1/search", body)
	waitJob(t, application, "album-unconfirmed-skip", "needs_review")
	recorder := postReview(t, application, "album-unconfirmed-skip", map[string]any{"action": "skip"})
	if recorder.Code != http.StatusOK {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
	job := waitJob(t, application, "album-unconfirmed-skip", "skipped")
	if job.ReviewKind != "" {
		t.Fatal(job.ReviewKind, job.Message)
	}
}

func TestConfirmExternalSearchIdentityAllowsStreamingSingleTrackFallback(t *testing.T) {
	application := newApp(t)
	application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}

	plan := SearchPlan{
		RootJobID:        "opamp-test-track",
		Scene:            "upgrade",
		Query:            "五月天 玫瑰少年",
		ExpectedTitle:    "玫瑰少年",
		ExpectedArtist:   "五月天",
		PlaylistTrack:    "玫瑰少年",
		StreamingEnabled: true,
	}
	if !application.confirmExternalSearchIdentity(t.Context(), taskrepo.Token{ID: "opamp-test-track", Fence: 1}, &plan) {
		t.Fatal("expected external search with streaming enabled to confirm identity")
	}
	if !plan.Identity.IdentityConfirmed || !plan.Identity.TracklistVerified {
		t.Fatalf("identity not confirmed: %+v", plan.Identity)
	}
	if plan.Scene != "playlist" || !plan.NeteaseTrackOnly || plan.PlaylistTrack != "玫瑰少年" {
		t.Fatalf("unexpected normalized plan: scene=%q trackOnly=%v track=%q", plan.Scene, plan.NeteaseTrackOnly, plan.PlaylistTrack)
	}
}

func TestExternalUpgradeSearchAcceptedWithoutSourceTrackIDs(t *testing.T) {
	application := newApp(t)
	application.neteaseBases = map[string]string{"api": "http://127.0.0.1:1"}

	body := map[string]any{
		"job_id":            "opamp-http-accept-1",
		"scene":             "upgrade",
		"query":             "五月天 玫瑰少年",
		"expected_title":    "玫瑰少年",
		"expected_artist":   "五月天",
		"enabled_sites":     []string{},
		"streaming_enabled": false,
		"identity": map[string]any{
			"evidence_id":        "opamp-ev-accept-1",
			"kind":               "catalog",
			"source":             "musicbrainz",
			"tracklist_verified": false,
			"identity_confirmed": false,
			"payload":            "",
		},
	}
	post(t, application, "/v1/search", body)
	job := waitJob(t, application, "opamp-http-accept-1", "needs_review")
	if job.Scene != "playlist" || job.SourceTrackCount != 1 || job.MatchedCount != 1 {
		t.Fatalf("unexpected normalized job: scene=%q count=%d matched=%d", job.Scene, job.SourceTrackCount, job.MatchedCount)
	}
}
