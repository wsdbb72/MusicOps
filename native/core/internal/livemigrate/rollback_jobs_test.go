package livemigrate

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/tokenledger"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

// Issue #23-1: without a receipt, rollback must clear the needs_review jobs
// and the token rows the failed migration imported.
func TestRollbackWithoutReceiptClearsMigratedJobsAndTokens(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	flows := workflow.New(engine, taskrepo.New(engine))
	ledger := tokenledger.New(engine)
	now := time.Now()
	created, err := flows.ImportHeld(workflow.Job{
		ID: "legacy-job-1", Scene: "complete", Label: "Legacy", Message: "从旧版迁入，原阶段 searching。尚未继续下载或扣费，请核对后再处理。",
		ReviewKind: "interrupted", ErrorClass: "migrated",
		CreatedNS: now.UnixNano(), UpdatedNS: now.UnixNano(), StageStartedNS: now.UnixNano(),
	})
	if err != nil || !created {
		t.Fatalf("seed migrated job: created=%v err=%v", created, err)
	}
	if job, err := flows.Job("legacy-job-1"); err != nil || job == nil || job.Stage != "needs_review" {
		t.Fatalf("seeded job = %+v err=%v", job, err)
	}
	if _, err := ledger.ImportHistorical(now, "redacted", "res-1", "legacy-token-1", tokenledger.StateConfirmed, 1); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ledger.Get("redacted", "legacy-token-1"); err != nil || !found {
		t.Fatalf("seed token: found=%v err=%v", found, err)
	}

	if err := Rollback(engine, flows, ledger); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if job, err := flows.Job("legacy-job-1"); err != nil || job != nil {
		t.Fatalf("migrated review job survived rollback: %+v err=%v", job, err)
	}
	if _, found, err := ledger.Get("redacted", "legacy-token-1"); err != nil || found {
		t.Fatalf("migrated token row survived rollback: found=%v err=%v", found, err)
	}
	// Nothing left: a second rollback must fail instead of claiming success.
	if err := Rollback(engine, flows, ledger); err == nil {
		t.Fatal("rollback with nothing to clean reported success")
	}
}
