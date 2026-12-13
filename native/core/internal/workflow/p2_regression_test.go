package workflow

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

func TestImportHeldJobAllowsSkipWithout409(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	tasks := taskrepo.New(engine)
	repo := New(engine, tasks)
	now := time.Now().UnixNano()

	created, err := repo.ImportHeld(Job{
		ID: "migrated-job-1", BatchID: "migrated-job-1", RootID: "migrated-job-1",
		Scene: "complete", Kind: "album", TaskType: "album", TaskGroup: "process",
		Label: "Migrated Album", Message: "from legacy",
		ReviewKind: "interrupted", ErrorClass: "migrated",
		Revision: 1, CreatedNS: now, UpdatedNS: now, StageStartedNS: now,
	})
	if err != nil || !created {
		t.Fatalf("ImportHeld = %v, %v", created, err)
	}

	actions, err := repo.ReviewActions("migrated-job-1")
	if err != nil {
		t.Fatalf("ReviewActions: %v", err)
	}
	skipAllowed := false
	for _, a := range actions {
		if a.Action == "skip" && a.Allowed {
			skipAllowed = true
		}
	}
	if !skipAllowed {
		t.Fatalf("skip should be allowed for migrated held job: %+v", actions)
	}

	res, err := repo.Review("skip-migrated-1", "migrated-job-1", ReviewDecision{Action: "skip"}, now+1000)
	if err != nil {
		t.Fatalf("Review skip on migrated held job failed: %v", err)
	}
	if res.Job == nil || res.Job.Stage != "skipped" {
		t.Fatalf("job = %+v, want stage=skipped", res.Job)
	}
}

func TestReconcilePublishedRootSkipsRunningPublishTask(t *testing.T) {
	repo, tasks := completedAlbum(t)
	recordRelease(t, repo, "album1", "record-running-1", 4000)
	_ = begin(t, tasks, "stage:album1:publishing", "publish")

	job, changed, err := repo.ReconcilePublishedRoot("album1", 5000, 6000)
	if err != nil {
		t.Fatalf("ReconcilePublishedRoot: %v", err)
	}
	if changed {
		t.Fatalf("ReconcilePublishedRoot must not complete a job with a running publish task: %+v", job)
	}
	if job.Stage == "completed" {
		t.Fatalf("job stage unexpectedly changed to completed")
	}
}
