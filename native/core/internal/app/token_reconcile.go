// Background token reconciliation. A token request whose answer never arrived
// is expensive to resolve: the ledger cannot tell "the site charged one token"
// from "the site never saw the request". The sweep below reads the account
// balance again and settles the row from that comparison, so a stuck request
// stops blocking the site with evidence instead of only with a deadline.
//
// It never sends a request to a tracker itself: the balance read goes through
// the same site client and the same 60-second-per-site read hold as the
// foreground path, and it only uses a saved cookie. A site without a saved
// cookie is left to the 30-minute expiry.
package app

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/tokenledger"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

const (
	// tokenReconcileInterval is how often the sweep looks for unsettled rows.
	tokenReconcileInterval = 30 * time.Second
	// tokenReconcileMinAge keeps a row that was just created out of the first
	// sweep: the foreground path may still be writing its own verdict.
	tokenReconcileMinAge = 90 * time.Second
	// tokenReleaseMinAge is the "two reads, no change" window. The
	// reservation's own observation is the first read; only a later read at
	// least this far apart counts as the second one.
	tokenReleaseMinAge = 5 * time.Minute
	// tokenReconcileBudget bounds one sweep so a slow site cannot hold the
	// ticker for long.
	tokenReconcileBudget = 20 * time.Second
	// tokenReconcileReadGap is the minimum gap between two background balance
	// reads of the same site.
	tokenReconcileReadGap = 60 * time.Second
)

// runTokenReconciler is the loop started by Open and stopped by Close.
func (a *App) runTokenReconciler(stop <-chan struct{}) {
	ticker := time.NewTicker(tokenReconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), tokenReconcileBudget)
			a.reconcileTokens(ctx, a.currentNow())
			cancel()
		}
	}
}

// reconcileTokens settles unanswered token requests from the account balance.
// It returns the number of rows it moved, which is what a test asserts on.
func (a *App) reconcileTokens(ctx context.Context, now time.Time) int {
	if a == nil || a.ledger == nil {
		return 0
	}
	// A paused pipeline does not read sites in the background either.
	if a.pipelinePaused() {
		return 0
	}
	// Expiry first: a row past the deadline must leave the in-flight set even
	// if the balance cannot be read.
	expired, _ := a.ledger.SweepExpired(now, tokenledger.UnknownExpire)
	moved := len(expired)
	retrySites := map[string]bool{}
	for _, row := range expired {
		retrySites[row.Site] = true
		a.requeueReconciledTokenJob(row.JobID, tokenledger.StateExpired,
			"令牌请求超过对账时限且无法证明是否扣费；已自动改用网易云回退，未再次发送令牌")
	}
	pending, err := a.ledger.Pending()
	if err != nil {
		if len(retrySites) > 0 {
			a.retryHeldPlaylistTokens(now, retrySites)
		}
		return moved
	}
	bySite := map[string][]tokenledger.Pending{}
	for _, row := range pending {
		if now.Sub(time.Unix(0, row.UpdatedNS)) < tokenReconcileMinAge {
			continue
		}
		bySite[row.Site] = append(bySite[row.Site], row)
	}
	for site, rows := range bySite {
		if !a.tokenReadAllowed(site, now) {
			continue
		}
		// A saved cookie is the only credential a background sweep may use.
		cookie, ok := a.savedCookie(site)
		if !ok || cookie == "" {
			continue
		}
		a.markTokenRead(site, now)
		observation, called, err := a.observeBalance(ctx, site, cookie, false, "")
		if err != nil || !called || !observation.Known || observation.ErrorClass != "" {
			continue
		}
		for _, row := range rows {
			state, note := reconcileVerdict(now, row, observation)
			if state == "" {
				continue
			}
			if _, err := a.ledger.AdvancePending(now, row, state, note); err == nil {
				moved++
				retrySites[site] = true
				if state == tokenledger.StateConfirmed {
					if job, err := a.flows.Job(row.JobID); err == nil && job != nil && strings.HasPrefix(job.BatchID, "pl-") && job.Stage != "needs_review" {
						a.tryAutoDownload(row.JobID)
					}
				}
				a.requeueReconciledTokenJob(row.JobID, state, note)
			}
		}
	}
	a.retryHeldPlaylistTokens(now, retrySites)
	return moved
}

// requeueReconciledTokenJob closes a still-blocked acquisition after the
// ledger has a terminal verdict. A NetEase playlist always uses its native
// source fallback. A library maintenance job with streaming enabled does the
// same; without a usable fallback it may retry only after a proven zero-spend
// verdict and otherwise settles instead of leaving a permanent review row.
func (a *App) requeueReconciledTokenJob(requestID, state, note string) bool {
	job, err := a.flows.Job(requestID)
	if err != nil || job == nil || job.Stage != "needs_review" || job.ReviewKind != "token" ||
		job.Paused || job.CancelRequested {
		return false
	}
	plan := a.tokenReviewPlan(*job)
	playlistFallback := isNeteasePlaylistFallback(job.BatchID, plan)
	fallbackUsable := tokenReviewFallbackUsable(*job, plan)

	// RELEASED is positive evidence that no token was charged. Library work
	// gets one bounded retry, while a NetEase playlist still prefers its
	// source fallback so it cannot loop on the same tracker indefinitely.
	if state == tokenledger.StateReleased && !playlistFallback && job.TokenRetryCount < tokenReviewRetryLimit {
		request := boundedReviewRequestID("token-released-retry-" + requestID + "-" + strconv.FormatUint(job.Revision, 10))
		result, retryErr := a.flows.Review(request, requestID, workflow.ReviewDecision{Action: "retry"}, a.now().UnixNano())
		if retryErr == nil && result.Job != nil {
			a.clearAutoReviewCooldown(requestID)
			return true
		}
	}

	if fallbackUsable {
		reason := strings.TrimSpace(note)
		switch state {
		case tokenledger.StateConfirmed:
			reason = "余额变化确认令牌已消耗，但本次没有取得种子；已自动改用流媒体回退，未重复请求令牌"
		case tokenledger.StateReleased:
			reason = "余额对账确认上次请求未扣费；为避免结果不明时重复请求，已自动改用流媒体回退"
		case tokenledger.StateExpired:
			reason = "令牌请求超过对账时限且无法证明是否扣费；已自动改用流媒体回退，未再次发送令牌"
		}
		request := boundedReviewRequestID("token-fallback-" + requestID + "-" + strconv.FormatUint(job.Revision, 10))
		_, err = a.flows.RequeueTokenFallback(request, requestID, a.now().UnixNano(), reason)
		if err == nil {
			a.clearAutoReviewCooldown(requestID)
			return true
		}
	}

	// No streaming route is usable. A released request can still be retried
	// safely; a confirmed or expired request cannot. Settle the latter as
	// skipped so a possibly charged token never stays in the review queue.
	action := "retry"
	if state != tokenledger.StateReleased {
		action = "skip"
	}
	request := boundedReviewRequestID("token-reconcile-" + action + "-" + requestID + "-" + strconv.FormatUint(job.Revision, 10))
	result, resolveErr := a.flows.Review(request, requestID, workflow.ReviewDecision{Action: action}, a.now().UnixNano())
	if resolveErr == nil && result.Job != nil {
		a.clearAutoReviewCooldown(requestID)
		return true
	}
	return false
}

// tokenReadAllowed keeps the background reads to one per site per
// tokenReconcileReadGap, independent of the ledger's failure holds.
func (a *App) tokenReadAllowed(site string, now time.Time) bool {
	a.reconcileMu.Lock()
	defer a.reconcileMu.Unlock()
	if last, ok := a.lastTokenRead[site]; ok && now.Sub(last) < tokenReconcileReadGap {
		return false
	}
	return true
}

func (a *App) markTokenRead(site string, now time.Time) {
	a.reconcileMu.Lock()
	defer a.reconcileMu.Unlock()
	if a.lastTokenRead == nil {
		a.lastTokenRead = map[string]time.Time{}
	}
	a.lastTokenRead[site] = now
}

// reconcileVerdict is the decision table for one unsettled row:
//
//   - balance lower than the reservation saw -> the token was spent: CONFIRMED
//   - balance unchanged after the release window -> it was not: RELEASED
//   - balance higher, or too early, or nothing known -> wait for the next sweep
//
// A row without a known balance at reservation time cannot be judged; it is
// left to the expiry deadline.
func reconcileVerdict(now time.Time, row tokenledger.Pending, observation tokenledger.Observation) (string, string) {
	if !row.BalanceKnown || !observation.Known || row.AccountID == "" || row.AccountID != observation.AccountID || observation.ObservedAtNS <= row.UpdatedNS {
		return "", ""
	}
	if observation.Balance < row.Balance {
		return tokenledger.StateConfirmed, "对账：站点余额已减少，判定这次请求扣了令牌"
	}
	if observation.Balance > row.Balance {
		// Tokens were added since the reservation: no conclusion about the
		// spend, and the difference cannot be used as evidence either way.
		return "", ""
	}
	if row.ObservedAtNS == 0 || now.Sub(time.Unix(0, row.ObservedAtNS)) < tokenReleaseMinAge {
		return "", ""
	}
	return tokenledger.StateReleased, "对账：余额两次读数一致，判定这次请求没有扣费"
}

// Resume just one previously rejected album per site when reconciliation
// frees the account. Each retry must obtain a fresh balance and reserve again.
func (a *App) retryHeldPlaylistTokens(now time.Time, sites map[string]bool) {
	for cursor := []byte(nil); len(sites) > 0; {
		page, err := a.flows.List(cursor, 100)
		if err != nil {
			return
		}
		for _, job := range page.Jobs {
			if job.Stage != "needs_review" || job.ErrorClass != tokenledger.ClassAccountHold || job.Paused || job.CancelRequested || !strings.HasPrefix(job.BatchID, "pl-") {
				continue
			}
			raw, found, err := a.tasks.Data(job.ActiveTaskID, "arguments", 0)
			var plan SearchPlan
			if err != nil || !found || json.Unmarshal(raw, &plan) != nil || plan.PlaylistTrack == "" || !sites[plan.SelectedSite] {
				continue
			}
			if job.TokenRetryCount >= tokenReviewRetryLimit {
				request := boundedReviewRequestID("FL-fallback-" + job.ID + "-" + strconv.FormatUint(job.Revision, 10))
				if _, err := a.flows.RequeueTokenFallback(request, job.ID, now.UnixNano(), "令牌核对重试已达上限；已自动改用网易云回退，未重复使用令牌"); err == nil {
					delete(sites, plan.SelectedSite)
				}
				continue
			}
			request := boundedReviewRequestID("FL-retry-" + job.ID + "-" + strconv.FormatUint(job.Revision, 10))
			if _, err := a.flows.Review(request, job.ID, workflow.ReviewDecision{Action: "retry"}, now.UnixNano()); err == nil {
				delete(sites, plan.SelectedSite)
			}
		}
		if len(page.Next) == 0 {
			return
		}
		cursor = page.Next
	}
}
