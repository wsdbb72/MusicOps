package app

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

// jobCountCache keeps the expensive root-family rollup out of the UI polling
// path. The desktop asks for counts every few seconds, while a full workflow
// snapshot walks every historical root. Mutations invalidate this cache; a
// short floor coalesces bursts from an actively progressing workflow without
// hiding terminal changes for more than one refresh interval.
const (
	jobCountCacheRefreshInterval     = 10 * time.Second
	jobCountCacheSlowRefreshInterval = 60 * time.Second
	jobCountCacheSlowThreshold       = 2 * time.Second
)

type jobCountCache struct {
	mu          sync.Mutex
	refreshMu   sync.Mutex
	values      map[string]int
	computedAt  time.Time
	minInterval time.Duration
	dirty       bool
	epoch       uint64
	refreshDone chan struct{}
	lastErr     error
}

func (c *jobCountCache) invalidate() {
	c.mu.Lock()
	c.dirty = true
	c.epoch++
	c.mu.Unlock()
}

func (c *jobCountCache) effectiveIntervalLocked() time.Duration {
	if c.minInterval > jobCountCacheRefreshInterval {
		return c.minInterval
	}
	return jobCountCacheRefreshInterval
}

// loadBounded returns cached counts immediately (stale-while-revalidate) when
// a previous snapshot exists, or waits up to maxWait on cold start while a
// singleflight background goroutine computes the full rollup. This prevents
// 100k+ row Pebble scans from blocking Web UI HTTP requests past their timeout.
func (c *jobCountCache) loadBounded(now time.Time, maxWait time.Duration, compute func() (map[string]int, error)) (map[string]int, error) {
	c.mu.Lock()
	interval := c.effectiveIntervalLocked()
	if len(c.values) > 0 && (!c.dirty || now.Sub(c.computedAt) < interval) {
		result := cloneJobCounts(c.values)
		c.mu.Unlock()
		return result, nil
	}
	stale := cloneJobCounts(c.values)
	done := c.refreshDone
	if done == nil {
		done = make(chan struct{})
		c.refreshDone = done
		epoch := c.epoch
		go func(startEpoch uint64, ch chan struct{}) {
			started := time.Now()
			values, err := compute()
			elapsed := time.Since(started)
			c.mu.Lock()
			c.computedAt = now
			if elapsed >= jobCountCacheSlowThreshold {
				c.minInterval = jobCountCacheSlowRefreshInterval
			} else {
				c.minInterval = jobCountCacheRefreshInterval
			}
			c.lastErr = err
			if err == nil {
				c.values = cloneJobCounts(values)
				if c.epoch == startEpoch {
					c.dirty = false
				}
			}
			if c.refreshDone == ch {
				c.refreshDone = nil
			}
			close(ch)
			c.mu.Unlock()
		}(epoch, done)
	}
	c.mu.Unlock()

	// Stale-while-revalidate: never block the UI when we already have a snapshot.
	if len(stale) > 0 {
		return stale, nil
	}

	if maxWait <= 0 {
		<-done
	} else {
		timer := time.NewTimer(maxWait)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			return nil, nil
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.values) > 0 {
		return cloneJobCounts(c.values), nil
	}
	return nil, c.lastErr
}

// load returns the cached rollup and recomputes only when the cache is empty,
// dirty, and older than the coalescing interval. If Pebble changes while a
// rollup is being built, the newer epoch keeps the cache dirty for the next
// pass instead of publishing stale data as clean.
func (c *jobCountCache) load(now time.Time, compute func() (map[string]int, error)) (map[string]int, error) {
	c.mu.Lock()
	if len(c.values) > 0 && (!c.dirty || now.Sub(c.computedAt) < jobCountCacheRefreshInterval) {
		result := cloneJobCounts(c.values)
		c.mu.Unlock()
		return result, nil
	}
	c.mu.Unlock()

	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()

	c.mu.Lock()
	if len(c.values) > 0 && (!c.dirty || now.Sub(c.computedAt) < jobCountCacheRefreshInterval) {
		result := cloneJobCounts(c.values)
		c.mu.Unlock()
		return result, nil
	}
	epoch := c.epoch
	stale := cloneJobCounts(c.values)
	c.mu.Unlock()

	values, err := compute()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.computedAt = now
	if err != nil {
		// A stale rollup is more useful to the live UI than an empty counters
		// panel. Health still reports the underlying store failure separately.
		if len(stale) > 0 {
			return stale, nil
		}
		return nil, err
	}
	c.values = cloneJobCounts(values)
	if c.epoch == epoch {
		c.dirty = false
	}
	return cloneJobCounts(c.values), nil
}

func cloneJobCounts(values map[string]int) map[string]int {
	if len(values) == 0 {
		return nil
	}
	copied := make(map[string]int, len(values))
	for key, value := range values {
		copied[key] = value
	}
	return copied
}

// observeNativeChanges invalidates the rollup only for state that can change a
// root's classification. Task progress rewrites the task document frequently;
// treating every write as a count change would recreate the polling I/O this
// cache exists to remove.
func (a *App) observeNativeChanges(conditions []dataengine.Condition, mutations []dataengine.Mutation) {
	if workflowCountsChanged(conditions, mutations) {
		a.jobCountRollup.invalidate()
	}
	a.observeSubscriptionReusableChanges(mutations)
	a.observePlaylistLibraryChanges(mutations)
}

func workflowCountsChanged(conditions []dataengine.Condition, mutations []dataengine.Mutation) bool {
	oldTasks := make(map[string]taskrepo.Task)
	for _, condition := range conditions {
		if condition.Absent || !strings.HasPrefix(string(condition.Key), "task/") {
			continue
		}
		var task taskrepo.Task
		if json.Unmarshal(condition.Value, &task) == nil {
			oldTasks[string(condition.Key)] = task
		}
	}
	for _, mutation := range mutations {
		key := string(mutation.Key)
		if strings.HasPrefix(key, "workflow-job/") {
			return true
		}
		if mutation.Delete || !strings.HasPrefix(key, "task/") {
			continue
		}
		var next taskrepo.Task
		if json.Unmarshal(mutation.Value, &next) != nil {
			continue
		}
		old, found := oldTasks[key]
		if !found || old.State != next.State || old.Lane != next.Lane || old.WorkflowJobID != next.WorkflowJobID {
			return true
		}
	}
	return false
}
