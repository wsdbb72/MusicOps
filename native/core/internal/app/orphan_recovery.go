package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func (a *App) recoverOrphanedTasks(ctx context.Context, currentOwner string, log StartupLogger) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	if log != nil {
		log("task_recovery", "scanning stale task owners and interrupted attempts")
	}
	tasks, err := a.tasks.RestartRecoverable(currentOwner)
	if err != nil {
		if log != nil {
			log("task_recovery", "scan failed: "+scrub(err.Error()))
		}
		return
	}
	if log != nil {
		log("task_recovery", fmt.Sprintf("classified %d recoverable task(s)", len(tasks)))
	}
	recovered := 0
	for index, task := range tasks {
		if ctx.Err() != nil {
			return
		}
		if log != nil && index > 0 && index%25 == 0 {
			log("task_recovery", fmt.Sprintf("processed %d/%d recoverable task(s)", index, len(tasks)))
		}
		if task.State == "recovery_required" {
			if task.Execution != "interrupted" {
				continue
			}
			if task.WorkflowJobID == "" {
				if task.Command != "transcode_audio" {
					continue
				}
				action := "recover"
				reqPrefix := "orphan-recover-"
				if task.CancelRequested {
					action = "cancel"
					reqPrefix = "orphan-cancel-"
				}
				if _, err = a.tasks.Control(boundedReviewRequestID(reqPrefix+task.ID+"-"+strconv.FormatUint(task.Fence, 10)), task.ID, action, a.currentNow().UnixNano()); err == nil {
					recovered++
				} else if log != nil {
					log("task_recovery", action+" "+task.ID+" failed: "+scrub(err.Error()))
				}
				continue
			}
			if task.CancelRequested {
				if _, err = a.flows.Control(boundedReviewRequestID("orphan-cancel-"+task.ID+"-"+strconv.FormatUint(task.Fence, 10)), task.WorkflowJobID, "cancel", a.currentNow().UnixNano()); err == nil {
					recovered++
				} else if log != nil {
					log("task_recovery", "cancel "+task.ID+" failed: "+scrub(err.Error()))
				}
				continue
			}
			if !autoRecoverableCommand(task.Command) {
				continue
			}
			if task.Command == workflow.CommandDownload && !a.restoreDownloadCredentials(task.WorkflowJobID) {
				if log != nil {
					log("task_recovery", "download "+task.ID+" left interrupted: no saved qBittorrent login")
				}
				continue
			}
			if _, err = a.flows.RecoverInterrupted(boundedReviewRequestID("orphan-recover-"+task.ID+"-"+strconv.FormatUint(task.Fence, 10)), task.WorkflowJobID, time.Now().UnixNano()); err == nil {
				recovered++
			} else if log != nil {
				log("task_recovery", "recover "+task.ID+" failed: "+scrub(err.Error()))
			}
			continue
		}
		if task.Owner == "" {
			continue
		}
		token := taskrepo.Token{ID: task.ID, Owner: task.Owner, Fence: task.Fence}
		now := a.currentNow().UnixNano()
		if task.Execution == "claimed" {
			if _, err = a.tasks.ReleaseClaim("orphan-claim-"+task.ID+"-"+task.Owner, token, now); err == nil {
				recovered++
			} else if log != nil {
				log("task_recovery", "release "+task.ID+" failed: "+scrub(err.Error()))
			}
			continue
		}
		if task.Execution != "started" {
			continue
		}
		if task.WorkflowJobID == "" {
			if task.Command != "transcode_audio" {
				continue
			}
			if _, err = a.tasks.Interrupt("orphan-interrupt-"+task.ID+"-"+task.Owner, token, now, "旧进程已退出，正在自动恢复转码任务"); err != nil {
				if log != nil {
					log("task_recovery", "interrupt "+task.ID+" failed: "+scrub(err.Error()))
				}
				continue
			}
			action := "recover"
			reqPrefix := "orphan-recover-"
			if task.CancelRequested {
				action = "cancel"
				reqPrefix = "orphan-cancel-"
			}
			if _, err = a.tasks.Control(boundedReviewRequestID(reqPrefix+task.ID+"-"+task.Owner), task.ID, action, a.currentNow().UnixNano()); err == nil {
				recovered++
			} else if log != nil {
				log("task_recovery", action+" "+task.ID+" failed: "+scrub(err.Error()))
			}
			continue
		}
		if !autoRecoverableCommand(task.Command) {
			continue
		}
		if task.Command == workflow.CommandDownload && !a.restoreDownloadCredentials(task.WorkflowJobID) {
			if log != nil {
				log("task_recovery", "download "+task.ID+" left interrupted: no saved qBittorrent login")
			}
			continue
		}
		if _, err = a.flows.Interrupt("orphan-interrupt-"+task.ID+"-"+task.Owner, token, now, "旧进程已退出，正在自动核对并恢复"); err != nil {
			if errors.Is(err, workflow.ErrStale) {
				// The job may already be terminal or moved on to another task
				// (a crash after Commit but before the old task was finalized).
				// Such a row can never be interrupted through the workflow, so
				// settle it directly to release the lane slot it occupies.
				job, jobErr := a.flows.Job(task.WorkflowJobID)
				if jobErr == nil && (job == nil || orphanTerminalStage(job.Stage) || job.ActiveTaskID != task.ID) {
					if _, abandonErr := a.tasks.AbandonOwned("orphan-abandon-"+task.ID+"-"+task.Owner, token, now, "旧进程已退出且工作流已结束，释放占用的执行槽位"); abandonErr == nil {
						recovered++
						continue
					} else if log != nil {
						log("task_recovery", "abandon "+task.ID+" failed: "+scrub(abandonErr.Error()))
					}
				}
			}
			if log != nil {
				log("task_recovery", "interrupt "+task.ID+" failed: "+scrub(err.Error()))
			}
			continue
		}
		if _, err = a.flows.RecoverInterrupted(boundedReviewRequestID("orphan-recover-"+task.ID+"-"+task.Owner), task.WorkflowJobID, time.Now().UnixNano()); err == nil {
			recovered++
		} else if log != nil {
			log("task_recovery", "recover "+task.ID+" failed: "+scrub(err.Error()))
		}
	}
	if recovered > 0 && log != nil {
		log("task_recovery", "automatically recovered "+strconv.Itoa(recovered)+" task(s)")
	}
}

// timedOutRetryBackoff keeps a task cancelled by the idle watchdog out of the
// queue briefly so repeated stalls cannot hot-loop the worker slots.
const timedOutRetryBackoff = 2 * time.Minute

// recoverTimedOutTask settles a running task cancelled by the scheduler idle
// watchdog. It interrupts the execution first (the task is already
// recovery_required/needs_review after this write, so no worker slot owns an
// ambiguous running row), then requeues safe idempotent commands behind a
// short durable backoff. Anything unsafe stays in interrupted review for an
// operator instead of being replayed blindly.
func (a *App) recoverTimedOutTask(requestID string, token taskrepo.Token, nowNS int64, reason string) (bool, error) {
	task, err := a.tasks.Get(token.ID)
	if err != nil {
		return false, err
	}
	if task == nil || task.WorkflowJobID == "" || !autoRecoverableCommand(task.Command) {
		return false, nil
	}
	if _, err := a.flows.Interrupt("timeout-interrupt-"+requestID, token, nowNS, reason); err != nil {
		if errors.Is(err, workflow.ErrStale) {
			// The task/job was already settled or moved by another path.
			return false, nil
		}
		return false, err
	}
	if task.Command == workflow.CommandDownload && !a.restoreDownloadCredentials(task.WorkflowJobID) {
		return true, nil
	}
	result, err := a.flows.RecoverInterrupted(boundedReviewRequestID("timeout-recover-"+requestID), task.WorkflowJobID, time.Now().UnixNano())
	if err != nil {
		// The interruption is persisted; leave the job in recovery_required
		// review (for example token-spending tracker acquisitions).
		return true, nil
	}
	recoveredID := task.ID
	if result.Task != nil && result.Task.ID != "" {
		recoveredID = result.Task.ID
	} else if len(result.Followups) > 0 {
		recoveredID = result.Followups[0].ID
	}
	if recoveredID != "" {
		now := time.Now().UnixNano()
		_, _ = a.tasks.Schedule(boundedReviewRequestID("timeout-backoff-"+requestID), recoveredID, now+int64(timedOutRetryBackoff), now)
	}
	return true, nil
}

// startupQueuedReconcilePageDelay paces the post-start queued backlog scan.
// It is a variable so startup/race tests can slow the scan down and prove that
// Open() and scheduler_start no longer wait for it.
var startupQueuedReconcilePageDelay = 50 * time.Millisecond

func sleepContext(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// reconcileSupersededQueuedTasks performs the workflow-side cleanup after
// scheduler workers have started. Old retry chains and re-enqueued jobs can
// leave queued rows whose job now points at a different task or stage;
// executing one produces a false RECOVERY_REQUIRED review. These rows never
// crossed Begin, so cancelling the task is side-effect free and does not change
// the current workflow job. The scan yields between pages so a huge legacy
// backlog stays low priority and shutdown cancels it promptly.
func (a *App) reconcileSupersededQueuedTasks(ctx context.Context, log StartupLogger) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	if log != nil {
		log("task_recovery", "checking queued tasks against current workflow stages")
	}
	// Bound each background pass so a 150k-row legacy backlog with one job
	// lookup per row can never saturate the media volume while live downloads
	// run. Remaining superseded rows stay harmless and are cancelled later.
	scanCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	prefix := "startup-queued-" + strconv.FormatInt(a.currentNow().UnixNano(), 10)
	count, err := a.flows.ReconcileQueuedSupersededThrottledContext(scanCtx, prefix, a.currentNow().UnixNano(), startupQueuedReconcilePageDelay)
	if errors.Is(err, context.DeadlineExceeded) {
		if log != nil {
			log("task_recovery", "queued reconciliation time budget reached; continuing later")
		}
		err = nil
	}
	if err != nil && !errors.Is(err, context.Canceled) && log != nil {
		log("task_recovery", "queued reconciliation failed: "+scrub(err.Error()))
	}
	if count > 0 && log != nil {
		log("task_recovery", "cancelled "+strconv.Itoa(count)+" superseded queued task(s)")
	} else if err == nil && log != nil {
		log("task_recovery", "queued reconciliation finished; no stale rows")
	}
}

// normalizeLegacyRetrySchedules moves 0.4.90 job-only retry deadlines onto
// queued task records. Those tasks used to sleep inside a worker after they
// were claimed; persisting the deadline lets the new claimer skip them until
// due and continue with unrelated work.
func (a *App) normalizeLegacyRetrySchedules(ctx context.Context, log StartupLogger) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	if log != nil {
		log("task_recovery", "normalizing legacy retry schedules")
	}
	scanCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var after []byte
	updated := 0
	for {
		if scanCtx.Err() != nil {
			if errors.Is(scanCtx.Err(), context.DeadlineExceeded) && log != nil {
				log("task_recovery", "legacy retry normalization time budget reached; skipped remaining legacy rows")
			}
			return
		}
		page, err := a.tasks.List("identify", "queued", after, 200)
		if err != nil {
			if log != nil {
				log("task_recovery", "legacy retry scan failed: "+scrub(err.Error()))
			}
			return
		}
		for _, task := range page.Tasks {
			if scanCtx.Err() != nil {
				return
			}
			if task.Command != workflow.CommandSearch || task.NotBeforeNS != 0 || task.WorkflowJobID == "" {
				continue
			}
			job, jobErr := a.flows.Job(task.WorkflowJobID)
			if jobErr != nil || job == nil || job.Stage != "searching" || job.SearchRetryAfterSec <= 0 {
				continue
			}
			due := job.UpdatedNS + int64(job.SearchRetryAfterSec)*int64(time.Second)
			if _, err = a.tasks.Schedule("legacy-schedule-"+task.ID+"-"+strconv.FormatUint(task.Revision, 10), task.ID, due, a.currentNow().UnixNano()); err == nil {
				updated++
			}
		}
		if len(page.Next) == 0 {
			break
		}
		after = page.Next
		if !sleepContext(scanCtx, startupQueuedReconcilePageDelay) {
			return
		}
	}
	if updated > 0 && log != nil {
		log("task_recovery", "normalized "+strconv.Itoa(updated)+" legacy retry deadline(s)")
	}
}

// reconcilePublishedRoots closes roots that reached publishing without a
// process follow-up, or retained a stale VERIFY_FAILED after the verified
// library record became visible. Only roots already present in the verified
// audio catalogue are touched, and only after a ten-minute grace period. This
// changes bookkeeping; it never copies, deletes or rewrites music.
func (a *App) reconcilePublishedRoots(stop <-chan struct{}, now time.Time, log StartupLogger) {
	if stopped(stop) {
		return
	}
	published, err := audiorelease.Albums(a.engine)
	if err != nil {
		if log != nil {
			log("workflow_reconcile", "audio catalogue unavailable: "+scrub(err.Error()))
		}
		return
	}
	cutoff := now.Add(-10 * time.Minute).UnixNano()
	// 仅对已在核验曲库目录中出现的 rootID 做 O(1) 点查，避免启动阶段全表扫描
	// workflow-root/ 与其它启动任务争抢 Pebble 读 IO。
	candidates := map[string]int64{}
	for rootID := range published {
		if stopped(stop) {
			return
		}
		if !workflow.ValidID(rootID) {
			continue
		}
		job, jobErr := a.flows.Job(rootID)
		if jobErr != nil || job == nil {
			continue
		}
		publicationBoundary := job.Stage == "publishing" || job.Stage == "notifying"
		reconcilableVerifyFailure := job.Stage == "failed" && job.ErrorClass == "VERIFY_FAILED"
		if job.ParentJobID == "" && job.RootID == job.ID && (publicationBoundary || reconcilableVerifyFailure) && job.UpdatedNS <= cutoff {
			candidates[job.ID] = job.UpdatedNS
		}
	}
	reconciled := 0
	for root := range candidates {
		if stopped(stop) {
			break
		}
		if job, changed, err := a.flows.ReconcilePublishedRoot(root, cutoff, now.UnixNano()); err != nil {
			if log != nil {
				log("workflow_reconcile", "root "+root+" failed: "+scrub(err.Error()))
			}
		} else if changed && job != nil {
			reconciled++
		}
	}
	if reconciled > 0 && log != nil {
		log("workflow_reconcile", "closed "+strconv.Itoa(reconciled)+" published root(s)")
	}
}

func libraryReconcileFailureSafe(class string) bool {
	switch class {
	case "AUDIO_REJECTED", "AUDIO_MISSING", "LIBRARY_CONFLICT", "NO_AUDIO", "ALREADY_IN_LIBRARY", "INGEST_FAILED":
		return true
	default:
		return false
	}
}

func (a *App) failedRootRecordingIdentity(job workflow.Job) (string, string, bool) {
	if job.ActiveTaskID != "" {
		if raw, found, err := a.tasks.Data(job.ActiveTaskID, "arguments", 0); err == nil && found {
			if plan, decodeErr := decodePlan(raw); decodeErr == nil {
				artist := strings.TrimSpace(plan.ExpectedArtist)
				title := strings.TrimSpace(firstNonEmpty(plan.PlaylistTrack, plan.ExpectedTitle))
				if artist != "" && title != "" {
					return artist, title, true
				}
			}
		}
	}
	label := strings.TrimSpace(job.Label)
	for _, separator := range []string{" - ", " — ", " – "} {
		if at := strings.Index(label, separator); at > 0 {
			artist := strings.TrimSpace(label[:at])
			title := strings.TrimSpace(label[at+len(separator):])
			if artist != "" && title != "" {
				return artist, title, true
			}
			break
		}
	}
	return "", "", false
}

// reconcileLibrarySatisfiedRoots closes acquisition failures when an explicit
// library reindex proves the exact title and credited artist are already on
// disk. It never closes quality upgrades, ambiguous identity failures, token
// debt or review states, and it never invents a download receipt.
func (a *App) reconcileLibrarySatisfiedRoots(now time.Time, log StartupLogger) int {
	return a.reconcileLibrarySatisfiedRootsContext(context.Background(), now, log)
}

func (a *App) reconcileLibrarySatisfiedRootsContext(ctx context.Context, now time.Time, log StartupLogger) int {
	if ctx == nil {
		ctx = context.Background()
	}
	cutoff := now.Add(-10 * time.Minute).UnixNano()
	index, err := a.loadPlaylistLibrary()
	if err != nil {
		if log != nil {
			log("workflow_reconcile", "library index load failed: "+scrub(err.Error()))
		}
		return 0
	}
	var after []byte
	reconciled := 0
	for {
		if ctx.Err() != nil {
			break
		}
		page, err := a.flows.List(after, 200)
		if err != nil {
			if log != nil {
				log("workflow_reconcile", "library-satisfied scan failed: "+scrub(err.Error()))
			}
			break
		}
		for _, job := range page.Jobs {
			if ctx.Err() != nil {
				break
			}
			if job.ParentJobID != "" || job.RootID != job.ID || job.Stage != "failed" ||
				job.UpdatedNS > cutoff || !libraryReconcileFailureSafe(job.ErrorClass) {
				continue
			}
			artist, title, ok := a.failedRootRecordingIdentity(job)
			if !ok || !index.hasRecordingIdentity(artist, title) {
				continue
			}
			if _, changed, err := a.flows.ReconcileLibrarySatisfiedRoot(job.ID, cutoff, now.UnixNano()); err != nil {
				if log != nil {
					log("workflow_reconcile", "library-satisfied root "+job.ID+" failed: "+scrub(err.Error()))
				}
			} else if changed {
				reconciled++
			}
		}
		if len(page.Next) == 0 {
			break
		}
		after = page.Next
	}
	index.commitPresenceSnapshots()
	if reconciled > 0 && log != nil {
		log("workflow_reconcile", "closed "+strconv.Itoa(reconciled)+" library-satisfied root(s)")
	}
	return reconciled
}
func stopped(stop <-chan struct{}) bool {
	if stop == nil {
		return false
	}
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

func autoRecoverableCommand(command string) bool {
	// Process is included so the workflow layer can decide on its narrow safe
	// subset. RecoverInterrupted still refuses tracker acquire stages that may
	// have spent a token; only NetEase playlist fallbacks are replayed.
	switch command {
	case workflow.CommandSearch, workflow.CommandDownload, workflow.CommandIdentify, workflow.CommandSnapshot, workflow.CommandPublish, workflow.CommandProcess:
		return true
	default:
		return false
	}
}

func (a *App) restoreDownloadCredentials(jobID string) bool {
	effective, resolved := a.effectiveDownloadRequest(downloadRequest{})
	if !resolved {
		return false
	}
	origin, creds, _, _, ok := a.validDownloadSettings(effective)
	if !ok {
		return false
	}
	_, err := a.rememberQBittorrent(jobID, qbittorrentCredentials{BaseURL: origin, Username: creds.Username, Password: creds.Password})
	return err == nil
}

func orphanTerminalStage(stage string) bool {
	switch stage {
	case "completed", "failed", "needs_review", "cancelled", "skipped":
		return true
	default:
		return false
	}
}
