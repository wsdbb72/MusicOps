package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

func TestWatchdogDoesNotRaceMarkPausedTaskTimedOut(t *testing.T) {
	eng, err := dataengine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	repo := taskrepo.New(eng)

	if _, err := repo.Enqueue("enq-paused", taskrepo.Spec{
		ID: "task-paused", Lane: "aux", Command: "hold", CreatedNS: 1000,
	}, []byte("{}")); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	canFinish := make(chan struct{})
	var ctxCancelled atomic.Bool

	cfg := DefaultConfig()
	cfg.ProgressInterval = 30 * time.Millisecond
	cfg.TaskIdleTimeout = 250 * time.Millisecond
	cfg.WatchdogInterval = 40 * time.Millisecond
	coord, err := New(repo, map[string]Handler{
		"hold": func(ctx context.Context, e *Execution, _ []byte) (Outcome, error) {
			close(started)
			for {
				if err := e.Checkpoint(ctx, "working", 50, "safe boundary"); err != nil {
					if ctx.Err() != nil {
						ctxCancelled.Store(true)
					}
					return Outcome{}, err
				}
				select {
				case <-canFinish:
					return Outcome{State: "completed"}, nil
				case <-ctx.Done():
					ctxCancelled.Store(true)
					return Outcome{}, ctx.Err()
				case <-time.After(10 * time.Millisecond):
				}
			}
		},
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := coord.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = coord.Stop(stopCtx)
	}()

	<-started
	// 暂停运行中任务并等待进入 paused 状态。
	if _, err := repo.Control("pause-run", "task-paused", "pause", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	waitPaused := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitPaused) {
		if task, err := repo.Get("task-paused"); err == nil && task != nil && task.State == "paused" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// 等待超过 2 倍空闲超时时间：看门狗不应标记 timedOut 或取消 paused 任务。
	time.Sleep(600 * time.Millisecond)
	close(canFinish)
	if _, err := repo.Control("resume-run", "task-paused", "resume", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		task, err := repo.Get("task-paused")
		if err == nil && task != nil && task.State == "completed" {
			if ctxCancelled.Load() {
				t.Fatal("watchdog unexpectedly cancelled paused task")
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("paused task did not complete cleanly after resume")
}

func TestWatchdogStaleHookDoesNotPolluteLaneHealth(t *testing.T) {
	eng, err := dataengine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	repo := taskrepo.New(eng)

	if _, err := repo.Enqueue("enq-stale-timeout", taskrepo.Spec{
		ID: "task-stale-timeout", Lane: "aux", Command: "stall", CreatedNS: 1000,
	}, []byte("{}")); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.ProgressInterval = 20 * time.Millisecond
	cfg.TaskIdleTimeout = 50 * time.Millisecond
	cfg.WatchdogInterval = 15 * time.Millisecond
	coord, err := New(repo, map[string]Handler{
		"stall": func(ctx context.Context, _ *Execution, _ []byte) (Outcome, error) {
			<-ctx.Done()
			return Outcome{}, ctx.Err()
		},
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := coord.SetWorkflowHooks(WorkflowHooks{
		Timeout: func(string, taskrepo.Token, int64, string) (bool, error) {
			// 模拟任务已被其他路径结算返回 ErrStale。
			return false, taskrepo.ErrStale
		},
		Interrupt: func(string, taskrepo.Token, int64, string) error {
			return taskrepo.ErrStale
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := coord.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = coord.Stop(stopCtx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		task, _ := repo.Get("task-stale-timeout")
		if task != nil && task.State == "recovery_required" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if msg := coord.Health().Errors["aux"]; msg != "" {
		t.Fatalf("stale error polluted aux lane health: %q", msg)
	}
}
