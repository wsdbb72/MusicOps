package taskrepo

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestClaimOrdersQueuedTasksByPriorityBeforeDefaultBacklog(t *testing.T) {
	r, _ := fixture(t)
	// Seed the default historical backlog first so created/queued time would
	// pick it before the interactive tiers if priority were ignored.
	for i, item := range []struct {
		id       string
		priority int
		created  int64
	}{
		{"history-10", 10, 1000},
		{"history-10-b", 10, 1001},
		{"sync-5", 5, 1002},
		{"chart-2", 2, 1003},
		{"user-1", 1, 1004},
	} {
		spec := Spec{ID: item.id, Command: "search_release", Lane: "identify", Priority: item.priority, CreatedNS: item.created}
		if _, err := r.Enqueue("seed-priority-"+string(rune('a'+i)), spec, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"user-1", "chart-2", "sync-5", "history-10", "history-10-b"}
	for i, id := range want {
		claim, err := r.Claim("claim-priority-"+id, "identify", "owner", 10_000)
		if err != nil || claim.Task == nil {
			t.Fatalf("claim %d: %+v %v", i, claim, err)
		}
		if claim.Task.ID != id {
			t.Fatalf("claim %d picked %q with priority %d, want %q", i, claim.Task.ID, claim.Task.Priority, id)
		}
	}
}

func TestClaimPriorityOnlyClaimsThatTier(t *testing.T) {
	r, _ := fixture(t)
	for i, item := range []struct {
		id       string
		priority int
	}{
		{"p1-a", 1}, {"p1-b", 1}, {"p2-a", 2}, {"p5-a", 5},
	} {
		spec := Spec{ID: item.id, Command: "search_release", Lane: "aux", Priority: item.priority, CreatedNS: int64(1000 + i)}
		if _, err := r.Enqueue("seed-tier-"+item.id, spec, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	claim, err := r.ClaimPriority("claim-tier-p2", "aux", 2, "owner", 10_000)
	if err != nil || claim.Task == nil || claim.Task.ID != "p2-a" || claim.Task.Priority != 2 {
		t.Fatalf("priority 2 claim=%+v err=%v", claim, err)
	}
	claim, err = r.ClaimPriority("claim-tier-p5", "aux", 5, "owner", 10_001)
	if err != nil || claim.Task == nil || claim.Task.ID != "p5-a" {
		t.Fatalf("priority 5 claim=%+v err=%v", claim, err)
	}
	claim, err = r.ClaimPriority("claim-tier-p2-empty", "aux", 2, "owner", 10_002)
	if err != nil || claim.Task != nil {
		t.Fatalf("empty tier claim=%+v err=%v", claim, err)
	}
	claim, err = r.Claim("claim-fallback-p1", "aux", "owner", 10_003)
	if err != nil || claim.Task == nil || claim.Task.Priority != 1 {
		t.Fatalf("strict claim=%+v err=%v", claim, err)
	}
}

func TestAbandonOwnedReleasesOrphanedStartedTask(t *testing.T) {
	r, _ := fixture(t)
	empty := func(_ *dataengine.View, _, _ *Task, _ []Task) ([]dataengine.Condition, []dataengine.Mutation, json.RawMessage, error) {
		return nil, nil, nil, nil
	}
	s := Spec{ID: "orphan", Command: "publish_album", Lane: "publish", Priority: 1, CreatedNS: 1000}
	if _, err := r.CreateOwned("create-orphan", s, []byte("arguments"), "orphan", nil, empty); err != nil {
		t.Fatal(err)
	}
	claim, err := r.Claim("claim-orphan", "publish", "old-owner", 2000)
	if err != nil || claim.Task == nil {
		t.Fatalf("claim=%+v err=%v", claim, err)
	}
	token := Token{ID: "orphan", Owner: "old-owner", Fence: claim.Task.Fence}
	if _, err := r.Begin("begin-orphan", token, 2100); err != nil {
		t.Fatal(err)
	}
	result, err := r.AbandonOwned("abandon-orphan", token, 2200, "job already completed")
	if err != nil || result.Task == nil {
		t.Fatalf("abandon=%+v err=%v", result, err)
	}
	task := result.Task
	if task.State != "cancelled" || task.Execution != "finished" || task.Owner != "" || task.CancelOutcome != "abandoned_orphan" || task.Fence <= token.Fence {
		t.Fatalf("unexpected abandoned task: %+v", task)
	}
	if claimAfter, err := r.Claim("claim-after-abandon", "publish", "new-owner", 2300); err != nil || claimAfter.Task != nil {
		t.Fatalf("abandoned task still claimed: %+v err=%v", claimAfter, err)
	}
	if _, err := r.AbandonOwned("abandon-orphan-again", token, 2400, "replay"); !errors.Is(err, ErrStale) {
		t.Fatalf("second abandon err=%v, want ErrStale", err)
	}
}
