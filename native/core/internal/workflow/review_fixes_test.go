package workflow

import (
	"encoding/json"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func readWorkflowKV(engine *dataengine.Engine, key []byte) ([]byte, bool, error) {
	var raw []byte
	var found bool
	err := engine.View(func(v *dataengine.View) error {
		var readErr error
		raw, found, readErr = v.Get(key)
		return readErr
	})
	return raw, found, err
}

func TestReviewFix_BackfillHealsAndPrunesReviewIndex(t *testing.T) {
	repo, _ := fixture(t)
	legacy := issue26Job("legacy-review-2", "needs_review", 2000)
	rawLegacy, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	// 旧库：只有 job + root 索引，没有 review 索引。
	if ok, err := repo.engine.CompareAndSwap(
		[]dataengine.Condition{{Key: jobKey(legacy.ID), Absent: true}, {Key: rootIndex(legacy.RootID, legacy.ID), Absent: true}},
		[]dataengine.Mutation{{Key: jobKey(legacy.ID), Value: rawLegacy}, {Key: rootIndex(legacy.RootID, legacy.ID), Value: rawLegacy}},
	); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// 人为制造陈旧/错误 review 行：与真实 root 值不一致、已完成任务、已删除任务。
	wrong := issue26Job("legacy-review-2", "needs_review", 1000)
	rawWrong, _ := json.Marshal(wrong)
	completed := issue26Job("done-review", "completed", 1500)
	rawCompleted, _ := json.Marshal(completed)
	ghost := issue26Job("ghost-review", "needs_review", 1600)
	rawGhost, _ := json.Marshal(ghost)
	var muts []dataengine.Mutation
	var conds []dataengine.Condition
	seedKv := func(key, value []byte) {
		conds = append(conds, dataengine.Condition{Key: key, Absent: true})
		muts = append(muts, dataengine.Mutation{Key: key, Value: value})
	}
	seedKv(jobKey(completed.ID), rawCompleted)
	seedKv(rootIndex(completed.RootID, completed.ID), rawCompleted)
	seedKv(reviewIndex(completed.RootID, completed.ID), rawCompleted)
	seedKv(reviewIndex(ghost.RootID, ghost.ID), rawGhost)
	seedKv(reviewIndex(legacy.RootID, legacy.ID), rawWrong)
	if ok, err := repo.engine.CompareAndSwap(conds, muts); err != nil || !ok {
		t.Fatal(ok, err)
	}

	page, err := repo.ListReview(nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Jobs) != 1 || page.Jobs[0].ID != legacy.ID || page.Jobs[0].UpdatedNS != legacy.UpdatedNS {
		t.Fatalf("unexpected review page: %+v", page.Jobs)
	}
	for _, key := range [][]byte{
		reviewIndex(completed.RootID, completed.ID),
		reviewIndex(ghost.RootID, ghost.ID),
	} {
		if _, found, err := readWorkflowKV(repo.engine, key); err != nil || found {
			t.Fatalf("stale review index %q was not pruned: found=%v err=%v", key, found, err)
		}
	}
	got, found, err := readWorkflowKV(repo.engine, reviewIndex(legacy.RootID, legacy.ID))
	if err != nil || !found {
		t.Fatal(found, err)
	}
	var healed Job
	if err := json.Unmarshal(got, &healed); err != nil || healed.UpdatedNS != legacy.UpdatedNS {
		t.Fatalf("stale review value was not healed: %+v err=%v", healed, err)
	}
}
