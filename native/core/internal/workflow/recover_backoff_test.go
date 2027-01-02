package workflow

import (
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

func TestRecoverInterruptedSetsNotBeforeAtomically(t *testing.T) {
	eng, err := dataengine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	tasks := taskrepo.New(eng)
	repo := New(eng, tasks)

	if _, err := repo.Start("start-1", Start{
		JobID: "album-backoff", BatchID: "batch-1", Scene: "expand", Stage: "identifying",
		Label: "Backoff Test", Payload: []byte("{}"), NowNS: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := tasks.Claim("claim-1", "identify", "owner-1", 2000)
	if err != nil || claimed.Task == nil {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	tok := taskrepo.Token{ID: claimed.Task.ID, Owner: claimed.Task.Owner, Fence: claimed.Task.Fence}
	if _, err := tasks.Begin("begin-1", tok, 2500); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Interrupt("interrupt-1", tok, 3000, "watchdog timeout"); err != nil {
		t.Fatal(err)
	}

	const backoffUntil int64 = 5000 + int64(2*60*1e9)
	res, err := repo.RecoverInterrupted("recover-backoff-1", "album-backoff", 5000, backoffUntil)
	if err != nil {
		t.Fatalf("RecoverInterrupted with backoff: %v", err)
	}
	if res.Task == nil || res.Task.State != "queued" || res.Task.NotBeforeNS != backoffUntil {
		t.Fatalf("expected atomic queued + NotBeforeNS=%d, got %+v", backoffUntil, res.Task)
	}
	// 退避未到期时无法被任意 worker 抢占（消除 TOCTOU）。
	early, err := tasks.Claim("claim-early", "identify", "owner-2", backoffUntil-1)
	if err != nil {
		t.Fatal(err)
	}
	if early.Task != nil {
		t.Fatalf("task claimed before notBeforeNS: %+v", early.Task)
	}
	// 退避到期后可被正常领取。
	due, err := tasks.Claim("claim-due", "identify", "owner-2", backoffUntil)
	if err != nil || due.Task == nil || due.Task.ID != claimed.Task.ID {
		t.Fatalf("expected task claimable at notBeforeNS, got %+v err=%v", due.Task, err)
	}
}
