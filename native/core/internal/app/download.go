// Download is the qBittorrent download lane: POST /v1/jobs/{id}/download
// starts it, and the download_release executor runs it.
//
// Credentials live only in the app's in-memory secrets map, under
// "<job id>/qbittorrent" as JSON, and are dropped when the execution
// attempt ends (success, failure or cancellation). They are never written
// to disk, never logged and never returned. The durable download plan
// carries no credentials at all, so a retry has to re-supply them through
// POST /v1/jobs/{id}/download.
//
// The chain, and where each step lives:
//
//  1. StartDownload (workflow) completes the blocked acquire task and queues
//     the download task on the same job, moving it to downloading.
//  2. The executor reads the stored torrent receipt from evidence, parses
//     the metainfo, logs in to qBittorrent, and either adds the torrent
//     stopped or resumes the one the client already holds (Query first, so
//     a retry never adds twice). Ownership is re-verified against the live
//     row before any mutation.
//  3. After Start, the executor polls until the client reports the torrent
//     complete (finished state, progress 1, every expected file at
//     progress 1). A poll timeout fails the task with DOWNLOAD_TIMEOUT; the
//     torrent is left in the client as it is — neither this client nor the
//     Python adapter exposes a stop operation — and a retry resumes it.
//  4. Archive moves the finished torrent into <state>/seeds/<task id>
//     through the client (setLocation + setDownloadPath), then verifies the
//     move byte by byte and requires the old directory to be empty. The
//     torrent keeps seeding from the new location: publish verifies the
//     library copies, never the seed files, so seeding is unaffected by
//     publishing.
//  5. Ingest copies each .wav/.flac from the seed directory into incoming/
//     and releases it with audiorelease.Release (Origin "local_import":
//     the file reached incoming/ by the executor copying it, not by a
//     person placing it by hand), collecting publish receipts.
//  6. The executor completes the download task with EdgeAdvance
//     downloading -> validating (the validating stage task carries the
//     receipts in its payload) and then calls RecordRelease on the root
//     job, which moves the root to publishing with the single publish
//     task for these receipts. If RecordRelease fails after the Complete,
//     the executor does NOT fail the job: the validating task still
//     carries the receipts and re-attempts the same RecordRelease
//     idempotently before completing the process job terminally (see
//     finishValidating). The process job never gets its own publish task:
//     evidence ids are global and the stored record embeds the owning
//     job, so a second publish task verifying the same receipts would
//     collide on the release record and on every per-track record and
//     fail with ErrStale.
//
// Free evidence: the acquire executor only fetches a torrent without a
// token after sitefree confirmed it free for this user (personal free, or
// global free on a non-token site). A token fetch is confirmed only after
// a correlated spend record or after the site shows that free took effect.
// UseToken on the receipt is not itself confirmation. The plan's
// FreeConfirmed bit is set only for those two cases. StartDownload refuses
// anything else, and the executor re-checks through AddStopped.
package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/qbittorrent"
	"github.com/wsdbb72/MusicOps/native/core/internal/scheduler"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/tokenledger"
	"github.com/wsdbb72/MusicOps/native/core/internal/torrentfetch"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

// downloadPollTimeout bounds one download execution's poll loop. A real
// album download can take a long time; the bound only stops a runaway
// poll, and a timed-out download is resumable because the torrent stays
// in the client. Tests override these variables.
var downloadPollTimeout = 2 * time.Hour
var downloadPollInterval = 2 * time.Second
var downloadStallTimeout = 10 * time.Minute

// downloadArchiveSettleTimeout bounds waiting for the client to report a
// setLocation / setDownloadPath move.
var downloadArchiveSettleTimeout = 30 * time.Second

// downloadPlan is the durable, secret-free description of one download.
// It is the download task's payload, so it is stored in Pebble: it must
// never contain credentials.
type downloadPlan struct {
	RootJobID      string               `json:"root_job_id"`
	JobID          string               `json:"job_id"`
	Site           string               `json:"site"`
	ResourceID     string               `json:"resource_id"`
	InfoHash       string               `json:"infohash"`
	ExpectedTitle  string               `json:"expected_title"`
	ExpectedArtist string               `json:"expected_artist,omitempty"`
	FreeConfirmed  bool                 `json:"free_confirmed"`
	UpgradeTracks  []localWorkflowTrack `json:"upgrade_tracks,omitempty"`
	// UpgradeHiRes 是升级场景下「16-bit 追升 Hi-Res」开关快照；nil 沿用默认开启。
	UpgradeHiRes     *bool  `json:"upgrade_hires,omitempty"`
	PlaylistBatch    bool   `json:"playlist_batch,omitempty"`
	PlaylistTrack    string `json:"playlist_track,omitempty"`
	ExpectedDuration int    `json:"expected_duration,omitempty"`
	TrackOnly        bool   `json:"track_only,omitempty"`
	FreeMethod       string `json:"free_method"`
	SavePath         string `json:"save_path,omitempty"`
	Category         string `json:"category,omitempty"`
	Tags             string `json:"tags,omitempty"`
}

// qbittorrentCredentials is the in-memory-only qBittorrent login for one
// download attempt. It is stored JSON-encoded under "<job id>/qbittorrent"
// in the app's secrets map and dropped when the attempt ends. Generation
// counts the remember calls for the job: an executor only drops the
// credentials of its own attempt, because a retry can re-supply fresh
// credentials while the previous attempt is still unwinding, and the stale
// forget must not delete those.
type qbittorrentCredentials struct {
	BaseURL    string `json:"base_url"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	Generation uint64 `json:"generation,omitempty"`
}

func (a *App) rememberQBittorrent(jobID string, creds qbittorrentCredentials) (uint64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if raw, ok := a.secrets[jobID+"/qbittorrent"]; ok {
		var previous qbittorrentCredentials
		if err := json.Unmarshal([]byte(raw), &previous); err == nil {
			creds.Generation = previous.Generation + 1
		}
	}
	encoded, err := json.Marshal(creds)
	if err != nil {
		return 0, err
	}
	a.secrets[jobID+"/qbittorrent"] = string(encoded)
	return creds.Generation, nil
}

func (a *App) qbittorrentSecret(jobID string) (qbittorrentCredentials, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	raw, ok := a.secrets[jobID+"/qbittorrent"]
	if !ok {
		return qbittorrentCredentials{}, false
	}
	var creds qbittorrentCredentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil || creds.BaseURL == "" || creds.Username == "" || creds.Password == "" {
		return qbittorrentCredentials{}, false
	}
	return creds, true
}

// forgetQBittorrent drops the stored login only when it is still the
// generation the caller read: a newer remember (a retry that re-supplied
// credentials) leaves the fresh login alone.
func (a *App) forgetQBittorrent(jobID string, generation uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	raw, ok := a.secrets[jobID+"/qbittorrent"]
	if !ok {
		return
	}
	var stored qbittorrentCredentials
	if err := json.Unmarshal([]byte(raw), &stored); err != nil || stored.Generation != generation {
		return
	}
	delete(a.secrets, jobID+"/qbittorrent")
}

// downloadRecordID derives the qBittorrent-side task id for one process
// job. Record ids allow only [A-Za-z0-9_-]{1,120} while workflow job ids
// contain colons, so the id is the job id with other characters folded to
// "-" plus a short hash of the original: two jobs that fold alike still
// get different ids, and the same job always gets the same id, so a retry
// resumes the same client torrent instead of adding a second one.
func downloadRecordID(jobID string) string {
	sum := sha256.Sum256([]byte("download-record/" + jobID))
	suffix := hex.EncodeToString(sum[:4])
	var b strings.Builder
	for _, r := range jobID {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	base := b.String()
	if len(base) > 100 {
		base = base[:100]
	}
	return base + "-" + suffix
}

// downloadFailure is a download step that failed for a known, reportable
// reason. The class is what the job records; the message is what the
// operator sees.
type downloadFailure struct {
	Class   string
	Message string
}

func (e *downloadFailure) Error() string { return e.Class + ": " + e.Message }

func downloadError(class, message string) *downloadFailure {
	return &downloadFailure{Class: class, Message: message}
}

// torrentReceipt reads the newest stored torrent receipt for one job. When
// site or resource is set it must match. Receipts written before FetchedAtNS
// was introduced keep their legacy zero timestamp; among equally timed rows
// the later evidence entry wins deterministically.
func (a *App) torrentReceipt(jobID, site, resource string) (torrentfetch.Receipt, error) {
	inspection, err := a.flows.Inspect(jobID)
	if err != nil {
		return torrentfetch.Receipt{}, err
	}
	var best torrentfetch.Receipt
	found := false
	for _, item := range inspection.Evidence {
		payload, payloadFound, err := a.flows.EvidenceData(item.ID)
		if err != nil || !payloadFound {
			continue
		}
		var receipt torrentfetch.Receipt
		if err := json.Unmarshal(payload, &receipt); err != nil || receipt.Site == "" || receipt.MetaSHA256 == "" || receipt.Path == "" {
			continue
		}
		if site != "" && receipt.Site != site {
			continue
		}
		if resource != "" && receipt.ResourceID != resource {
			continue
		}
		if !found || receipt.FetchedAtNS > best.FetchedAtNS ||
			receipt.FetchedAtNS == best.FetchedAtNS && receipt.MetaSHA256 > best.MetaSHA256 {
			best = receipt
			found = true
		}
	}
	if found {
		return best, nil
	}
	return torrentfetch.Receipt{}, errors.New("no saved torrent receipt for this job")
}

// readTorrentBytes reads the .torrent file a receipt points at. The path
// comes from our own evidence, but it is still refused when it escapes the
// state directory, and the bytes are capped at the fetch limit.
func (a *App) readTorrentBytes(receipt torrentfetch.Receipt) ([]byte, error) {
	path, err := resolveInDir(a.Dir, receipt.Path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, 8<<20+1))
}

// downloadControlRequest is one POST /v1/jobs/{id}/download/control body. The
// login is optional: without it the saved qBittorrent settings are used, the
// same way the download start resolves them.
type downloadControlRequest struct {
	Action   string `json:"action"`
	BaseURL  string `json:"base_url"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// controlDownload acts on the qBittorrent side of one download and keeps the
// workflow job in step:
//
//	pause   the job pauses (its executor blocks at the next checkpoint) and the
//	        torrent is paused in the client.
//	resume  the torrent starts again and the job resumes.
//	delete  the job is cancelled (when it is still running) and the torrent is
//	        removed from the client. Files are kept: the partial download stays
//	        for inspection, and the library copy is never touched here.
//	recheck re-verifies the torrent data; the job is not moved.
//
// Each action touches the workflow first where a race could otherwise turn a
// paused/removed torrent into a failed job, and the executor tolerates both
// cases (see pollDownload).
func (a *App) controlDownload(w http.ResponseWriter, r *http.Request) {
	var body downloadControlRequest
	if err := decode(r, &body); err != nil || strings.ContainsAny(body.BaseURL+body.Username+body.Password, "\r\n") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	switch body.Action {
	case "pause", "resume", "delete", "recheck":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "动作只能是 pause、resume、delete、recheck"})
		return
	}
	id := r.PathValue("id")
	job, err := a.flows.Job(id)
	if err != nil || job == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND"})
		return
	}
	removable := body.Action == "delete" && job.Stage == "failed"
	if job.Stage != "downloading" && !removable {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "WORKFLOW_REJECTED", "error": "只有下载中的任务可以" + body.Action})
		return
	}
	plan, err := a.downloadPlanFor(job)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "WORKFLOW_REJECTED", "error": "这条任务没有下载计划"})
		return
	}
	effective, resolved := a.effectiveDownloadRequest(downloadRequest{BaseURL: body.BaseURL, Username: body.Username, Password: body.Password})
	if !resolved {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "没有可用的 qBittorrent 登录"})
		return
	}
	origin, creds, _, _, ok := a.validDownloadSettings(effective)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "qBittorrent 登录不完整"})
		return
	}
	client, err := qbittorrent.NewClient(qbittorrent.Config{BaseURL: origin, Username: creds.Username, Password: creds.Password})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if err := client.Login(r.Context()); err != nil {
		class := "QBITTORENT_UNAVAILABLE"
		if errors.Is(err, qbittorrent.ErrAuthFailed) {
			class = "AUTH_FAILED"
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": class, "error": "qBittorrent 登录失败"})
		return
	}
	nowNS := time.Now().UnixNano()
	control := func(action string) error {
		_, err := a.flows.Control(boundedReviewRequestID("download-control-"+id+"-"+action+"-"+strconv.FormatInt(nowNS, 10)), id, action, nowNS)
		if err != nil {
			if errors.Is(err, workflow.ErrStale) {
				return nil // the job already moved on; the client action still applies
			}
			return err
		}
		return nil
	}
	applied := map[string]any{"ok": true, "job_id": id, "action": body.Action}
	// Serialize with ensureTorrent: the control either acts on a torrent the
	// executor already added and verified, or the executor observes the updated
	// job state before adding. Without this, pause/resume/recheck can race
	// ensureTorrent's stopped-state ownership check (causing OWNERSHIP_FAILED),
	// and delete can race add/cleanup.
	unlock := a.lockKey("download-torrent-" + downloadRecordID(id))
	defer unlock()
	switch body.Action {
	case "pause":
		// Pause the job before the torrent: after this returns, the executor
		// blocks at its next checkpoint instead of reading a stopped torrent
		// as a failure.
		if err := control("pause"); err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "WORKFLOW_REJECTED", "error": err.Error()})
			return
		}
		if err := client.Pause(r.Context(), plan.InfoHash); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "QB_CONTROL_FAILED", "error": "任务已暂停，但 qBittorrent 没有暂停该种子", "job_paused": true})
			return
		}
		applied["torrent"] = "paused"
	case "resume":
		if err := client.Start(r.Context(), plan.InfoHash); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "QB_CONTROL_FAILED", "error": "qBittorrent 没有开始该种子，任务仍未恢复"})
			return
		}
		if err := control("resume"); err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "WORKFLOW_REJECTED", "error": err.Error(), "torrent": "started"})
			return
		}
		applied["torrent"] = "started"
	case "delete":
		// 标记由控制端点负责移除 qBittorrent 种子，避免下载执行器在取消回调里重复调用 Delete。
		a.markTorrentDeletedByControl(id)
		if job.Stage == "downloading" {
			if err := control("cancel"); err != nil {
				a.unmarkTorrentDeletedByControl(id)
				writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "WORKFLOW_REJECTED", "error": err.Error()})
				return
			}
		}
		if err := client.Delete(r.Context(), plan.InfoHash, false); err != nil {
			a.unmarkTorrentDeletedByControl(id)
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "QB_CONTROL_FAILED", "error": "任务已取消，但 qBittorrent 没有移除该种子", "job_cancelled": job.Stage == "downloading"})
			return
		}
		applied["torrent"] = "removed"
		applied["files_kept"] = true
	case "recheck":
		if err := client.Recheck(r.Context(), plan.InfoHash); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "QB_CONTROL_FAILED", "error": "qBittorrent 没有接受校验请求"})
			return
		}
		applied["torrent"] = "rechecking"
	}
	job, err = a.flows.Job(id)
	if err == nil && job != nil {
		applied["stage"] = job.Stage
		applied["paused"] = job.Paused
	}
	writeJSON(w, http.StatusOK, applied)
}

// downloadPlanFor reads the durable download plan of one job from its active
// download task. A job whose active task is not a download has no plan.
func (a *App) downloadPlanFor(job *workflow.Job) (downloadPlan, error) {
	if job == nil || job.ActiveTaskID == "" {
		return downloadPlan{}, errors.New("job has no active task")
	}
	task, err := a.tasks.Get(job.ActiveTaskID)
	if err != nil || task == nil || task.Command != workflow.CommandDownload {
		return downloadPlan{}, errors.New("job is not running a download task")
	}
	raw, found, err := a.tasks.Data(task.ID, "arguments", 0)
	if err != nil || !found {
		return downloadPlan{}, errors.New("download plan is missing")
	}
	var plan downloadPlan
	if err := json.Unmarshal(raw, &plan); err != nil || plan.InfoHash == "" {
		return downloadPlan{}, errors.New("download plan is invalid")
	}
	return plan, nil
}

// downloadJob starts a qBittorrent download for one blocked acquire job.
//
// The request body carries the qBittorrent login (base_url, username,
// password) plus optional save_path, category and tags. The login is
// stored in memory only, under "<job id>/qbittorrent", and is dropped when
// the download attempt ends; it is never written to disk, logged or
// returned. The durable plan built here carries no credentials.
//
//   - already downloading: the call is idempotent and returns the current
//     job instead of queuing a second download task.
//   - failed download task: a call with fresh credentials re-supplies them
//     and retries the download task through the review retry path, so a
//     credential failure is recoverable without a second endpoint.
//   - anything else: the job must be a needs_review acquire job (candidate
//     or token) with a saved torrent receipt, or the call is refused with
//     409. A token job is downloadable while its request is provisional: the
//     torrent bytes are already in hand and the download never sends
//     usetoken again (D3 balanced).
//
// downloadRequest is one POST /v1/jobs/{id}/download body. The login is
// memory-only; the rest is stored in the durable download plan.
type downloadRequest struct {
	BaseURL  string `json:"base_url"`
	Username string `json:"username"`
	Password string `json:"password"`
	SavePath string `json:"save_path"`
	Category string `json:"category"`
	Tags     string `json:"tags"`
}

func (a *App) downloadJob(w http.ResponseWriter, r *http.Request) {
	var body downloadRequest
	if err := decode(r, &body); err != nil || strings.ContainsAny(body.BaseURL+body.Username+body.Password+body.SavePath+body.Category+body.Tags, "\r\n") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	id := r.PathValue("id")
	unlockJob := a.lockKey("job:" + id)
	defer unlockJob()
	job, err := a.flows.Job(id)
	if err != nil || job == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND"})
		return
	}
	if job.Stage == "downloading" && job.ActiveTaskID == workflow.DownloadTaskID(id) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": publicJob(*job), "stage": job.Stage, "download_task_id": job.ActiveTaskID, "replayed": true})
		return
	}
	if job.Stage == "failed" {
		a.downloadRetry(w, id, *job, body)
		return
	}
	if job.Stage != "needs_review" || (job.ReviewKind != "candidate" && job.ReviewKind != "token") || job.TaskType != "album" {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "WORKFLOW_REJECTED", "error": "job stage " + job.Stage + " cannot start a download"})
		return
	}
	effective, resolved := a.effectiveDownloadRequest(body)
	if !resolved {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	origin, creds, category, tags, ok := a.validDownloadSettings(effective)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	body = effective
	plan, err := a.buildDownloadPlan(*job, body.SavePath, category, tags)
	if err != nil {
		code, message := "NO_TORRENT_RECEIPT", "这条任务还没有已保存的种子"
		if errors.Is(err, errTokenNotSettled) {
			code, message = "TOKEN_NOT_SETTLED", "令牌请求还没有结论或已确认未扣费，这次不能开始下载；先在令牌页核对"
		}
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": code, "error": message})
		return
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "DOWNLOAD_UNAVAILABLE"})
		return
	}
	gen, err := a.rememberQBittorrent(id, qbittorrentCredentials{BaseURL: origin, Username: creds.Username, Password: creds.Password})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "DOWNLOAD_UNAVAILABLE"})
		return
	}
	nowNS := time.Now().UnixNano()
	result, err := a.flows.StartDownload("download-"+id+"-"+strconv.FormatInt(nowNS, 10), id, workflow.DownloadInput{
		Plan: encoded, Site: plan.Site, ResourceID: plan.ResourceID, InfoHash: plan.InfoHash, FreeConfirmed: plan.FreeConfirmed,
	}, nowNS)
	if err != nil {
		a.forgetQBittorrent(id, gen)
		status, code := http.StatusInternalServerError, "JOBS_UNAVAILABLE"
		switch {
		case errors.Is(err, workflow.ErrNotFound):
			status, code = http.StatusNotFound, "NOT_FOUND"
		case errors.Is(err, dataengine.ErrInvalidRequest):
			status, code = http.StatusBadRequest, "INVALID_REQUEST"
		case errors.Is(err, workflow.ErrStale):
			status, code = http.StatusConflict, "WORKFLOW_REJECTED"
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": err.Error()})
		return
	}
	stage := "downloading"
	if result.Job != nil {
		stage = result.Job.Stage
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "job": publicJob(*result.Job), "stage": stage, "download_task_id": workflow.DownloadTaskID(id)})
}

// downloadSourceRoot resolves the qBittorrent save path. A per-task value is
// kept, while the default follows the configured work directory so torrent
// payloads cannot silently land on the state SSD after that setting changes.
func (a *App) downloadSourceRoot(configured string) string {
	if configured != "" {
		return configured
	}
	return a.workPath("downloads")
}

// downloadRetry re-supplies qBittorrent credentials for a failed download
// task and retries it. Only a failed job whose active task is the failed
// download task may take this path; anything else is refused, and a bare
// review retry without fresh credentials still fails honestly with
// MISSING_CREDENTIALS in the executor.
func (a *App) downloadRetry(w http.ResponseWriter, id string, job workflow.Job, body downloadRequest) {
	task, err := a.tasks.Get(job.ActiveTaskID)
	if err != nil || task == nil || task.Command != workflow.CommandDownload || task.State != "failed" {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "WORKFLOW_REJECTED", "error": "job stage failed cannot start a download"})
		return
	}
	effective, resolved := a.effectiveDownloadRequest(body)
	if !resolved {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	origin, creds, _, _, ok := a.validDownloadSettings(effective)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	gen, err := a.rememberQBittorrent(id, qbittorrentCredentials{BaseURL: origin, Username: creds.Username, Password: creds.Password})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "DOWNLOAD_UNAVAILABLE"})
		return
	}
	nowNS := time.Now().UnixNano()
	result, err := a.flows.Review(boundedReviewRequestID("download-retry-"+id+"-"+strconv.FormatInt(nowNS, 10)), id, workflow.ReviewDecision{Action: "retry"}, nowNS)
	if err != nil {
		a.forgetQBittorrent(id, gen)
		status, code := http.StatusInternalServerError, "JOBS_UNAVAILABLE"
		switch {
		case errors.Is(err, workflow.ErrNotFound):
			status, code = http.StatusNotFound, "NOT_FOUND"
		case errors.Is(err, dataengine.ErrInvalidRequest):
			status, code = http.StatusBadRequest, "INVALID_REQUEST"
		case errors.Is(err, workflow.ErrStale):
			status, code = http.StatusConflict, "WORKFLOW_REJECTED"
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": publicJob(*result.Job), "stage": result.Job.Stage, "download_task_id": workflow.DownloadTaskID(id)})
}

// validDownloadSettings validates the qBittorrent settings from a download
// request: a clean origin (plain HTTP only for loopback/private hosts), a
// non-empty login, an absolute save path when one is given, and defaults
// for category and tags. It returns the cleaned origin, not the raw input.
func (a *App) validDownloadSettings(body downloadRequest) (string, qbittorrentCredentials, string, string, bool) {
	origin, err := qbittorrent.ValidateBaseURL(body.BaseURL)
	if err != nil || body.Username == "" || body.Password == "" {
		return "", qbittorrentCredentials{}, "", "", false
	}
	if body.SavePath != "" && !filepath.IsAbs(body.SavePath) {
		return "", qbittorrentCredentials{}, "", "", false
	}
	category := body.Category
	if category == "" {
		category = qbittorrent.DefaultCategory
	}
	tags := body.Tags
	if tags == "" {
		tags = qbittorrent.ProjectTag
	}
	for _, tag := range strings.Split(tags, ",") {
		if strings.TrimSpace(tag) == "" {
			return "", qbittorrentCredentials{}, "", "", false
		}
	}
	return origin, qbittorrentCredentials{BaseURL: origin, Username: body.Username, Password: body.Password}, category, tags, true
}

// errTokenNotSettled means the token state forbids this download: the request
// is still in flight, was released unspent, or has no record.
var errTokenNotSettled = errors.New("token spend is not settled")

// buildDownloadPlan builds the durable, secret-free download plan for one
// acquire job from the stored search plan and the stored torrent receipt.
// A no-token receipt was fetched only after the site showed it was free.
// A token receipt counts as free only when that request's reservation is
// confirmed. A job with no receipt, or a receipt whose bytes are gone, has
// no plan.
func (a *App) buildDownloadPlan(job workflow.Job, savePath, category, tags string) (downloadPlan, error) {
	var plan SearchPlan
	inspection, err := a.flows.Inspect(job.ID)
	if err != nil {
		return downloadPlan{}, err
	}
	if inspection.Task != nil {
		if raw, found, err := a.tasks.Data(inspection.Task.ID, "arguments", 0); err == nil && found {
			_ = json.Unmarshal(raw, &plan)
		}
	}
	receipt, err := a.torrentReceipt(job.ID, "", "")
	if err != nil {
		return downloadPlan{}, err
	}
	strictFL := strings.HasPrefix(job.BatchID, "pl-") && (receipt.Site == "dicmusic" || receipt.Site == "orpheus")
	tokenEvidence := receipt.UseToken || receipt.FreeMethod == "token"
	if strictFL && !tokenEvidence && !receiptSiteFree(receipt) {
		return downloadPlan{}, errTokenNotSettled
	}
	if _, err := a.readTorrentBytes(receipt); err != nil {
		return downloadPlan{}, err
	}
	// Two honest refusals: there is no torrent to add, or the token state
	// says this download is not allowed yet. They stay distinct so the HTTP
	// layer can say which one happened.
	freeMethod := receipt.FreeMethod
	if freeMethod == "" {
		freeMethod = "site-free"
	}
	if tokenEvidence {
		tokenRequestID := receipt.TokenRequestID
		if tokenRequestID == "" {
			tokenRequestID = job.ID
		}
		result, found, err := a.ledger.Get(receipt.Site, tokenRequestID)
		if err != nil {
			return downloadPlan{}, err
		}
		if !found {
			return downloadPlan{}, errTokenNotSettled
		}
		switch result.State {
		case tokenledger.StateConfirmed, tokenledger.StateConsumed:
			freeMethod = "token"
		case tokenledger.StateRequestUnknown, tokenledger.StateExpired:
			if strictFL {
				return downloadPlan{}, errTokenNotSettled
			}
			// D3 balanced: the request was sent once and the bytes are in
			// hand. Downloading cannot spend a second token, so it proceeds
			// while reconciliation decides CONFIRMED or RELEASED_NOT_CONSUMED.
			// EXPIRED is the same permission after the deadline passed: the
			// spend is unresolved, but refusing the download would not undo
			// it.
			freeMethod = "token-provisional"
		default:
			return downloadPlan{}, errTokenNotSettled
		}
	}
	var upgrade []localWorkflowTrack
	if job.Scene == "upgrade" {
		if len(plan.LibraryTracks) == 0 {
			return downloadPlan{}, errors.New("missing verified upgrade baseline")
		}
		upgrade = plan.LibraryTracks
	}
	trackOnly := plan.NeteaseTrackOnly || plan.TrackOnly
	if strings.TrimSpace(plan.PlaylistTrack) != "" &&
		normalizeKey(plan.ExpectedTitle) == normalizeKey(plan.PlaylistTrack) {
		trackOnly = true
	}
	// 歌单任务在进入下载前即记录缺失曲目的原始位置，下载失败/重试不会丢失绑定。
	a.ensurePlaylistPlacementForTrack(job, plan, playlistTrackFromPlan(plan))
	return downloadPlan{
		UpgradeTracks: upgrade, UpgradeHiRes: plan.UpgradeHiRes,
		RootJobID: job.RootID, JobID: job.ID, Site: receipt.Site, ResourceID: receipt.ResourceID,
		InfoHash: receipt.InfoHash, ExpectedTitle: plan.ExpectedTitle, ExpectedArtist: plan.ExpectedArtist,
		PlaylistTrack: plan.PlaylistTrack, ExpectedDuration: plan.ExpectedDuration, TrackOnly: trackOnly,
		FreeConfirmed: true, FreeMethod: freeMethod, PlaylistBatch: strings.HasPrefix(job.BatchID, "pl-") || len(plan.LibraryTracks) > 0,
		SavePath: savePath, Category: category, Tags: tags,
	}, nil
}

// receiptSiteFree accepts explicit personal/global evidence and legacy
// no-token receipts from strict-FL sites. Legacy receipts could only be
// written after sitefree proved the exact torrent was free: every ordinary
// download path is rejected before a strict dicmusic/orpheus fetch.
func receiptSiteFree(receipt torrentfetch.Receipt) bool {
	switch receipt.FreeMethod {
	case "personal", "global", "site-free":
		return true
	case "":
		return !receipt.UseToken && receipt.TokenRequestID == ""
	default:
		return false
	}
}

// downloadFailureCanFallback lists failures where the acquired torrent cannot
// produce a publishable recording. The persisted album/search plan is still
// valid, so an enabled streaming fallback can finish the row without replaying
// a tracker token or starting a second ordinary tracker download. Invalid or
// unsafe plans remain terminal until the caller supplies new evidence.
func downloadFailureCanFallback(class string) bool {
	switch strings.ToUpper(strings.TrimSpace(class)) {
	case "QBITTORENT_UNAVAILABLE", "MISSING_CREDENTIALS", "INVALID_QBITTORRENT", "AUTH_FAILED",
		"ADD_UNKNOWN", "OWNERSHIP_FAILED", "DOWNLOAD_TIMEOUT", "DOWNLOAD_STOPPED",
		"DOWNLOAD_BLOCKED", "DOWNLOAD_STALLED", "START_FAILED",
		"AUDIO_REJECTED", "AUDIO_MISSING", "NO_AUDIO", "LIBRARY_CONFLICT",
		"QUALITY_NOT_PROVEN", "UPGRADE_IDENTITY_AMBIGUOUS", "UPGRADE_IDENTITY_UNPROVEN",
		"INGEST_FAILED":
		return true
	default:
		return false
	}
}

// fallbackDownloadToStreaming advances a downloading task to the durable
// fallback stage when the original plan permits streaming. It reuses the
// process task's stored SearchPlan and never claims that a torrent downloaded.
func (a *App) fallbackDownloadToStreaming(execution *scheduler.Execution, jobID, reason string) (scheduler.Outcome, bool, error) {
	if a == nil || execution == nil || strings.TrimSpace(jobID) == "" {
		return scheduler.Outcome{}, false, nil
	}
	job, err := a.flows.Job(jobID)
	if err != nil || job == nil || job.Stage != "downloading" {
		return scheduler.Outcome{}, false, err
	}
	raw, found, err := a.tasks.Data(jobID, "arguments", 0)
	if err != nil || !found {
		return scheduler.Outcome{}, false, err
	}
	plan, err := decodePlan(raw)
	if err != nil {
		return scheduler.Outcome{}, false, nil
	}
	if !tokenReviewFallbackUsable(*job, plan) {
		return scheduler.Outcome{}, false, nil
	}
	message := strings.TrimSpace(reason)
	if message == "" {
		message = "下载客户端暂不可用"
	}
	message += "；已自动切换流媒体回退，未重复使用令牌或普通站内下载"
	if _, err := a.flows.Complete(intentID("download-fallback", execution.Token().ID, execution.Token().Fence), execution.Token(), workflow.Complete{
		Edge: workflow.EdgeAdvance, NextStage: "fallback", TaskState: "completed", Result: raw, Message: message, NowNS: a.now().UnixNano(),
	}); err != nil {
		return scheduler.Outcome{}, false, err
	}
	return scheduler.Outcome{State: "completed", Message: message}, true, nil
}

// failDownload fails the download task and moves the job to "failed" in one
// atomic workflow step, like failPublish. Eligible infrastructure failures
// hand off to streaming first; anything else stays visible as failed and can
// be retried with fresh credentials through POST /v1/jobs/{id}/download.
func (a *App) failDownload(execution *scheduler.Execution, class, message string) (scheduler.Outcome, error) {
	token := execution.Token()
	// An operator cancel wins over a step failure it caused (for example the
	// torrent disappearing from the client while a checkpoint was starting).
	if a.downloadCancelRequested(execution) {
		return a.cancelDownload(execution)
	}
	if downloadFailureCanFallback(class) {
		if task, taskErr := a.tasks.Get(token.ID); taskErr == nil && task != nil {
			if outcome, done, fallbackErr := a.fallbackDownloadToStreaming(execution, task.WorkflowJobID, message); done || fallbackErr != nil {
				return outcome, fallbackErr
			}
		}
	}
	if _, err := a.flows.Complete(intentID("download", token.ID, token.Fence), token, workflow.Complete{
		Edge: workflow.EdgeTerminal, NextStage: "failed", TaskState: "failed",
		ErrorClass: class, Message: message, NowNS: a.now().UnixNano(),
	}); err != nil {
		return scheduler.Outcome{}, err
	}
	a.forgetTaskRoot(token.ID)
	return scheduler.Outcome{State: "failed", ErrorClass: class, Message: message}, nil
}

// failDownloadStep is failDownload for the three-value step helpers
// (ensureTorrent, startIfStopped, pollDownload): the outcome, done=true
// and the error, so the caller returns the outcome instead of running on.
func (a *App) failDownloadStep(execution *scheduler.Execution, class, message string) (scheduler.Outcome, bool, error) {
	outcome, err := a.failDownload(execution, class, message)
	return outcome, true, err
}

// download runs one download_release task: add-or-resume in qBittorrent,
// start, poll to completion, archive into the seeding directory, ingest
// the audio, and hand the job to publishing. It fails the task (through
// failDownload) instead of inventing a result whenever the client, the
// receipt or the archive disagrees with the plan.
func (a *App) download(ctx context.Context, execution *scheduler.Execution, payload []byte) (outcome scheduler.Outcome, err error) {
	// A cancelled download must commit its own terminal state: the
	// coordinator finishes ordinary tasks, but a workflow-owned task refuses
	// that write (ErrWorkflowOwned), so returning ErrCancelled alone left the
	// task running and the job stuck in downloading (P1-9).
	ingested := false
	defer func() {
		// A cancel can also surface as ErrStale (the control wrote the task
		// while the executor held an older fence) or as a storage error. When
		// a cancel was requested before ingest wrote library files, every such
		// error is a cancellation, not an unknown effect that needs review.
		if !ingested && err != nil && (errors.Is(err, scheduler.ErrCancelled) || a.downloadCancelRequested(execution)) {
			outcome, err = a.cancelDownload(execution)
		}
	}()
	// A cancel that landed before this attempt started must commit the
	// download's own terminal state (cancelled, torrent removed), not go
	// through the generic stop(): that one interrupts the job for review with
	// a search message, which is what a pause-then-delete used to produce.
	if err := execution.Checkpoint(ctx, "download_start", 0, "准备下载"); err != nil {
		if errors.Is(err, scheduler.ErrCancelled) || a.downloadCancelRequested(execution) {
			return a.cancelDownload(execution)
		}
		return scheduler.Outcome{}, err
	}
	var plan downloadPlan
	if err := json.Unmarshal(payload, &plan); err != nil || plan.RootJobID == "" || plan.JobID == "" || plan.Site == "" || plan.ResourceID == "" || plan.InfoHash == "" || !plan.FreeConfirmed {
		return a.failDownload(execution, "INVALID_PLAN", "下载计划无效，无法开始下载")
	}
	held := execution.Token()
	task, err := a.tasks.Get(held.ID)
	if err != nil || task == nil {
		return scheduler.Outcome{}, err
	}
	job, err := a.flows.Job(task.WorkflowJobID)
	if err != nil || job == nil {
		return scheduler.Outcome{}, err
	}
	if job.Stage != "downloading" {
		// The job already moved past downloading (a retry after the first
		// attempt already advanced it, or an operator moved it). No
		// workflow edge completes this task without moving the job, so
		// return an error and let the coordinator interrupt the job for
		// review instead of inventing a transition.
		return scheduler.Outcome{}, errors.New("download task ran while the job is in stage " + job.Stage)
	}
	// A receipt may have been queued before the global tracker allowlist was
	// cleared. Re-check at the download boundary so the qBittorrent handoff
	// cannot revive a four-site download that is no longer allowed.
	if !a.siteEnabledForPlan(SearchPlan{EnabledSites: []string{plan.Site}}, plan.Site) {
		message := plan.Site + " 已被全局允许列表停用；未向 qBittorrent 添加该种子"
		if outcome, done, fallbackErr := a.fallbackDownloadToStreaming(execution, task.WorkflowJobID, message); done || fallbackErr != nil {
			return outcome, fallbackErr
		}
		return a.failDownload(execution, "SITE_DISABLED", message)
	}
	receipt, err := a.torrentReceipt(plan.JobID, plan.Site, plan.ResourceID)
	if err != nil {
		return a.failDownload(execution, "RECEIPT_MISSING", "种子收据已不在证据中，无法下载")
	}
	torrent, err := a.readTorrentBytes(receipt)
	if err != nil {
		return a.failDownload(execution, "RECEIPT_MISSING", "种子文件不可读")
	}
	meta, err := qbittorrent.ParseMetainfo(torrent)
	if err != nil {
		return a.failDownload(execution, "RECEIPT_MISMATCH", "种子文件不是有效元信息")
	}
	if meta.MetainfoSHA256 != receipt.MetaSHA256 || (!strings.EqualFold(meta.InfoHashV1, plan.InfoHash) && !strings.EqualFold(meta.InfoHashV2, plan.InfoHash)) {
		return a.failDownload(execution, "RECEIPT_MISMATCH", "种子内容与收据不一致")
	}
	creds, ok := a.qbittorrentSecret(plan.JobID)
	if !ok && strings.HasPrefix(job.BatchID, "pl-") && plan.PlaylistBatch && plan.SavePath == "" {
		// Automatic playlist jobs use the saved client with no per-task
		// override. The queued plan can continue after a core update.
		if effective, resolved := a.effectiveDownloadRequest(downloadRequest{}); resolved {
			_, saved, category, tags, valid := a.validDownloadSettings(effective)
			if valid && category == plan.Category && tags == plan.Tags {
				creds, ok = saved, true
			}
		}
	}
	if !ok {
		return a.failDownload(execution, "MISSING_CREDENTIALS", "没有可用的 qBittorrent 凭据，请重新提交下载请求")
	}
	// The credential lives in memory only for this one execution attempt
	// and is dropped on every exit below (success, failure or
	// cancellation), but only when no newer remember replaced it: a retry
	// that re-supplied credentials while this attempt was unwinding must
	// keep its own login. A retry re-supplies it through
	// POST /v1/jobs/{id}/download.
	defer a.forgetQBittorrent(plan.JobID, creds.Generation)
	client, err := qbittorrent.NewClient(qbittorrent.Config{BaseURL: creds.BaseURL, Username: creds.Username, Password: creds.Password})
	if err != nil {
		return a.failDownload(execution, "INVALID_QBITTORRENT", "qBittorrent 服务地址无效")
	}
	if err := client.Login(ctx); err != nil {
		class := "QBITTORENT_UNAVAILABLE"
		if errors.Is(err, qbittorrent.ErrAuthFailed) {
			class = "AUTH_FAILED"
		}
		return a.failDownload(execution, class, "qBittorrent 登录失败")
	}
	taskID := downloadRecordID(plan.JobID)
	sourceRoot := a.downloadSourceRoot(plan.SavePath)
	rec, err := qbittorrent.NewRecord(taskID, sourceRoot, plan.Category)
	if err != nil {
		return a.failDownload(execution, "INVALID_PLAN", "下载任务标识无效")
	}
	if plan.Tags != "" {
		rec.TaskTag = plan.Tags
	}
	rec.InfoHashV1 = meta.InfoHashV1
	rec.InfoHashV2 = meta.InfoHashV2
	if meta.InfoHashV1 != "" {
		rec.ClientID = meta.InfoHashV1
	} else {
		rec.ClientID = meta.InfoHashV2[:40]
	}
	rec.MetainfoSHA256 = meta.MetainfoSHA256
	rec.Files = meta.Files
	// The creation record for this task is the deterministic task id, the
	// save path, the tag and the category: a torrent the client already
	// holds is only resumed after every ownership field is re-verified
	// against the live row below, so a rebuilt record may honestly claim
	// the creation intent it re-verifies. The record itself is not
	// persisted: everything in it is rebuilt from the torrent bytes and
	// the plan on every attempt, and the start-attempt budget resets with
	// it (a retry gets a fresh three attempts).
	rec.CreationIntent = true
	seedDir := a.workPath("seeds", taskID)
	if existingRow, queryErr := client.Query(ctx, rec); queryErr == nil && existingRow != nil && sameDownloadPath(existingRow.SavePath, seedDir) {
		oldSourcePath := rec.SourcePath
		rec.SourcePath = seedDir
		if existingRow.DownloadPath != "" && pathWithinBase(existingRow.DownloadPath, oldSourcePath) {
			if setErr := client.SetDownloadPath(ctx, rec.ClientID, filepath.Join(seedDir, ".incomplete")); setErr == nil {
				_ = a.waitDownloadPath(ctx, client, &rec, seedDir)
			}
		}
	}
	defer a.clearAudioCacheDownload(taskID)
	evidence := qbittorrent.FreeEvidence{Confirmed: plan.FreeConfirmed, InfoHash: plan.InfoHash, Free: qbittorrent.FreePtr(true)}
	if err := execution.Checkpoint(ctx, "download_add", 0, "正在确认 qBittorrent 任务"); err != nil {
		return scheduler.Outcome{}, err
	}
	if outcome, done, err := a.ensureTorrent(ctx, execution, client, &rec, torrent, meta.TotalSize, evidence); err != nil {
		return scheduler.Outcome{}, err
	} else if done {
		return outcome, nil
	}
	if outcome, done, err := a.pollDownload(ctx, execution, client, &rec, evidence, plan.JobID); err != nil {
		return scheduler.Outcome{}, err
	} else if done {
		return outcome, nil
	}
	if err := execution.Checkpoint(ctx, "download_archive", 0, "正在归档做种文件"); err != nil {
		return scheduler.Outcome{}, err
	}
	archived, err := a.archiveDownload(ctx, client, &rec, meta, seedDir)
	if err != nil {
		if df, ok := err.(*downloadFailure); ok {
			return a.failDownload(execution, df.Class, df.Message)
		}
		return a.failDownload(execution, "ARCHIVE_FAILED", "归档失败")
	}
	// The seeding move can briefly duplicate bytes across volumes. Keep the reserved
	// quota until the archive is safely complete, then release it before ingest.
	a.clearAudioCacheDownload(taskID)
	if err := execution.Checkpoint(ctx, "download_ingest", 0, "正在入库音频文件"); err != nil {
		return scheduler.Outcome{}, err
	}
	receipts, err := a.ingestDownload(ctx, execution, plan, meta, seedDir)
	if len(receipts) > 0 {
		ingested = true
	}
	if err != nil {
		if errors.Is(err, scheduler.ErrCancelled) {
			return scheduler.Outcome{}, err
		}
		if df, ok := err.(*downloadFailure); ok {
			if df.Class == "ALREADY_IN_LIBRARY" {
				return a.finishSkipAcquire(held, *job, df.Message)
			}
			return a.failDownload(execution, df.Class, df.Message)
		}
		return a.failDownload(execution, "INGEST_FAILED", "入库失败")
	}
	return a.finishDownload(execution, held, plan, receipts, archived)
}

// downloadCancelRequested reports whether a cancel was requested for this
// execution's task or its job.
func (a *App) downloadCancelRequested(execution *scheduler.Execution) bool {
	token := execution.Token()
	task, err := a.tasks.Get(token.ID)
	if err != nil || task == nil {
		return false
	}
	if task.CancelRequested {
		return true
	}
	if task.WorkflowJobID == "" {
		return false
	}
	job, err := a.flows.Job(task.WorkflowJobID)
	return err == nil && job != nil && job.CancelRequested
}

// cancelDownload finishes a download task the operator cancelled: the task
// moves to cancelled and the job to the cancelled stage in one commit. A task
// that was already cancelled (for example when it had not started yet) is
// reported as cancelled instead of erroring.
func (a *App) cancelDownload(execution *scheduler.Execution) (scheduler.Outcome, error) {
	token := execution.Token()
	message := "已取消下载；尚未入库"
	if raw, found, err := a.tasks.Data(token.ID, "arguments", 0); err == nil && found && len(raw) > 0 {
		var plan downloadPlan
		if json.Unmarshal(raw, &plan) == nil && strings.TrimSpace(plan.InfoHash) != "" {
			if a.consumeTorrentDeletedByControl(plan.JobID) {
				message = "已取消下载；种子已从 qBittorrent 移除（文件保留），尚未入库"
			} else {
				creds, ok := a.qbittorrentSecret(plan.JobID)
				if !ok {
					if effective, resolved := a.effectiveDownloadRequest(downloadRequest{}); resolved {
						if _, saved, _, _, valid := a.validDownloadSettings(effective); valid {
							creds, ok = saved, true
						}
					}
				}
				if ok {
					if client, clientErr := qbittorrent.NewClient(qbittorrent.Config{BaseURL: creds.BaseURL, Username: creds.Username, Password: creds.Password}); clientErr == nil {
						cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						if loginErr := client.Login(cancelCtx); loginErr == nil {
							if delErr := client.Delete(cancelCtx, plan.InfoHash, false); delErr == nil {
								message = "已取消下载；种子已从 qBittorrent 移除（文件保留），尚未入库"
							} else {
								message = "已取消下载；任务已停止，但未能从 qBittorrent 移除种子（文件保留），尚未入库"
							}
						} else {
							message = "已取消下载；任务已停止，但未能登录 qBittorrent 移除种子（文件保留），尚未入库"
						}
						cancel()
					}
				} else {
					message = "已取消下载；任务已停止，但缺少 qBittorrent 登录凭据，未从客户端移除种子（文件保留），尚未入库"
				}
			}
		}
	}
	_, err := a.flows.Complete(intentID("download", token.ID, token.Fence), token, workflow.Complete{
		Edge: workflow.EdgeTerminal, NextStage: "cancelled", TaskState: "cancelled",
		Message: message, NowNS: a.now().UnixNano(),
	})
	if err != nil && !errors.Is(err, workflow.ErrStale) {
		return scheduler.Outcome{}, err
	}
	a.forgetTaskRoot(token.ID)
	return scheduler.Outcome{State: "cancelled", Message: message}, nil
}

// ensureTorrent makes sure the torrent exists in the client, stopped or
// already running. It adds it stopped when the client does not hold it, and
// resumes the existing one (after re-verifying ownership) when it does, so
// a retry never adds the same torrent twice. It returns done=true with a
// failDownload outcome when the step cannot proceed.
func (a *App) ensureTorrent(ctx context.Context, execution *scheduler.Execution, client *qbittorrent.Client, rec *qbittorrent.Record, torrent []byte, requiredBytes int64, evidence qbittorrent.FreeEvidence) (scheduler.Outcome, bool, error) {
	// Serialize the add/start decision with controlDownload's delete, which
	// takes the same per-job lock. A delete can therefore never miss a
	// torrent the executor is about to add, and the executor's cancelled
	// unwind must not delete a second time.
	unlock := a.lockKey("download-torrent-" + rec.TaskID)
	defer unlock()
	if a.downloadCancelRequested(execution) {
		return scheduler.Outcome{}, true, scheduler.ErrCancelled
	}
	row, err := client.Query(ctx, *rec)
	if err != nil {
		return a.failDownloadStep(execution, "QBITTORENT_UNAVAILABLE", "qBittorrent 查询失败")
	}
	remainingBytes := requiredBytes
	if row != nil {
		if row.Size > remainingBytes {
			remainingBytes = row.Size
		}
		if row.Progress >= 1 {
			remainingBytes = 0
		} else if row.Progress > 0 && remainingBytes > 0 {
			remainingBytes = int64(math.Ceil(float64(remainingBytes) * (1 - row.Progress)))
		}
	}
	if remainingBytes > 0 {
		if cacheErr := a.reserveAudioCacheDownload(rec.TaskID, filepath.Dir(rec.SourcePath), remainingBytes); cacheErr != nil {
			return a.failDownloadStep(execution, "CACHE_LIMIT", "SSD 缓存空间不足，未继续下载种子："+cacheErr.Error())
		}
	} else {
		a.clearAudioCacheDownload(rec.TaskID)
	}
	if row == nil {
		if _, err := client.AddStopped(ctx, rec, torrent, evidence); err != nil {
			if errors.Is(err, qbittorrent.ErrAlreadyExists) {
				// Another attempt added it between the Query and the Add:
				// fall through to the resume path below.
			} else if errors.Is(err, qbittorrent.ErrFreeEvidenceMismatch) {
				return a.failDownloadStep(execution, "FREE_EVIDENCE_MISMATCH", "免费证据与种子不一致，无法下载")
			} else if a.downloadCancelRequested(execution) {
				return scheduler.Outcome{}, true, scheduler.ErrCancelled
			} else {
				return a.failDownloadStep(execution, "ADD_FAILED", "qBittorrent 加种失败")
			}
		}
		// AddStopped already reconciled the add; re-read the live row so
		// the start decision below is made on fresh client state.
	}
	return a.startIfStopped(ctx, execution, client, rec, evidence)
}

// startIfStopped starts the torrent when the client holds it stopped, and
// leaves it alone when it is already downloading, waiting or finished. The
// ownership fields are re-verified against the live row before any start:
// a torrent the client already holds is only resumed after that check, and
// a row that never appeared after an add fails as ADD_UNKNOWN instead of
// being started blind.
func (a *App) startIfStopped(ctx context.Context, execution *scheduler.Execution, client *qbittorrent.Client, rec *qbittorrent.Record, evidence qbittorrent.FreeEvidence) (scheduler.Outcome, bool, error) {
	// qBittorrent acknowledges an add before the torrent shows up in its list.
	// Querying once turned a successful add into ADD_UNKNOWN; poll briefly so
	// a slow client is not reported as a failed one.
	var row *qbittorrent.TorrentRow
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		if a.downloadCancelRequested(execution) {
			return scheduler.Outcome{}, true, scheduler.ErrCancelled
		}
		row, err = client.Query(ctx, *rec)
		if err != nil {
			return a.failDownloadStep(execution, "QBITTORENT_UNAVAILABLE", "qBittorrent 查询失败")
		}
		if row != nil {
			break
		}
		if attempt < 7 && a.wait(ctx, 400*time.Millisecond) != nil {
			break
		}
	}
	if row == nil {
		if a.downloadCancelRequested(execution) {
			return scheduler.Outcome{}, true, scheduler.ErrCancelled
		}
		return a.failDownloadStep(execution, "ADD_UNKNOWN", "qBittorrent 加种未确认，请重试")
	}
	if a.downloadCancelRequested(execution) {
		return scheduler.Outcome{}, true, scheduler.ErrCancelled
	}
	if reason := client.CheckOwnership(row, *rec, false); reason != "" {
		return a.failDownloadStep(execution, "OWNERSHIP_FAILED", "qBittorrent 已有该种子，但归属校验未通过："+reason)
	}
	if qbittorrent.ClassifyState(row.State, row.Progress) == qbittorrent.OutcomeStopped {
		// StartDownload refuses a record that is not in the stopped state,
		// and the record is rebuilt on every attempt, so mark it stopped
		// from the live row before starting.
		rec.State = qbittorrent.StateStopped
		if err := client.StartDownload(ctx, rec, evidence); err != nil {
			if errors.Is(err, qbittorrent.ErrFreeEvidenceMismatch) {
				return a.failDownloadStep(execution, "FREE_EVIDENCE_MISMATCH", "免费证据与种子不一致，无法下载")
			}
			var ownErr *qbittorrent.OwnershipError
			if errors.As(err, &ownErr) {
				return a.failDownloadStep(execution, "OWNERSHIP_FAILED", "qBittorrent 归属校验未通过："+ownErr.Reason)
			}
			return a.failDownloadStep(execution, "START_FAILED", "qBittorrent 开始下载失败")
		}
	}
	return scheduler.Outcome{}, false, nil
}

// pollDownload polls the client until the torrent is complete (finished
// state, progress 1, every expected file at progress 1), reporting progress
// at each checkpoint. A stopped torrent fails with DOWNLOAD_STOPPED: the
// client stopped it (or the operator did), and a retry resumes it. A
// blocked torrent fails with DOWNLOAD_BLOCKED. A poll timeout fails with
// DOWNLOAD_TIMEOUT and leaves the torrent in the client as it is, for a
// retry to resume.
func (a *App) pollDownload(ctx context.Context, execution *scheduler.Execution, client *qbittorrent.Client, rec *qbittorrent.Record, evidence qbittorrent.FreeEvidence, jobID string) (scheduler.Outcome, bool, error) {
	deadline := time.Now().Add(downloadPollTimeout)
	observedRunning := false
	stalledSince := time.Time{}
	lastProgress := -1.0
	for {
		// A cancel is checked here as well as at the checkpoint: the control
		// that cancels the job also removes the torrent, so a poll that read
		// the row just before the removal can otherwise spend a whole
		// interval without noticing.
		if a.downloadCancelRequested(execution) {
			outcome, err := a.cancelDownload(execution)
			return outcome, true, err
		}
		if time.Now().After(deadline) {
			return a.failDownloadStep(execution, "DOWNLOAD_TIMEOUT", "下载轮询超时，种子仍在 qBittorrent 中，可重试续传")
		}
		rows, err := client.Info(ctx, rec.ClientID)
		if err != nil {
			return a.failDownloadStep(execution, "QBITTORENT_UNAVAILABLE", "qBittorrent 查询失败")
		}
		progress := 0.0
		if len(rows) == 1 {
			progress = rows[0].Progress * 100
			if rows[0].Size > 0 {
				remainingProgress := 1 - rows[0].Progress
				if remainingProgress < 0 {
					remainingProgress = 0
				}
				if remainingProgress > 1 {
					remainingProgress = 1
				}
				a.updateAudioCacheDownloadRemaining(rec.TaskID, int64(math.Ceil(float64(rows[0].Size)*remainingProgress)))
			}
		}
		if err := execution.Checkpoint(ctx, "download_poll", progress, "正在下载"); err != nil {
			return scheduler.Outcome{}, false, err
		}
		result, err := client.Poll(ctx, rec, nil)
		if err != nil {
			// The operator cancelled the job and the torrent was removed from
			// the client right after: that is a cancellation, not a failure.
			if job, jobErr := a.flows.Job(jobID); jobErr == nil && job != nil && job.CancelRequested {
				return scheduler.Outcome{}, false, scheduler.ErrCancelled
			}
			var ownErr *qbittorrent.OwnershipError
			if errors.As(err, &ownErr) {
				return a.failDownloadStep(execution, "OWNERSHIP_FAILED", "qBittorrent 归属校验未通过："+ownErr.Reason)
			}
			return a.failDownloadStep(execution, "QBITTORENT_UNAVAILABLE", "qBittorrent 查询失败")
		}
		switch result.Outcome {
		case qbittorrent.OutcomeComplete:
			return scheduler.Outcome{}, false, nil
		case qbittorrent.OutcomeStopped:
			if job, jobErr := a.flows.Job(jobID); jobErr == nil && job != nil && job.Paused {
				if err := a.wait(ctx, downloadPollInterval); err != nil {
					return scheduler.Outcome{}, false, err
				}
				continue
			}
			// A new torrent may first appear as checking/resuming and only
			// then reach the stopped state. Start it once at that point.
			if !observedRunning && rec.StartRequestedAt.IsZero() {
				rec.State = qbittorrent.StateStopped
				if err := client.StartDownload(ctx, rec, evidence); err != nil {
					return a.failDownloadStep(execution, "START_FAILED", "qBittorrent 启动未成功")
				}
			}
			if !observedRunning && !rec.StartRequestedAt.IsZero() && time.Since(rec.StartRequestedAt) < 20*time.Second {
				if err := a.wait(ctx, downloadPollInterval); err != nil {
					return scheduler.Outcome{}, false, err
				}
				continue
			}
			return a.failDownloadStep(execution, "DOWNLOAD_STOPPED", "qBittorrent 已停止该任务，请重试继续")
		case qbittorrent.OutcomeBlocked:
			return a.failDownloadStep(execution, "DOWNLOAD_BLOCKED", "qBittorrent 报告错误或文件缺失")
		default:
			if result.Outcome == qbittorrent.OutcomeDownloading {
				observedRunning = true
				if result.ClientState == "stalledDL" && progress < 100 {
					if progress <= 0 {
						if job, jobErr := a.flows.Job(jobID); jobErr == nil && job != nil && job.StageStartedNS > 0 && time.Since(time.Unix(0, job.StageStartedNS)) >= downloadStallTimeout {
							return a.fallbackStalledDownload(execution, jobID)
						}
					}
					if stalledSince.IsZero() || progress > lastProgress {
						stalledSince = time.Now()
					}
					if time.Since(stalledSince) >= downloadStallTimeout {
						return a.fallbackStalledDownload(execution, jobID)
					}
				} else {
					stalledSince = time.Time{}
				}
				lastProgress = progress
			}
			if err := a.wait(ctx, downloadPollInterval); err != nil {
				return scheduler.Outcome{}, false, err
			}
		}
	}
}

// fallbackStalledDownload releases a download slot after qBittorrent reports
// no progress. Playlist tasks queue the durable NetEase source plan on the same
// process job; other tasks fail explicitly so an unseeded torrent cannot block
// the lane for the full two-hour timeout.
func (a *App) fallbackStalledDownload(execution *scheduler.Execution, jobID string) (scheduler.Outcome, bool, error) {
	const message = "qBittorrent 长时间无进度"
	if outcome, done, err := a.fallbackDownloadToStreaming(execution, jobID, message); done || err != nil {
		return outcome, done, err
	}
	return a.failDownloadStep(execution, "DOWNLOAD_STALLED", message+"；计划没有启用可用的流媒体回退")
}

// finishDownload records the download: the download task completes with
// EdgeAdvance downloading -> validating (the validating stage task carries
// the publish payload), and the root job is recorded for publishing with
// the ingest receipts. If RecordRelease fails after the Complete, the
// executor does not fail the job: the download task is already completed
// and the validating task still carries the same receipts, so it
// completes the chain (see finishValidating), and the root can also be
// published again through POST /v1/audio/release.
func (a *App) finishDownload(execution *scheduler.Execution, held taskrepo.Token, plan downloadPlan, receipts []publishReceipt, archived []archiveFile) (scheduler.Outcome, error) {
	requestID, err := publishReceiptRequestID(plan.RootJobID, receipts, nil)
	if err != nil {
		return scheduler.Outcome{}, err
	}
	payload := publishPayload{
		RootID:    plan.RootJobID,
		RequestID: requestID,
		Receipts:  receipts,
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return scheduler.Outcome{}, err
	}
	archiveJSON, err := json.Marshal(archiveReceipt{TaskID: downloadRecordID(plan.JobID), InfoHash: plan.InfoHash, SeedDir: a.workPath("seeds", downloadRecordID(plan.JobID)), Files: archived})
	if err != nil {
		return scheduler.Outcome{}, err
	}
	if _, err := a.flows.Complete(intentID("download", held.ID, held.Fence), held, workflow.Complete{
		Edge: workflow.EdgeAdvance, NextStage: "validating", TaskState: "completed",
		Message:  "下载完成，已归档做种，音频已交给发布校验；尚未确认入库",
		Result:   payloadJSON,
		Evidence: []workflow.EvidenceInput{{ID: evidenceID(held.ID, held.Fence, "qbittorrent"), Kind: "catalog", Source: "qbittorrent", SubjectID: plan.RootJobID, Payload: archiveJSON}},
		NowNS:    a.now().UnixNano(),
	}); err != nil {
		return scheduler.Outcome{}, err
	}
	// The durable validating task owns the publish handoff. Recording it
	// here as well caused the same request ID to carry two timestamps.
	return scheduler.Outcome{State: "completed", Message: "下载完成，已归档做种，音频已交给发布校验；尚未确认入库"}, nil
}

// archiveReceipt is the durable record of a finished download's move into
// the seeding directory. It is stored as evidence on the download
// completion, so the move can be audited without re-reading the client.
type archiveReceipt struct {
	TaskID   string        `json:"task_id"`
	InfoHash string        `json:"infohash"`
	SeedDir  string        `json:"seed_dir"`
	Files    []archiveFile `json:"files"`
}

// archiveFile is one moved file with the hash it had before the move.
type archiveFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// archiveDownload moves a finished torrent into the seeding directory
// (<state>/seeds/<task id>, the Go form of Python's seed_root) through the
// client, following Python's archive_completed: complete files only,
// setLocation to the seed directory, setDownloadPath in sync, then byte
// verification and an empty old directory. The torrent keeps seeding from
// the new location. A re-run over an already-archived torrent verifies the
// files where they are instead of moving them again.
func (a *App) archiveDownload(ctx context.Context, client *qbittorrent.Client, rec *qbittorrent.Record, meta qbittorrent.Metainfo, seedDir string) ([]archiveFile, error) {
	oldDir := rec.SourcePath
	expected := make([]qbittorrent.MetainfoFile, 0, len(meta.Files))
	for _, f := range meta.Files {
		if !f.Padding {
			expected = append(expected, f)
		}
	}
	if len(expected) == 0 {
		return nil, downloadError("ARCHIVE_FAILED", "种子内没有可归档的文件")
	}
	// The seed directory itself must not be created here: the client moves
	// the torrent into it, and a pre-created target directory makes the
	// move fail on filesystems that refuse renaming onto an existing
	// directory. Only its parent is created, so the rename has somewhere
	// to land.
	if err := os.MkdirAll(filepath.Dir(seedDir), 0o700); err != nil {
		return nil, err
	}
	archived := make([]archiveFile, 0, len(expected))
	if oldDir != seedDir {
		for _, f := range expected {
			oldPath, err := archiveJoin(oldDir, f.Path)
			if err != nil {
				return nil, downloadError("ARCHIVE_FAILED", "种子文件路径越界："+f.Path)
			}
			info, err := os.Lstat(oldPath)
			if err != nil || !info.Mode().IsRegular() {
				return nil, downloadError("ARCHIVE_FAILED", "原始做种文件缺失："+f.Path)
			}
			digest, err := hashFile(oldPath)
			if err != nil {
				return nil, err
			}
			target, err := archiveJoin(seedDir, f.Path)
			if err != nil {
				return nil, downloadError("ARCHIVE_FAILED", "种子文件路径越界："+f.Path)
			}
			if _, err := os.Lstat(target); err == nil {
				return nil, downloadError("ARCHIVE_FAILED", "做种目标已存在，不能覆盖："+f.Path)
			}
			archived = append(archived, archiveFile{Path: f.Path, SHA256: digest, Size: info.Size()})
		}
		if err := client.SetLocation(ctx, rec.ClientID, seedDir); err != nil {
			return nil, downloadError("ARCHIVE_FAILED", "客户端未接受做种目录迁移")
		}
		if err := a.waitLocation(ctx, client, rec, seedDir); err != nil {
			return nil, err
		}
		if err := client.SetDownloadPath(ctx, rec.ClientID, filepath.Join(seedDir, ".incomplete")); err != nil {
			return nil, downloadError("ARCHIVE_FAILED", "客户端临时路径尚未同步")
		}
		if err := a.waitDownloadPath(ctx, client, rec, seedDir); err != nil {
			return nil, err
		}
		for _, f := range archived {
			target, err := archiveJoin(seedDir, f.Path)
			if err != nil {
				return nil, downloadError("ARCHIVE_FAILED", "种子文件路径越界："+f.Path)
			}
			digest, err := hashFile(target)
			if err != nil || digest != f.SHA256 {
				return nil, downloadError("ARCHIVE_FAILED", "迁移后原始文件字节校验未通过："+f.Path)
			}
			oldPath, err := archiveJoin(oldDir, f.Path)
			if err != nil {
				return nil, downloadError("ARCHIVE_FAILED", "种子文件路径越界："+f.Path)
			}
			if _, err := os.Lstat(oldPath); err == nil {
				return nil, downloadError("ARCHIVE_FAILED", "客户端迁移后旧目录仍有文件："+f.Path)
			}
		}
		if leftovers, err := remainingFiles(oldDir); err != nil {
			return nil, err
		} else if leftovers > 0 {
			return nil, downloadError("ARCHIVE_FAILED", "客户端迁移后旧目录仍有文件")
		}
	} else {
		for _, f := range expected {
			target, err := archiveJoin(seedDir, f.Path)
			if err != nil {
				return nil, downloadError("ARCHIVE_FAILED", "种子文件路径越界："+f.Path)
			}
			info, err := os.Lstat(target)
			if err != nil || !info.Mode().IsRegular() {
				return nil, downloadError("ARCHIVE_FAILED", "做种文件缺失："+f.Path)
			}
			digest, err := hashFile(target)
			if err != nil {
				return nil, err
			}
			archived = append(archived, archiveFile{Path: f.Path, SHA256: digest, Size: info.Size()})
		}
	}
	rec.SourcePath = seedDir
	return archived, nil
}

// archiveJoin joins a torrent-relative path (validated by ParseMetainfo:
// no "..", no absolute paths) under a directory and refuses anything that
// escapes it.
func archiveJoin(dir, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", downloadError("ARCHIVE_FAILED", "种子文件路径无效")
	}
	joined := filepath.Join(dir, filepath.FromSlash(rel))
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(joined)
	if err != nil {
		return "", err
	}
	if rel2, err := filepath.Rel(root, abs); err != nil || rel2 == ".." || strings.HasPrefix(rel2, ".."+string(filepath.Separator)) {
		return "", downloadError("ARCHIVE_FAILED", "种子文件路径越界")
	}
	return joined, nil
}

// remainingFiles counts the regular files left under a directory.
func remainingFiles(dir string) (int, error) {
	count := 0
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode().IsRegular() {
			count++
		}
		return nil
	})
	return count, err
}

// waitLocation waits until the client reports the torrent's save path as
// the seed directory (or the settle timeout runs out). A "moving" state
// keeps waiting; anything else that never settles fails honestly.
func (a *App) waitLocation(ctx context.Context, client *qbittorrent.Client, rec *qbittorrent.Record, seedDir string) error {
	deadline := time.Now().Add(downloadArchiveSettleTimeout)
	for {
		rows, err := client.Info(ctx, rec.ClientID)
		if err != nil {
			return downloadError("ARCHIVE_FAILED", "qBittorrent 查询失败")
		}
		if len(rows) == 1 && samePath(rows[0].SavePath, seedDir) {
			return nil
		}
		if time.Now().After(deadline) {
			return downloadError("ARCHIVE_FAILED", "客户端未确认迁移")
		}
		if err := a.wait(ctx, 500*time.Millisecond); err != nil {
			return err
		}
	}
}

// waitDownloadPath waits until the client reports the torrent's incomplete
// directory under the seed directory.
func (a *App) waitDownloadPath(ctx context.Context, client *qbittorrent.Client, rec *qbittorrent.Record, seedDir string) error {
	deadline := time.Now().Add(downloadArchiveSettleTimeout)
	for {
		rows, err := client.Info(ctx, rec.ClientID)
		if err != nil {
			return downloadError("ARCHIVE_FAILED", "qBittorrent 查询失败")
		}
		if len(rows) == 1 && rows[0].DownloadPath != "" && insideDir(seedDir, rows[0].DownloadPath) {
			return nil
		}
		if time.Now().After(deadline) {
			return downloadError("ARCHIVE_FAILED", "客户端临时路径尚未同步")
		}
		if err := a.wait(ctx, 500*time.Millisecond); err != nil {
			return err
		}
	}
}

// samePath compares two paths after cleaning them. The client reports the
// path it was given, so a lexical comparison is enough here; ownership
// checks elsewhere use the resolved comparison.
func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

// ingestDownload copies each .wav/.flac from the seed directory into
// incoming/ and releases it with audiorelease.Release, collecting one
// publish receipt per track. Non-audio files in the torrent (cue sheets,
// covers, logs) are skipped, not ingested. Track numbers follow the audio
// files in torrent order; titles come from the file stems; artist and
// album come from the confirmed search expectation, falling back to
// "Unknown Artist" and the torrent root name when the search carried none
// (the audio itself is verified either way; the fallback is a library
// convention, not a confirmed identity claim).
// Container conversion is never an upgrade. Check the actual downloaded
// FLAC, keep only selected recordings, and reject mixed or ambiguous matches.
func selectUpgradeTracks(plan downloadPlan, meta qbittorrent.Metainfo, seedDir string) (map[string]bool, error) {
	selected := map[string]bool{}
	hiResEnabled := plan.UpgradeHiRes == nil || *plan.UpgradeHiRes
	for _, old := range plan.UpgradeTracks {
		matched := ""
		oldLossy := isLossyUpgradeSource(old.Codec)
		oldRank := localWorkflowQualityRank(old)
		if !oldLossy {
			// 无损文件只有在开启「16-bit 追升 Hi-Res」且本身确为 16bit/<=44.1kHz
			// 的 CD 级 FLAC 时才允许升级，并且候选必须严格达到 Hi-Res 档位。
			if !hiResEnabled || !localTrackNeedsHiResUpgrade(old) {
				return nil, downloadError("QUALITY_NOT_PROVEN", "所选原文件并非已核实的有损音频，或已是 Hi-Res/未开启 16-bit 追升")
			}
		}
		for _, file := range meta.Files {
			if file.Padding || !strings.EqualFold(filepath.Ext(file.Path), ".flac") {
				continue
			}
			path, err := archiveJoin(seedDir, file.Path)
			if err != nil {
				continue
			}
			tags, err := readFLACTagsPrefix(path)
			if err != nil || tags.StreamInfo.SampleRate == 0 || tags.StreamInfo.TotalSamples == 0 ||
				normalizeKey(tags.Album) != normalizeKey(old.Album) || normalizeKey(tags.Title) != normalizeKey(old.Title) ||
				!playlistArtistsMatch(strings.Split(old.Artist, " / "), fileArtistValues(tags)) {
				continue
			}
			candidateRank := candidateQualityRank{Lossless: 1, BitDepth: int(tags.StreamInfo.BitsPerSample), SampleRate: int(tags.StreamInfo.SampleRate)}
			if candidateRank.BitDepth <= 0 {
				candidateRank.BitDepth = 16
			}
			if !oldLossy {
				if candidateRank.qualityTier() != qualityTierHiRes || compareCandidateSoundQuality(candidateRank, oldRank) <= 0 {
					continue
				}
			}
			seconds := float64(tags.StreamInfo.TotalSamples) / float64(tags.StreamInfo.SampleRate)
			if old.Duration > 0 && (seconds-old.Duration < -1.5 || seconds-old.Duration > 1.5) {
				continue
			}
			if matched != "" {
				return nil, downloadError("UPGRADE_IDENTITY_AMBIGUOUS", "下载中有多个同名候选，原文件保留")
			}
			matched = file.Path
		}
		if matched == "" {
			return nil, downloadError("UPGRADE_IDENTITY_UNPROVEN", "无损文件与所选曲目的发行、标签、音质或时长不符，原文件保留")
		}
		selected[matched] = true
	}
	return selected, nil
}

// ingestFileMatchesTrackOnly 防止单曲任务命中整张专辑 torrent 时把整包所有曲目
// 都当作目标歌曲入库。标题版本词与时长都必须与请求一致。
func ingestFileMatchesTrackOnly(plan downloadPlan, source, torrentPath string) bool {
	target := strings.TrimSpace(firstNonEmpty(plan.PlaylistTrack, plan.ExpectedTitle))
	if target == "" {
		return true
	}
	title := ""
	var artists []string
	duration := 0.0
	if strings.EqualFold(filepath.Ext(torrentPath), ".flac") {
		if tags, err := readFLACTagsPrefix(source); err == nil && tags != nil {
			title = strings.TrimSpace(tags.Title)
			artists = fileArtistValues(tags)
			if len(artists) == 0 && strings.TrimSpace(tags.Artist) != "" {
				artists = []string{tags.Artist}
			}
			if tags.StreamInfo.SampleRate > 0 && tags.StreamInfo.TotalSamples > 0 {
				duration = float64(tags.StreamInfo.TotalSamples) / float64(tags.StreamInfo.SampleRate)
			}
		}
	}
	if title == "" {
		_, _, title = trackPathOf(torrentPath)
	}
	if title == "" || !neteaseAlternateTitleMatches(target, title) {
		return false
	}
	if strings.TrimSpace(plan.ExpectedArtist) != "" && len(artists) > 0 &&
		!playlistArtistTagMatches(plan.ExpectedArtist, artists) {
		return false
	}
	if plan.ExpectedDuration > 0 && duration > 0 {
		delta := duration - float64(plan.ExpectedDuration)
		if delta < 0 {
			delta = -delta
		}
		if delta > 5.0 {
			return false
		}
	}
	return true
}

// rollbackOwnership records, per receipt, what this run itself wrote to disk.
// Release may adopt identical bytes that another root (or the user) already has
// at the same path, so a cancel must only ever delete a file this run created
// and nobody else references, and a lyrics sidecar only when this run wrote it.
type rollbackOwnership struct {
	createdAudio bool
	wroteLyrics  bool
}

// rollbackPublishReceipts 回滚本次下载入库已经发布的曲目记录与自建文件；当前
// 曲目在 Release 成功后立即纳入 receipts/owned，以便后续步骤失败时一并回滚。
func rollbackPublishReceipts(engine *dataengine.Engine, rootJobID string, receipts []publishReceipt, owned []rollbackOwnership) {
	for i, r := range receipts {
		pos, _ := strconv.Atoi(r.TrackID)
		created := i < len(owned) && owned[i].createdAudio
		wroteLyrics := i < len(owned) && owned[i].wroteLyrics
		if r.Path == "" {
			// PathFor 失败时记录里仍有路径；按 release 记录清理记录与本次创建的文件，避免孤儿文件。
			if path, removed, err := audiorelease.RollbackPublished(engine, r.RequestID, rootJobID, pos, created); err != nil {
				log.Printf("回滚发布记录失败 request=%s err=%v", r.RequestID, err)
			} else if removed && wroteLyrics && path != "" {
				_ = os.Remove(lyricsSidecarPath(path))
			}
			continue
		}
		if err := audiorelease.RemoveIndexed(engine, r.RequestID, rootJobID, pos); err != nil {
			// The record is still there: its file must stay with it.
			continue
		}
		if !created {
			continue
		}
		removed, err := audiorelease.RemoveRolledBackFile(engine, r.Path, r.SHA256)
		if err == nil && removed && wroteLyrics {
			_ = os.Remove(lyricsSidecarPath(r.Path))
		}
	}
}

func (a *App) ingestDownload(ctx context.Context, execution *scheduler.Execution, plan downloadPlan, meta qbittorrent.Metainfo, seedDir string) ([]publishReceipt, error) {
	incoming, library := a.workPath("incoming"), a.libraryDir()
	if err := os.MkdirAll(incoming, 0o700); err != nil || os.MkdirAll(library, 0o700) != nil {
		return nil, downloadError("INGEST_FAILED", "入库目录不可用")
	}
	planArtist := strings.TrimSpace(plan.ExpectedArtist)
	planAlbum := strings.TrimSpace(plan.ExpectedTitle)
	rawArtist := planArtist
	artist := primaryAlbumArtistValue(planArtist)
	if artist == "" {
		artist = "Unknown Artist"
	}
	album := planAlbum
	if album == "" {
		album = meta.Name
	}
	artist, album = publishComponent(artist), publishComponent(album)
	var existingTracks map[string][]string
	var trackNumbers map[string]int
	var indexedLibrary playlistLibraryIndex
	if plan.PlaylistBatch {
		existingTracks = a.verifiedPlaylistAlbumTracks(library, artist, album, plan.ExpectedTitle)
		trackNumbers = playlistTrackNumbers(meta, seedDir)
		var libErr error
		indexedLibrary, libErr = a.loadPlaylistLibrary()
		if libErr != nil {
			return nil, downloadError("LIBRARY_UNAVAILABLE", "无法读取本地曲库索引："+libErr.Error())
		}
	}
	jobDigest := sha256.Sum256([]byte(plan.JobID))
	short := hex.EncodeToString(jobDigest[:8])
	if len(plan.UpgradeTracks) > 0 && audiorelease.SystemDecoder() == nil {
		return nil, downloadError("QUALITY_NOT_PROVEN", "无法完整解码验证无损音频，原文件保留")
	}
	upgradeFiles, err := selectUpgradeTracks(plan, meta, seedDir)
	if err != nil {
		return nil, err
	}
	receipts := []publishReceipt{}
	rollbackOwned := []rollbackOwnership{}
	rollbackReceipts := func() {
		rollbackPublishReceipts(a.engine, plan.RootJobID, receipts, rollbackOwned)
		if len(receipts) > 0 {
			a.invalidatePlaylistLibraryCache()
		}
	}
	track, present := 0, 0
	for _, f := range meta.Files {
		if execution != nil && (ctx.Err() != nil || a.downloadCancelRequested(execution)) {
			rollbackReceipts()
			return nil, scheduler.ErrCancelled
		}
		if f.Padding {
			continue
		}
		ext := strings.ToLower(filepath.Ext(f.Path))
		if ext != ".wav" && ext != ".flac" {
			continue
		}
		if len(plan.UpgradeTracks) > 0 && !upgradeFiles[f.Path] {
			continue
		}
		if plan.TrackOnly {
			sourceForMatch, matchErr := archiveJoin(seedDir, f.Path)
			if matchErr != nil {
				rollbackReceipts()
				return nil, downloadError("INGEST_FAILED", "种子文件路径越界："+f.Path)
			}
			if !ingestFileMatchesTrackOnly(plan, sourceForMatch, f.Path) {
				continue
			}
		}
		track++
		position := track
		if trackNumbers != nil {
			position = trackNumbers[f.Path]
		}
		title := strings.TrimSuffix(filepath.Base(f.Path), filepath.Ext(f.Path))
		if title == "" {
			title = fmt.Sprintf("Track %d", track)
		}
		trackArtist, trackAlbum := rawArtist, album
		if strings.TrimSpace(trackArtist) == "" {
			trackArtist = artist
		}
		source, err := archiveJoin(seedDir, f.Path)
		if err != nil {
			rollbackReceipts()
			return nil, downloadError("INGEST_FAILED", "种子文件路径越界："+f.Path)
		}
		if plan.PlaylistBatch && ext == ".flac" {
			if tags, err := readFLACTagsPrefix(source); err == nil {
				exact := normalizeKey(tags.Album) == normalizeKey(planAlbum) && playlistSamePCM(source, existingTracks[normalizeKey(tags.Title)])
				if exact || indexedLibrary.hasSamePCMRecording(source, tags.Title) {
					present++
					continue
				}
			}
		}
		incomingName := fmt.Sprintf("dl-%s-%02d-%s", short, track, filepath.Base(f.Path))
		copiedName := incomingName
		convertedName := ""
		cleanupIncoming := func(names ...string) {
			for _, cached := range names {
				if cached != "" && filepath.Base(cached) == cached && (strings.HasPrefix(cached, "dl-") || strings.HasPrefix(cached, "scraped-dl-")) {
					_ = os.Remove(filepath.Join(incoming, cached))
				}
			}
		}
		if err := a.copyIncomingContext(ctx, source, filepath.Join(incoming, incomingName)); err != nil {
			rollbackReceipts()
			if df, ok := err.(*downloadFailure); ok {
				return nil, df
			}
			return nil, err
		}
		if ext == ".wav" {
			compared, convErr := a.compareIncomingIdentity(incoming, incomingName)
			if convErr != nil {
				cleanupIncoming(copiedName)
				rollbackReceipts()
				return nil, downloadError("INGEST_FAILED", "WAV 还没有无损转成 FLAC："+filepath.Base(f.Path))
			}
			convertedName = compared.PublishedName
			incomingName = compared.PublishedName
			ext = strings.ToLower(filepath.Ext(incomingName))
			if planArtist == "" && compared.After.Artist != "" && compared.After.FromFile {
				trackArtist = compared.After.Artist
			}
			if planAlbum == "" && compared.After.Album != "" && compared.After.FromFile {
				trackAlbum = compared.After.Album
			}
			if compared.After.Title != "" && compared.After.FromFile {
				title = compared.After.Title
			}
		}
		publishedAlbum := normalizePlaylistAlbumTitle(trackAlbum)
		publishedAlbumArtist := ""
		if isHotSlowCompilationAlbum(trackAlbum) {
			publishedAlbumArtist = hotSlowCompilationArtist
		}
		var scrape *playlistScrapeResult
		if plan.PlaylistBatch || strings.EqualFold(filepath.Ext(incomingName), ".flac") {
			var err error
			incomingName, title, scrape, err = a.scrapePlaylistIncoming(ctx, incoming, incomingName, trackArtist, publishedAlbumArtist, publishedAlbum, title, position)
			if err != nil {
				cleanupIncoming(copiedName, convertedName, incomingName)
				rollbackReceipts()
				return nil, downloadError("SCRAPE_FAILED", "刮削未写完："+filepath.Base(f.Path))
			}
		}
		result, err := audiorelease.Release(ctx, a.engine, audiorelease.Request{
			RequestID: audioRequestID(plan.RootJobID, position), RootID: plan.RootJobID,
			Artist: publishComponent(primaryAlbumArtistValue(trackArtist)), FolderArtist: func() string {
				if strings.TrimSpace(publishedAlbumArtist) == "" {
					return ""
				}
				return publishComponent(publishedAlbumArtist)
			}(), Album: publishComponent(publishedAlbum), Title: publishComponent(title), Track: position,
			SourceName: incomingName, Origin: "local_import",
			Incoming: incoming, Library: library, Decoder: audiorelease.SystemDecoder(), InternalDownload: true, TorrentManaged: true,
		})
		if err != nil {
			cleanupIncoming(copiedName, convertedName, incomingName)
			rollbackReceipts()
			class := "INGEST_FAILED"
			switch {
			case errors.Is(err, audiorelease.ErrMissing):
				class = "AUDIO_MISSING"
			case errors.Is(err, audiorelease.ErrRejected):
				class = "AUDIO_REJECTED"
			case errors.Is(err, audiorelease.ErrTool):
				class = "DECODER_MISSING"
			case errors.Is(err, audiorelease.ErrConflict):
				class = "LIBRARY_CONFLICT"
			}
			return nil, downloadError(class, "入库失败："+filepath.Base(f.Path))
		}
		a.invalidatePlaylistLibraryCache()
		// Release 成功后立即把当前曲目纳入回滚状态；后续任何一步失败时
		// rollbackReceipts 才会连同当前曲目一起删除记录与已创建文件。
		receipts = append(receipts, publishReceipt{
			TrackID: strconv.Itoa(position), RequestID: result.RequestID, SHA256: result.SHA256,
			Format: result.Format, Origin: result.Origin, SourceName: result.SourceName,
			DecodeState: result.DecodeState, Scrape: scrape,
		})
		rollbackOwned = append(rollbackOwned, rollbackOwnership{createdAudio: result.Created})
		currentIdx := len(receipts) - 1
		publishedPath, pathFound, pathErr := releasePathFor(a.engine, result.RequestID)
		if pathErr != nil || !pathFound {
			cleanupIncoming(copiedName, convertedName, incomingName)
			rollbackReceipts()
			return nil, downloadError("INGEST_FAILED", "已发布音频，但无法确认最终入库路径")
		}
		receipts[currentIdx].Path = publishedPath
		// 下载入库成功即把发布回执绑定到歌单原位置账本，发布校验完成时只回填
		// 这些真正入库的曲目。
		a.bindPlaylistPlacementReceipt(plan.RootJobID, playlistTrack{
			Artist: strings.TrimSpace(trackArtist), Title: title, Album: normalizePlaylistAlbumTitle(trackAlbum),
		}, result.RequestID)
		if scrape != nil && scrape.lyrics != "" && !hasLyricsSidecar(publishedPath) {
			if err := writeLyricsSidecar(publishedPath, scrape.lyrics); err != nil {
				cleanupIncoming(copiedName, convertedName, incomingName)
				rollbackReceipts()
				return nil, downloadError("SCRAPE_FAILED", "歌词侧车写入失败")
			}
			rollbackOwned[currentIdx].wroteLyrics = true
		}
		a.ensureCompilationCoverForPath(publishedPath)
		cleanupIncoming(copiedName, convertedName, incomingName)
	}
	if len(receipts) == 0 {
		if present > 0 {
			return nil, downloadError("ALREADY_IN_LIBRARY", "此发行的曲目已在库，保留原文件，未重复入库")
		}
		return nil, downloadError("NO_AUDIO", "种子内没有可入库的音频文件")
	}
	return receipts, nil
}

// Preserve the recorded positions only when every file has a distinct
// position. Multi-disc or incomplete credits keep the manifest sequence.
func playlistTrackNumbers(meta qbittorrent.Metainfo, seedDir string) map[string]int {
	numbers, used := map[string]int{}, map[int]bool{}
	for _, file := range meta.Files {
		if file.Padding {
			continue
		}
		switch strings.ToLower(filepath.Ext(file.Path)) {
		case ".wav":
			return nil
		case ".flac":
		default:
			continue
		}
		path, err := archiveJoin(seedDir, file.Path)
		if err != nil {
			return nil
		}
		tags, err := readFLACTagsPrefix(path)
		if err != nil || tags.TrackNumber < 1 || tags.TrackNumber > 999 || used[tags.TrackNumber] {
			return nil
		}
		numbers[file.Path] = tags.TrackNumber
		used[tags.TrackNumber] = true
	}
	return numbers
}

// Use an unchanged indexed local file with matching tags, even when its
// filename or track position differs from the acquired edition.
func (a *App) verifiedPlaylistAlbumTracks(library, artist, album, expectedAlbum string) map[string][]string {
	dir := filepath.Join(library, artist, album)
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	titles := map[string][]string{}
	for _, file := range files {
		if !file.Type().IsRegular() || !strings.EqualFold(filepath.Ext(file.Name()), ".flac") {
			continue
		}
		path := filepath.Join(dir, file.Name())
		if !audiorelease.PresenceUnchanged(a.engine, libraryFileID(path)) {
			continue
		}
		tags, err := readFLACTagsPrefix(path)
		// The file is already inside the exact library/<artist>/<expected album>
		// directory. Local tags often use a translated or romanised album name;
		// title, artist and duration are verified again against the platform
		// tracklist before this file suppresses a download.
		if err == nil && normalizeKey(tags.Title) != "" {
			key := normalizeKey(tags.Title)
			titles[key] = append(titles[key], path)
		}
	}
	return titles
}

// The FLAC STREAMINFO block contains the decoded-audio MD5, sample format
// and sample count. Only matching nonzero checksums can suppress a copy.
func playlistSamePCM(source string, matches []string) bool {
	if len(matches) == 0 {
		return false
	}
	read := func(path string) ([24]byte, bool) {
		var key [24]byte
		f, err := os.Open(path)
		if err != nil {
			return key, false
		}
		defer f.Close()
		var header [42]byte
		if _, err = io.ReadFull(f, header[:]); err != nil || string(header[:4]) != "fLaC" ||
			header[4]&0x7f != 0 || header[5] != 0 || header[6] != 0 || header[7] != 34 {
			return key, false
		}
		var zero [16]byte
		if bytes.Equal(header[26:42], zero[:]) {
			return key, false
		}
		copy(key[:], header[18:42])
		return key, true
	}
	want, ok := read(source)
	if !ok {
		return false
	}
	for _, candidate := range matches {
		if got, ok := read(candidate); ok && got == want {
			return true
		}
	}
	return false
}

// audioRequestID derives the deterministic release request id for one
// (root, track). It must stay identical to the derivation in releaseAudio
// (http.go): a manual POST /v1/audio/release for the same track replays
// the same record instead of ingesting twice.
func audioRequestID(root string, track int) string {
	sum := sha256.Sum256([]byte("album-audio/" + root + "/track/" + strconv.Itoa(track)))
	return "audio-" + hex.EncodeToString(sum[:16])
}

// truncateName caps a library name at the 80 characters Release accepts.
// Longer names are cut, not rejected: the audio is verified either way,
// and a failed ingest over a long title would block the whole download.
// publishComponent uses the same cross-platform path rules as library
// organization, and truncates only at a UTF-8 boundary.
func publishComponent(name string) string {
	return cleanFolderComponent(truncateName(name))
}

func truncateName(name string) string {
	for len(name) > 80 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}

// filesEqualStream compares two regular files chunk-by-chunk without loading
// either file completely into memory.
func filesEqualStream(leftPath, rightPath string) (bool, error) {
	leftInfo, err := os.Stat(leftPath)
	if err != nil {
		return false, err
	}
	rightInfo, err := os.Stat(rightPath)
	if err != nil {
		return false, err
	}
	if leftInfo.Size() != rightInfo.Size() {
		return false, nil
	}
	left, err := os.Open(leftPath)
	if err != nil {
		return false, err
	}
	defer left.Close()
	right, err := os.Open(rightPath)
	if err != nil {
		return false, err
	}
	defer right.Close()
	bufA := make([]byte, 64*1024)
	bufB := make([]byte, 64*1024)
	for {
		nA, errA := io.ReadFull(left, bufA)
		nB, errB := io.ReadFull(right, bufB)
		if nA != nB || !bytes.Equal(bufA[:nA], bufB[:nB]) {
			return false, nil
		}
		eofA := errA == io.EOF || errA == io.ErrUnexpectedEOF
		eofB := errB == io.EOF || errB == io.ErrUnexpectedEOF
		if eofA && eofB {
			return true, nil
		}
		if errA != nil && !eofA {
			return false, errA
		}
		if errB != nil && !eofB {
			return false, errB
		}
		if eofA != eofB {
			return false, nil
		}
	}
}

// copyIncoming copies a seed file into incoming/ (or reuses the copy when
// the same bytes are already there, so a re-run does not ingest twice). A
// different file under the same name is a conflict, never an overwrite.
func (a *App) copyIncoming(source, dest string) error {
	return a.copyIncomingContext(context.Background(), source, dest)
}

func (a *App) copyIncomingContext(ctx context.Context, source, dest string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || info.Size() > audiorelease.MaxStagedAudioBytes {
		return downloadError("AUDIO_REJECTED", "做种音频不是普通文件或超出入库大小限制")
	}
	if _, statErr := os.Stat(dest); statErr == nil {
		equal, cmpErr := filesEqualStream(source, dest)
		if cmpErr != nil {
			return cmpErr
		}
		if equal {
			return nil
		}
		return downloadError("INGEST_FAILED", "incoming 文件冲突："+filepath.Base(dest))
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	srcFile, err := os.Open(source)
	if err != nil {
		return downloadError("AUDIO_MISSING", "做种文件不可读")
	}
	defer srcFile.Close()
	release, err := a.reserveAudioCacheContext(ctx, filepath.Dir(dest), info.Size())
	if err != nil {
		return downloadError("CACHE_LIMIT", err.Error())
	}
	defer release()
	temp := dest + ".tmp"
	dstFile, err := os.OpenFile(temp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	written, copyErr := io.CopyBuffer(dstFile, io.LimitReader(srcFile, audiorelease.MaxStagedAudioBytes+1), make([]byte, 64*1024))
	closeErr := dstFile.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(temp)
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	}
	if written > audiorelease.MaxStagedAudioBytes {
		_ = os.Remove(temp)
		return downloadError("AUDIO_REJECTED", "做种音频不是普通文件或超出入库大小限制")
	}
	if err := renameFileWithRetry(temp, dest); err != nil {
		_ = os.Remove(temp)
		return err
	}
	return nil
}

// finishValidating runs the validating stage task the download executor
// queued when it advanced the job from downloading to validating. The task
// payload is the publish payload the download executor built from the
// ingested receipts (see finishDownload). This task is the second half of
// the download chain, and it is also the recovery path: if the download
// executor crashed after its Complete but before RecordRelease, this task
// still carries the receipts and completes the chain.
//
// It does NOT advance the process job to publishing. There is exactly one
// publish task for these receipts, the root job's, created by RecordRelease:
// evidence ids are global and the stored record embeds the owning job, so a
// second publish task verifying the same receipts would collide on the
// release record ("pub-<request id>") and on every per-track record
// ("publish-<track request id>") and fail with ErrStale. The process job's
// own work (download and ingest) is done here, so it completes terminally;
// the publish verification is tracked on the root job, which RecordRelease
// moved to publishing.
//
// The validating task is the sole owner of the publish intent.
func (a *App) finishValidating(execution *scheduler.Execution, held taskrepo.Token, job workflow.Job, payload []byte) (scheduler.Outcome, error) {
	var receipt publishPayload
	if err := json.Unmarshal(payload, &receipt); err != nil || receipt.RootID == "" || len(receipt.Receipts) == 0 {
		return a.finishAcquire(held, job, "candidate", "验证阶段缺少入库收据，尚未发布", "VALIDATION_INCOMPLETE", nil)
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return scheduler.Outcome{}, err
	}
	task, err := a.tasks.Get(held.ID)
	if err != nil || task == nil {
		return scheduler.Outcome{}, errors.New("validating task unavailable")
	}
	message := "音频已交给发布校验，根任务确认后才算入库"
	if _, err := a.flows.RecordRelease(workflow.RecordReleaseInput{
		JobID: receipt.RootID, RequestID: "record-" + receipt.RequestID,
		Evidence: workflow.EvidenceInput{ID: "pub-" + receipt.RequestID, Kind: "catalog", Source: "local-library", SubjectID: receipt.RootID, TracklistVerified: true, Payload: encoded},
		Payload:  encoded, NowNS: task.CreatedNS,
	}); err != nil {
		// The download and ingest are done either way; only the root
		// publish record failed (the root is paused or cancelled, or the
		// store refused it). Say so in the completion message instead of
		// failing a finished download: the operator can re-record the
		// release through POST /v1/audio/release.
		message = "音频已复制待发布，但根任务未能进入发布：" + err.Error()
	}
	if _, err := a.flows.Complete(intentID("validating", held.ID, held.Fence), held, workflow.Complete{
		Edge: workflow.EdgeTerminal, NextStage: "completed", TaskState: "completed",
		Message: message, Result: encoded, NowNS: a.now().UnixNano(),
	}); err != nil {
		return scheduler.Outcome{}, err
	}
	a.forget(job.RootID)
	return scheduler.Outcome{State: "completed", Message: message}, nil
}

// tryAutoDownload starts the qBittorrent download for a job whose torrent has
// just been saved. Full-playlist ingestion cannot stop at a button, and every
// failure here is recoverable: the job stays in 待核对 with the same manual
// action the page offers.
func (a *App) tryAutoDownload(jobID string) {
	job, err := a.flows.Job(jobID)
	if err != nil || job == nil {
		return
	}
	if job.Stage != "needs_review" || (job.ReviewKind != "candidate" && job.ReviewKind != "token") || job.TaskType != "album" {
		return
	}
	effective, resolved := a.effectiveDownloadRequest(downloadRequest{})
	if !resolved {
		return
	}
	origin, creds, category, tags, ok := a.validDownloadSettings(effective)
	if !ok {
		return
	}
	plan, err := a.buildDownloadPlan(*job, effective.SavePath, category, tags)
	if err != nil || plan.FreeMethod == "token-provisional" {
		return
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		return
	}
	gen, err := a.rememberQBittorrent(jobID, qbittorrentCredentials{BaseURL: origin, Username: creds.Username, Password: creds.Password})
	if err != nil {
		return
	}
	nowNS := a.now().UnixNano()
	if _, err := a.flows.StartDownload("download-"+jobID+"-"+strconv.FormatInt(nowNS, 10), jobID, workflow.DownloadInput{
		Plan: encoded, Site: plan.Site, ResourceID: plan.ResourceID, InfoHash: plan.InfoHash, FreeConfirmed: plan.FreeConfirmed,
	}, nowNS); err != nil {
		a.forgetQBittorrent(jobID, gen)
	}
}

func sameDownloadPath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	if realA, err := filepath.EvalSymlinks(absA); err == nil {
		absA = realA
	}
	if realB, err := filepath.EvalSymlinks(absB); err == nil {
		absB = realB
	}
	return filepath.Clean(absA) == filepath.Clean(absB)
}

func pathWithinBase(path, base string) bool {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(base) == "" {
		return false
	}
	absPath, errA := filepath.Abs(path)
	absBase, errB := filepath.Abs(base)
	if errA != nil || errB != nil {
		return false
	}
	if realPath, err := filepath.EvalSymlinks(absPath); err == nil {
		absPath = realPath
	}
	if realBase, err := filepath.EvalSymlinks(absBase); err == nil {
		absBase = realBase
	}
	cleanPath := filepath.Clean(absPath)
	cleanBase := filepath.Clean(absBase)
	return cleanPath == cleanBase || strings.HasPrefix(cleanPath, cleanBase+string(filepath.Separator))
}
