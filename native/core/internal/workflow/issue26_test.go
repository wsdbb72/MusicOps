package workflow

import (
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func issue26Job(id, stage string, updatedNS int64) Job {
	return Job{
		ID: id, Kind: "album", Scene: "upgrade", Stage: stage,
		TaskType: "search", TaskGroup: "search", BatchID: id, RootID: id,
		Revision: 1, CreatedNS: updatedNS, UpdatedNS: updatedNS, StageStartedNS: updatedNS,
		ReviewKind: func() string {
			if stage == "needs_review" {
				return "candidate"
			}
			return ""
		}(),
	}
}

func seedIssue26Batch(t *testing.T, repo *Repository, jobs []Job) {
	t.Helper()
	const batchSize = 400
	for start := 0; start < len(jobs); start += batchSize {
		end := start + batchSize
		if end > len(jobs) {
			end = len(jobs)
		}
		var conditions []dataengine.Condition
		var writes []dataengine.Mutation
		for _, job := range jobs[start:end] {
			cond, mutations, err := putJob(nil, job)
			if err != nil {
				t.Fatal(err)
			}
			conditions = append(conditions, cond)
			writes = append(writes, mutations...)
		}
		ok, err := repo.engine.CompareAndSwap(conditions, writes)
		if err != nil || !ok {
			t.Fatalf("seed CAS ok=%v err=%v", ok, err)
		}
	}
}

func TestIssue26_R5_ListReviewUsesSecondaryIndex(t *testing.T) {
	repo, _ := fixture(t)
	var jobs []Job
	for i := 0; i < 1200; i++ {
		jobs = append(jobs, issue26Job("done-job-"+string(rune('a'+i%26))+"-"+itoa(i), "completed", int64(1000+i)))
	}
	jobs = append(jobs,
		issue26Job("review-a", "needs_review", 5000),
		issue26Job("review-b", "needs_review", 6000),
	)
	seedIssue26Batch(t, repo, jobs)

	page, err := repo.ListReview(nil, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Jobs) != 2 {
		t.Fatalf("expected 2 review jobs, got %d", len(page.Jobs))
	}
	// Move one review job back to completed: the index update must be atomic.
	var raw []byte
	var found bool
	if err := repo.engine.View(func(v *dataengine.View) error {
		var readErr error
		raw, found, readErr = v.Get(jobKey("review-a"))
		return readErr
	}); err != nil || !found {
		t.Fatal(found, err)
	}
	updated := issue26Job("review-a", "completed", 7000)
	updated.Revision = 2
	cond, writes, err := putJob(raw, updated)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.engine.CompareAndSwap([]dataengine.Condition{cond}, writes); err != nil || !ok {
		t.Fatal(ok, err)
	}
	page, err = repo.ListReview(nil, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Jobs) != 1 || page.Jobs[0].ID != "review-b" {
		t.Fatalf("unexpected review jobs after transition: %+v", page.Jobs)
	}
}

func TestIssue26_R5_ListReviewBackfillsLegacyStore(t *testing.T) {
	repo, _ := fixture(t)
	job := issue26Job("legacy-review", "needs_review", 2000)
	raw := []byte(`{"job_id":"legacy-review","job_kind":"album","scene":"upgrade","stage":"needs_review","task_type":"search","task_group":"search","batch_id":"legacy-review","root_id":"legacy-review","review_kind":"candidate","revision":1,"created_ns":2000,"updated_ns":2000,"stage_started_ns":2000}`)
	if !validJob(job) {
		t.Fatal("test job invalid")
	}
	// Simulate a store written before the review index existed: only job + root index.
	if ok, err := repo.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: jobKey(job.ID), Absent: true}, {Key: rootIndex(job.RootID, job.ID), Absent: true}},
		[]dataengine.Mutation{{Key: jobKey(job.ID), Value: raw}, {Key: rootIndex(job.RootID, job.ID), Value: raw}},
	); err != nil || !ok {
		t.Fatal(ok, err)
	}
	page, err := repo.ListReview(nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Jobs) != 1 || page.Jobs[0].ID != "legacy-review" {
		t.Fatalf("legacy review job not backfilled: %+v", page.Jobs)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
