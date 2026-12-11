package workflow

import (
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/searchdecision"
)

// Issue #16 P2: hourly rate-limit retries used to derive their successor task
// id from the search retry counter, so every rate-limit retry after the first
// reused the id of the task it came from and Complete failed.
func TestRateLimitRetriesGetDistinctSuccessorIDs(t *testing.T) {
	repo, tasks, token := openSearch(t)
	report := matchedReport()
	report.SelectedSite = ""
	report.SelectedCandidateID = ""
	report.StreamingEnabled = true
	report.SourceFallback = true
	report.Sites = fourSites(map[string]searchdecision.SiteReport{"orpheus": {Status: "RATE_LIMITED", Attempted: true, RetryAfterSec: 3600}})

	now := int64(4000)
	currentTok := token
	// Exhaust the ordinary three-attempt transient budget first; the hourly
	// rate-limit retries only start once it is spent.
	for count := 0; count < 3; count++ {
		report.RetryCount = uint8(count)
		now += 1000
		result, err := repo.Complete("transient-"+string(rune('a'+count)), currentTok, Complete{
			JobID: "search:album1", Edge: edgeDefer, TaskState: "completed", NowNS: now,
			Evidence: searchEvidence(), Search: &report,
		})
		if err != nil {
			t.Fatalf("transient retry %d: %v", count, err)
		}
		if len(result.Followups) != 1 {
			t.Fatalf("transient retry %d: followups = %+v", count, result.Followups)
		}
		currentTok = begin(t, tasks, result.Followups[0].ID, "identify")
	}
	if job, err := repo.Job("search:album1"); err != nil || job == nil || job.SearchRetryCount != 3 {
		t.Fatalf("job after transient budget = %+v err=%v", job, err)
	}

	seen := map[string]bool{}
	report.RetryCount = 3
	for count := 0; count < 3; count++ {
		report.RateLimitRetryCount = uint8(count)
		now += 1000
		request := Complete{
			JobID: "search:album1", Edge: edgeDefer, TaskState: "completed", NowNS: now,
			Evidence: searchEvidence(), Search: &report,
		}
		requestID := "rate-" + string(rune('a'+count))
		result, err := repo.Complete(requestID, currentTok, request)
		if err != nil {
			t.Fatalf("rate-limit retry %d: %v", count, err)
		}
		if result.Job.RateLimitRetryCount != uint8(count+1) || result.Job.SearchRetryAfterSec != 3600 {
			t.Fatalf("retry %d: job = %+v", count, result.Job)
		}
		if len(result.Followups) != 1 {
			t.Fatalf("retry %d: followups = %+v", count, result.Followups)
		}
		id := result.Followups[0].ID
		if seen[id] {
			t.Fatalf("retry %d reused successor task id %q", count, id)
		}
		seen[id] = true
		// A replay of the same request must stay idempotent.
		replay, err := repo.Complete(requestID, currentTok, request)
		if err != nil || !replay.Replayed || len(replay.Followups) != 1 || replay.Followups[0].ID != id {
			t.Fatalf("retry %d replay = %+v err=%v", count, replay, err)
		}
		currentTok = begin(t, tasks, id, "identify")
	}
}
