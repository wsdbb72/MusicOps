package workflow

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

func TestIssue24_14R10_MigratedHeldJobSupportsAcceptAndRetry(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	repo := New(engine, taskrepo.New(engine))
	now := time.Now().UnixNano()

	// 1. 迁入挂起作业支持 retry（自动创建新任务并推进阶段）。
	if _, err := repo.ImportHeld(Job{
		ID: "migrated-retry-1", BatchID: "migrated-retry-1", RootID: "migrated-retry-1",
		Kind: "album", Scene: "complete", TaskType: "search", TaskGroup: "search",
		Label: "Migrated Retry Album", ReviewKind: "interrupted", ErrorClass: "migrated", Message: "migrated",
		CreatedNS: now, UpdatedNS: now, StageStartedNS: now,
	}); err != nil {
		t.Fatal(err)
	}
	retryRes, err := repo.Review("req-retry-held-1", "migrated-retry-1", ReviewDecision{
		Action: "retry",
		Plan:   []byte(`{"query":"Artist Album"}`),
	}, now+1000)
	if err != nil {
		t.Fatalf("Review retry on migrated held job failed: %v", err)
	}
	if retryRes.Job == nil || retryRes.Job.Stage != "searching" || retryRes.Job.ActiveTaskID == "" {
		t.Fatalf("unexpected retry result: %+v", retryRes.Job)
	}

	// 2. 迁入候选挂起作业支持 accept（创建 process 子任务并推进完成）。
	if _, err := repo.ImportHeld(Job{
		ID: "migrated-accept-1", BatchID: "migrated-accept-1", RootID: "migrated-accept-1",
		Kind: "album", Scene: "complete", TaskType: "search", TaskGroup: "search",
		Label: "Migrated Accept Album", ReviewKind: "candidate", ErrorClass: "migrated", Message: "migrated candidate",
		CreatedNS: now, UpdatedNS: now, StageStartedNS: now,
	}); err != nil {
		t.Fatal(err)
	}
	acceptRes, err := repo.Review("req-accept-held-1", "migrated-accept-1", ReviewDecision{
		Action:      "accept",
		Site:        "dicmusic",
		CandidateID: "12345",
		Plan:        []byte(`{"selected_site":"dicmusic","selected_candidate_id":"12345"}`),
	}, now+2000)
	if err != nil {
		t.Fatalf("Review accept on migrated held job failed: %v", err)
	}
	if acceptRes.Job == nil || acceptRes.Job.Stage != "completed" || acceptRes.Job.ProcessingJobID == "" {
		t.Fatalf("unexpected accept result: %+v", acceptRes.Job)
	}
}
