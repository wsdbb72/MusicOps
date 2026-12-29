package app

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

func TestJobCountCacheCoalescesDirtyPolls(t *testing.T) {
	start := time.Unix(1000, 0)
	var cache jobCountCache
	var calls int
	compute := func() (map[string]int, error) {
		calls++
		return map[string]int{"total": calls, "queued": calls - 1}, nil
	}

	first, err := cache.load(start, compute)
	if err != nil || first["total"] != 1 || calls != 1 {
		t.Fatalf("first=%v calls=%d err=%v", first, calls, err)
	}
	cache.invalidate()
	coalesced, err := cache.load(start.Add(3*time.Second), compute)
	if err != nil || coalesced["total"] != 1 || calls != 1 {
		t.Fatalf("coalesced=%v calls=%d err=%v", coalesced, calls, err)
	}
	refreshed, err := cache.load(start.Add(jobCountCacheRefreshInterval), compute)
	if err != nil || refreshed["total"] != 2 || calls != 2 {
		t.Fatalf("refreshed=%v calls=%d err=%v", refreshed, calls, err)
	}
}

func TestJobCountCacheConcurrentMissComputesOnce(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var cache jobCountCache
	var calls atomic.Int32
	compute := func() (map[string]int, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return map[string]int{"total": 7}, nil
	}

	const callers = 8
	results := make(chan map[string]int, callers)
	var wait sync.WaitGroup
	for i := 0; i < callers; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			value, err := cache.load(time.Unix(1000, 0), compute)
			if err != nil {
				t.Error(err)
				return
			}
			results <- value
		}()
	}
	<-started
	close(release)
	wait.Wait()
	close(results)
	for value := range results {
		if value["total"] != 7 {
			t.Fatalf("unexpected value %v", value)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("compute called %d times", calls.Load())
	}
}

func TestWorkflowCountsChangedIgnoresTaskProgressButTracksState(t *testing.T) {
	oldTask := taskrepo.Task{Spec: taskrepo.Spec{ID: "task", Lane: "aux"}, State: "running", WorkflowJobID: "job"}
	next := oldTask
	next.Progress = 90
	next.Message = "still working"
	oldRaw, _ := json.Marshal(oldTask)
	nextRaw, _ := json.Marshal(next)
	conditions := []dataengine.Condition{{Key: []byte("task/hash"), Value: oldRaw}}
	mutations := []dataengine.Mutation{{Key: []byte("task/hash"), Value: nextRaw}}
	if workflowCountsChanged(conditions, mutations) {
		t.Fatal("progress-only update invalidated counts")
	}

	next.State = "completed"
	nextRaw, _ = json.Marshal(next)
	mutations[0].Value = nextRaw
	if !workflowCountsChanged(conditions, mutations) {
		t.Fatal("terminal task update did not invalidate counts")
	}
	if !workflowCountsChanged(nil, []dataengine.Mutation{{Key: []byte("workflow-job/hash"), Value: []byte("{}")}}) {
		t.Fatal("workflow job update did not invalidate counts")
	}
}

func TestJobCountCacheLoadBoundedReturnsStaleAndDoesNotBlockColdStart(t *testing.T) {
	var cache jobCountCache
	release := make(chan struct{})
	var calls atomic.Int32
	compute := func() (map[string]int, error) {
		n := int(calls.Add(1))
		<-release
		return map[string]int{"total": n * 10}, nil
	}

	start := time.Unix(2000, 0)
	// Cold start with slow compute returns nil after maxWait instead of hanging.
	got, err := cache.loadBounded(start, 30*time.Millisecond, compute)
	if err != nil || got != nil {
		t.Fatalf("expected non-blocking nil on slow cold start, got=%v err=%v", got, err)
	}
	close(release)

	// Wait briefly for background compute to finish populating the cache.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err = cache.loadBounded(start.Add(time.Second), 50*time.Millisecond, compute)
		if err == nil && got != nil && got["total"] == 10 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got == nil || got["total"] != 10 {
		t.Fatalf("expected warmed count 10, got=%v err=%v", got, err)
	}

	// Mark dirty and advance past interval: loadBounded must return stale immediately
	// while triggering async refresh in the background.
	cache.invalidate()
	block2 := make(chan struct{})
	compute2 := func() (map[string]int, error) {
		calls.Add(1)
		<-block2
		return map[string]int{"total": 20}, nil
	}
	stale, err := cache.loadBounded(start.Add(jobCountCacheRefreshInterval+time.Second), 20*time.Millisecond, compute2)
	if err != nil || stale == nil || stale["total"] != 10 {
		t.Fatalf("expected immediate stale=10, got=%v err=%v", stale, err)
	}
	close(block2)
}
