package tokenledger

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestEvictTerminalIndexItemsAllowsReservationsPastCap(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "engine"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	items := make([]indexItem, 0, maxIndexItems)
	for i := 0; i < maxIndexItems; i++ {
		items = append(items, indexItem{
			ID:         fmt.Sprintf("req-%d", i),
			ResourceID: fmt.Sprintf("res-%d", i),
			RequestID:  fmt.Sprintf("req-%d", i),
			State:      StateConfirmed,
			Cost:       1,
			BudgetRef:  "old-budget",
			UpdatedNS:  base.Add(-2 * time.Hour).UnixNano(),
		})
	}
	kept, evicted := evictTerminalIndexItems(items, "new-budget", base.UnixNano(), maxIndexItems-1)
	if len(kept) != maxIndexItems-1 || len(evicted) != 1 || evicted[0].ResourceID != "res-0" {
		t.Fatalf("kept=%d evicted=%v", len(kept), evicted)
	}

	// 验证归档后的 spentKey 依然阻止重复扣费。
	ledger := New(engine)
	ok, err := engine.CompareAndSwap(nil, []dataengine.Mutation{{
		Key:   spentKey("dicmusic", "res-archived"),
		Value: []byte("req-old"),
	}})
	if err != nil || !ok {
		t.Fatalf("seed spentKey failed: ok=%v err=%v", ok, err)
	}
	res, err := ledger.Reserve(base, Quote{
		Site:              "dicmusic",
		AccountID:         "acct-1",
		ResourceID:        "res-archived",
		RequestID:         "req-new",
		JobID:             "job-new",
		Cost:              1,
		BalanceKnown:      true,
		Balance:           10,
		Budget:            5,
		ObservedAt:        base.Add(-10 * time.Second),
		BudgetRef:         "new-budget",
		Scene:             "playlist",
		IdentityConfirmed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Class != ClassSpent || res.State != StateRejected {
		t.Fatalf("expected archived resource to be rejected as spent, got %+v", res)
	}
}
