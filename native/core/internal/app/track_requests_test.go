package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/listening"
)

func openTrackCall(t *testing.T, application *App, method, path, bearer string, extraHeaders map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf *bytes.Buffer
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		buf = bytes.NewBuffer(raw)
	} else {
		buf = bytes.NewBuffer(nil)
	}
	req := httptest.NewRequest(method, path, buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	return rec
}

func issuePersonalToken(t *testing.T, application *App, userID, username string, scopes []string) string {
	t.Helper()
	tok, err := application.listeningService().Tokens.Issue(userID, username, username, true, listening.Profile{
		Scopes: scopes,
	})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestTrackRequestsScopeIsolationAndAuth(t *testing.T) {
	t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	application := newApp(t)

	// 无令牌或仅 BasicAuth 必须被拒绝（个人订阅接口不走管理 BasicAuth）。
	if rec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/me", "", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token should return 401, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := openGet(t, application, "/v1/open/track-requests/me", basicHeader("test-password-16b")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("basic auth must not unlock personal track-requests route, got %d %s", rec.Code, rec.Body.String())
	}

	// 只读统计令牌（默认 listening:read）访问 /v1/open/track-requests* 一律 403 FORBIDDEN_SCOPE。
	readOnlyTok := issuePersonalToken(t, application, "u_read", "reader", nil)
	if rec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/me", readOnlyTok, nil, nil); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "FORBIDDEN_SCOPE") {
		t.Fatalf("listening:read token must be rejected on /me: %d %s", rec.Code, rec.Body.String())
	}
	payload := map[string]any{
		"origin": "now_playing",
		"items":  []map[string]any{{"client_item_id": "1", "title": "海阔天空", "artist": "Beyond"}},
	}
	if rec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", readOnlyTok, nil, payload); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "FORBIDDEN_SCOPE") {
		t.Fatalf("listening:read token must be rejected on POST: %d %s", rec.Code, rec.Body.String())
	}

	// 仅 track_requests:read 令牌允许 GET /me，但禁止 POST 写入。
	trReadTok := issuePersonalToken(t, application, "u_tr_read", "tr_reader", []string{listening.ScopeTrackRequestsRead})
	if rec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/me", trReadTok, nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("track_requests:read should succeed on /me: %d %s", rec.Code, rec.Body.String())
	}
	if rec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", trReadTok, nil, payload); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "FORBIDDEN_SCOPE") {
		t.Fatalf("track_requests:read must be rejected on POST: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTrackRequestsLifecycleIdempotencyOwnershipPagingAndRetry(t *testing.T) {
	t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	application := newApp(t)
	// Keep the background runner out of the supersede race: a concurrent
	// search completion can bump the job revision between cancel attempts.
	if err := application.runner.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	var nowNano atomic.Int64
	nowNano.Store(time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC).UnixNano())
	application.setNow(func() time.Time { return time.Unix(0, nowNano.Load()).UTC() })

	// 预先导入一首录音室版音轨到本地曲库，验证 already_in_library 与 Live 版本隔离。
	incoming := filepath.Join(application.Dir, "incoming")
	writeToneWAV(t, filepath.Join(incoming, "inlib.wav"), 440)
	imp := postRaw(t, application, "/v1/open/library/import", map[string]any{
		"source": "incoming/inlib.wav", "artist": "Beyond", "album": "乐与怒", "title": "海阔天空", "track": 1,
	})
	if imp.Code != http.StatusOK {
		t.Fatalf("import fixture failed: %d %s", imp.Code, imp.Body.String())
	}

	userATok := issuePersonalToken(t, application, "u_alice", "alice", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})
	userBTok := issuePersonalToken(t, application, "u_bob", "bob", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})
	writeOnlyTok := issuePersonalToken(t, application, "u_writeonly", "wo", []string{listening.ScopeTrackRequestsWrite})

	// 1. GET /v1/open/track-requests/me
	meRec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/me", userATok, nil, nil)
	if meRec.Code != http.StatusOK {
		t.Fatalf("me failed: %d %s", meRec.Code, meRec.Body.String())
	}
	meBody := decodeBody(t, meRec)
	if meBody["user_id"] != "u_alice" || meBody["max_batch_size"].(float64) != 50 || meBody["poll_interval_seconds"].(float64) != 5 || meBody["retention_days"].(float64) != 30 {
		t.Fatalf("unexpected /me body: %+v", meBody)
	}

	// 2. 批量提交：包含库内已存在、新受理（Live 版防串版）、平台归一化、部分无效项不阻塞整批。
	createReq := map[string]any{
		"origin": "playlist_import",
		"items": []map[string]any{
			{
				"client_item_id": "row-inlib",
				"title":          "海阔天空",
				"artist":         "Beyond",
				"album":          "乐与怒",
				"source":         map[string]any{"platform": "wy", "id": "1357374736"},
			},
			{
				"client_item_id": "row-live",
				"title":          "海阔天空 (Live)",
				"artist":         "Beyond",
				"album":          "Beyond Live 1991",
				"duration_ms":    265000,
				"source":         map[string]any{"platform": "tx", "id": "001abc"},
				"exact_version":  true,
			},
			{
				"client_item_id": "row-artists-array",
				"title":          "晴天",
				"artists":        []string{"周杰伦"},
				"source":         map[string]any{"platform": "kg", "id": "hash999"},
			},
			{
				"client_item_id": "row-invalid-missing-title",
				"title":          "",
				"artist":         "Someone",
			},
			{
				"client_item_id": "row-invalid-platform",
				"title":          "Bad Platform Song",
				"artist":         "Someone",
				"source":         map[string]any{"platform": "unknown_plat", "id": "1"},
			},
		},
	}
	createRec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", userATok, map[string]string{
		"Idempotency-Key": "batch-idem-001",
	}, createReq)
	if createRec.Code != http.StatusAccepted {
		t.Fatalf("create failed: %d %s", createRec.Code, createRec.Body.String())
	}
	created := decodeBody(t, createRec)
	batchID, _ := created["batch_id"].(string)
	receiptToken, _ := created["receipt_token"].(string)
	if batchID == "" || !strings.HasPrefix(receiptToken, trackRequestReceiptPrefix) {
		t.Fatalf("missing batch_id or receipt_token: %+v", created)
	}
	if created["idempotent_replay"] != false {
		t.Fatalf("first call must not be replay: %+v", created)
	}
	summary := created["summary"].(map[string]any)
	if summary["total"].(float64) != 5 || summary["already_in_library"].(float64) != 1 || summary["accepted"].(float64) != 2 || summary["rejected"].(float64) != 2 || summary["in_progress"].(float64) != 0 {
		t.Fatalf("unexpected summary counts: %+v", summary)
	}
	items := created["items"].([]any)
	liveItem := items[1].(map[string]any)
	liveReqID := liveItem["request_id"].(string)
	liveJobID := liveItem["job_id"].(string)
	if liveItem["status"] != "queued" || liveItem["reused"] != false || liveJobID == "" {
		t.Fatalf("live track should be queued without colliding with studio track: %+v", liveItem)
	}

	// 3. 相同用户 + 相同幂等键重试 → 200 OK + idempotent_replay: true，返回原 batch_id，不重复入队。
	replayRec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", userATok, map[string]string{
		"Idempotency-Key": "batch-idem-001",
	}, createReq)
	if replayRec.Code != http.StatusOK {
		t.Fatalf("idempotent replay expected 200, got %d %s", replayRec.Code, replayRec.Body.String())
	}
	replayed := decodeBody(t, replayRec)
	if replayed["batch_id"] != batchID || replayed["idempotent_replay"] != true {
		t.Fatalf("unexpected replay payload: %+v", replayed)
	}

	// 4. 在途去重：不同幂等键再次提交相同指纹曲目 → reused: true 且 summary.in_progress == 1。
	dupInFlightRec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", userATok, map[string]string{
		"Idempotency-Key": "batch-idem-002",
	}, map[string]any{
		"origin": "now_playing",
		"items": []map[string]any{{
			"client_item_id": "row-dup-live",
			"title":          "海阔天空 (Live)",
			"artist":         "Beyond",
			"album":          "Beyond Live 1991",
			"duration_ms":    265000,
			"source":         map[string]any{"platform": "tx", "id": "001abc"},
			"exact_version":  true,
		}},
	})
	if dupInFlightRec.Code != http.StatusAccepted {
		t.Fatalf("in-flight dedupe create failed: %d %s", dupInFlightRec.Code, dupInFlightRec.Body.String())
	}
	dupBody := decodeBody(t, dupInFlightRec)
	dupSummary := dupBody["summary"].(map[string]any)
	dupItem := dupBody["items"].([]any)[0].(map[string]any)
	if dupSummary["in_progress"].(float64) != 1 || dupItem["reused"] != true || dupItem["job_id"] != liveJobID {
		t.Fatalf("expected reused in-flight job %s, got summary=%+v item=%+v", liveJobID, dupSummary, dupItem)
	}

	// 5. 单曲查询 + 平台归一化验证 + 跨用户 403 FORBIDDEN_OWNER 隔离 + 404 NOT_FOUND。
	getRec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/"+liveReqID, userATok, nil, nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("get track request failed: %d %s", getRec.Code, getRec.Body.String())
	}
	getBody := decodeBody(t, getRec)
	srcMap := getBody["source"].(map[string]any)
	if srcMap["platform"] != "qqmusic" || srcMap["id"] != "001abc" {
		t.Fatalf("platform should normalize tx->qqmusic, got %+v", srcMap)
	}
	if otherRec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/"+liveReqID, userBTok, nil, nil); otherRec.Code != http.StatusForbidden || !strings.Contains(otherRec.Body.String(), "FORBIDDEN_OWNER") {
		t.Fatalf("other user must get 403 FORBIDDEN_OWNER, got %d %s", otherRec.Code, otherRec.Body.String())
	}
	if nfRec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/trq_nonexistent", userATok, nil, nil); nfRec.Code != http.StatusNotFound || !strings.Contains(nfRec.Body.String(), "NOT_FOUND") {
		t.Fatalf("missing request must get 404 NOT_FOUND, got %d %s", nfRec.Code, nfRec.Body.String())
	}

	// 6. 批次分页查询（limit=2, offset=0 -> next_offset=2 -> offset=2 -> offset=4）+ 跨用户 403。
	page1Rec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-request-batches/"+batchID+"?limit=2&offset=0", userATok, nil, nil)
	if page1Rec.Code != http.StatusOK {
		t.Fatalf("batch page1 failed: %d %s", page1Rec.Code, page1Rec.Body.String())
	}
	page1 := decodeBody(t, page1Rec)
	if len(page1["items"].([]any)) != 2 || page1["has_more"] != true || page1["next_offset"].(float64) != 2 {
		t.Fatalf("unexpected page1 pagination: %+v", page1)
	}
	page2Rec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-request-batches/"+batchID+"?limit=2&offset=4", userATok, nil, nil)
	if page2Rec.Code != http.StatusOK {
		t.Fatalf("batch page2 failed: %d %s", page2Rec.Code, page2Rec.Body.String())
	}
	page2 := decodeBody(t, page2Rec)
	if len(page2["items"].([]any)) != 1 || page2["has_more"] != false || page2["next_offset"] != nil {
		t.Fatalf("unexpected last page pagination: %+v", page2)
	}
	if otherBatch := openTrackCall(t, application, http.MethodGet, "/v1/open/track-request-batches/"+batchID, userBTok, nil, nil); otherBatch.Code != http.StatusForbidden || !strings.Contains(otherBatch.Body.String(), "FORBIDDEN_OWNER") {
		t.Fatalf("other user batch query must get 403 FORBIDDEN_OWNER, got %d %s", otherBatch.Code, otherBatch.Body.String())
	}

	// 7. 仅含 track_requests:write 的令牌：无 receipt_token 被 403 拒绝，带正确 receipt_token 可查本人。
	woCreate := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", writeOnlyTok, nil, map[string]any{
		"origin": "now_playing",
		"items":  []map[string]any{{"client_item_id": "wo-1", "title": "夜曲", "artist": "周杰伦"}},
	})
	if woCreate.Code != http.StatusAccepted {
		t.Fatalf("write-only create failed: %d %s", woCreate.Code, woCreate.Body.String())
	}
	woCreated := decodeBody(t, woCreate)
	woReqID := woCreated["items"].([]any)[0].(map[string]any)["request_id"].(string)
	woReceipt := woCreated["receipt_token"].(string)
	if rec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/"+woReqID, writeOnlyTok, nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("write-only token without receipt_token must be forbidden: %d %s", rec.Code, rec.Body.String())
	}
	if rec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/"+woReqID, writeOnlyTok, map[string]string{"X-Receipt-Token": woReceipt}, nil); rec.Code != http.StatusOK {
		t.Fatalf("write-only token with valid receipt_token must succeed: %d %s", rec.Code, rec.Body.String())
	}

	// 8. 失败单项重试：先对非 failed 状态尝试重试应返回 409 RETRY_NOT_ALLOWED；
	// 取消底层任务家族使其进入 cancelled -> failed (retryable=true) 后重试，应返回 202 与新 job_id。
	if rec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests/"+liveReqID+"/retry", userATok, nil, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "RETRY_NOT_ALLOWED") {
		t.Fatalf("retry on non-failed item must return 409 RETRY_NOT_ALLOWED, got %d %s", rec.Code, rec.Body.String())
	}
	if err := application.supersedePlaylistFamily(liveJobID); err != nil {
		t.Fatalf("cancel job family failed: %v", err)
	}
	// 直接把测试记录标记为 failed 且解绑在途 job，避免慢速 Windows CI 上后台 worker 仍在收尾或轮询耗尽限流配额。
	application.trackReqMu.Lock()
	st := application.trackReqStore
	application.trackReqMu.Unlock()
	if st != nil {
		st.mu.Lock()
		if doc, err := st.loadLocked(); err == nil {
			if rec := doc.Requests[liveReqID]; rec != nil {
				rec.JobID = ""
				rec.Status = trackStatusFailed
				rec.Retryable = true
				rec.ErrorCode = "JOB_FAILED"
				_ = st.saveLocked(doc)
			}
		}
		st.mu.Unlock()
	}
	// 跨用户重试必须返回 403 FORBIDDEN_OWNER。
	if rec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests/"+liveReqID+"/retry", userBTok, nil, nil); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "FORBIDDEN_OWNER") {
		t.Fatalf("other user retry must return 403 FORBIDDEN_OWNER, got %d %s", rec.Code, rec.Body.String())
	}
	retryRec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests/"+liveReqID+"/retry", userATok, nil, nil)
	if retryRec.Code != http.StatusAccepted {
		t.Fatalf("retry failed item expected 202, got %d %s", retryRec.Code, retryRec.Body.String())
	}
	retryBody := decodeBody(t, retryRec)
	newJobID, _ := retryBody["job_id"].(string)
	if newJobID == "" || newJobID == liveJobID || retryBody["status"] != "queued" {
		t.Fatalf("unexpected retry response: %+v", retryBody)
	}

	// 9. 持久化重启不丢失：清空内存缓存后仍可从磁盘读取。
	application.trackReqMu.Lock()
	application.trackReqStore = nil
	application.trackReqMu.Unlock()
	afterRestart := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/"+liveReqID, userATok, nil, nil)
	if afterRestart.Code != http.StatusOK || decodeBody(t, afterRestart)["job_id"] != newJobID {
		t.Fatalf("persisted record lost after restart: %d %s", afterRestart.Code, afterRestart.Body.String())
	}

	// 10. 超过 30 天保留期查询返回 410 EXPIRED。
	nowNano.Add(int64(31 * 24 * time.Hour))
	if expRec := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/"+liveReqID, userATok, nil, nil); expRec.Code != http.StatusGone || !strings.Contains(expRec.Body.String(), "EXPIRED") {
		t.Fatalf("expired request must return 410 EXPIRED, got %d %s", expRec.Code, expRec.Body.String())
	}
	if expBatch := openTrackCall(t, application, http.MethodGet, "/v1/open/track-request-batches/"+batchID, userATok, nil, nil); expBatch.Code != http.StatusGone || !strings.Contains(expBatch.Body.String(), "EXPIRED") {
		t.Fatalf("expired batch must return 410 EXPIRED, got %d %s", expBatch.Code, expBatch.Body.String())
	}
}

func TestTrackRequestsBatchLimitAndRateLimit(t *testing.T) {
	t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	application := newApp(t)
	tok := issuePersonalToken(t, application, "u_limit", "limiter", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})

	// 超过 50 项返回 400 BATCH_TOO_LARGE。
	tooMany := make([]map[string]any, 51)
	for i := range tooMany {
		tooMany[i] = map[string]any{"client_item_id": fmt.Sprintf("r-%d", i), "title": fmt.Sprintf("Song %d", i), "artist": "Artist"}
	}
	if rec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", tok, nil, map[string]any{"origin": "playlist_import", "items": tooMany}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "BATCH_TOO_LARGE") {
		t.Fatalf("expected 400 BATCH_TOO_LARGE, got %d %s", rec.Code, rec.Body.String())
	}

	// 每用户限流：连续调用达到阈值后返回 429 RATE_LIMITED + Retry-After。
	for i := 0; i < listening.RateLimitRequests; i++ {
		_ = openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/me", tok, nil, nil)
	}
	limited := openTrackCall(t, application, http.MethodGet, "/v1/open/track-requests/me", tok, nil, nil)
	if limited.Code != http.StatusTooManyRequests || !strings.Contains(limited.Body.String(), "RATE_LIMITED") || limited.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 RATE_LIMITED with Retry-After, got %d headers=%v body=%s", limited.Code, limited.Header(), limited.Body.String())
	}
}

func TestTrackRequestsRespectsStreamingEnabledSetting(t *testing.T) {
	t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	application := newApp(t)
	tok := issuePersonalToken(t, application, "u_stream", "streamer", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})

	settings, err := application.loadDownloadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.StreamingEnabled = false
	if _, err := application.saveDownloadSettings(settings); err != nil {
		t.Fatal(err)
	}

	rec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", tok, nil, map[string]any{
		"origin": "now_playing",
		"items":  []map[string]any{{"client_item_id": "s1", "title": "光辉岁月", "artist": "Beyond"}},
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create failed: %d %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	jobID := body["items"].([]any)[0].(map[string]any)["job_id"].(string)
	raw, found, err := application.tasks.Data(jobID, "arguments", 0)
	if err != nil || !found {
		t.Fatalf("job %s arguments missing: found=%v err=%v", jobID, found, err)
	}
	var plan SearchPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatalf("unmarshal SearchPlan: %v", err)
	}
	if plan.StreamingEnabled {
		t.Fatalf("expected SearchPlan.StreamingEnabled=false when global setting is disabled, got true")
	}

	settings.StreamingEnabled = true
	if _, err := application.saveDownloadSettings(settings); err != nil {
		t.Fatal(err)
	}
	rec2 := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", tok, nil, map[string]any{
		"origin": "now_playing",
		"items":  []map[string]any{{"client_item_id": "s2", "title": "喜欢你", "artist": "Beyond"}},
	})
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("create2 failed: %d %s", rec2.Code, rec2.Body.String())
	}
	jobID2 := decodeBody(t, rec2)["items"].([]any)[0].(map[string]any)["job_id"].(string)
	raw2, found2, err := application.tasks.Data(jobID2, "arguments", 0)
	if err != nil || !found2 {
		t.Fatalf("job %s arguments missing: found=%v err=%v", jobID2, found2, err)
	}
	var plan2 SearchPlan
	if err := json.Unmarshal(raw2, &plan2); err != nil {
		t.Fatalf("unmarshal SearchPlan2: %v", err)
	}
	if !plan2.StreamingEnabled {
		t.Fatalf("expected SearchPlan.StreamingEnabled=true when global setting is enabled, got false")
	}
}

func TestTrackRequestsNumberedArchiveDedupeAndExactVersion(t *testing.T) {
	t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	application := newApp(t)
	tok := issuePersonalToken(t, application, "u_num", "numuser", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})

	// 导入带曲目编号的 Live 版曲目（会落盘为 "01 - 海阔天空 (Live).wav" 或 "01 海阔天空 (Live).wav"）。
	incoming := filepath.Join(application.Dir, "incoming")
	writeToneWAV(t, filepath.Join(incoming, "live_numbered.wav"), 520)
	imp := postRaw(t, application, "/v1/open/library/import", map[string]any{
		"source": "incoming/live_numbered.wav",
		"artist": "Beyond",
		"album":  "Beyond Live 1991",
		"title":  "海阔天空 (Live)",
		"track":  1,
	})
	if imp.Code != http.StatusOK {
		t.Fatalf("import live fixture failed: %d %s", imp.Code, imp.Body.String())
	}

	// 以 exact_version=true 请求同首 Live 版，必须命中 already_in_library，不得漏判重复入队。
	rec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", tok, nil, map[string]any{
		"origin": "now_playing",
		"items": []map[string]any{
			{
				"client_item_id": "live-exact",
				"title":          "海阔天空 (Live)",
				"artist":         "Beyond",
				"album":          "Beyond Live 1991",
				"exact_version":  true,
			},
			{
				"client_item_id": "studio-diff",
				"title":          "海阔天空",
				"artist":         "Beyond",
				"album":          "乐与怒",
				"exact_version":  true,
			},
		},
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create failed: %d %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	summary := body["summary"].(map[string]any)
	items := body["items"].([]any)
	if summary["already_in_library"].(float64) != 1 || summary["accepted"].(float64) != 1 {
		t.Fatalf("expected 1 already_in_library and 1 accepted, got summary=%+v items=%+v", summary, items)
	}
	if items[0].(map[string]any)["status"] != trackStatusAlreadyInLibrary {
		t.Fatalf("numbered live archive track should be already_in_library, got %+v", items[0])
	}
	if items[1].(map[string]any)["status"] != trackStatusQueued {
		t.Fatalf("studio track should still be queued, got %+v", items[1])
	}
}

func TestTrackRequestsTerminalWritebackAndIdempotentFailedSummary(t *testing.T) {
	t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	application := newApp(t)
	if err := application.runner.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	tok := issuePersonalToken(t, application, "u_wb", "wbuser", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})

	// 1. 先创建一条在途请求并取消其底层工作流任务，使其进入终态 failed。
	firstRec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", tok, nil, map[string]any{
		"origin": "now_playing",
		"items":  []map[string]any{{"client_item_id": "wb-1", "title": "灰色轨迹", "artist": "Beyond"}},
	})
	if firstRec.Code != http.StatusAccepted {
		t.Fatalf("first create failed: %d %s", firstRec.Code, firstRec.Body.String())
	}
	firstItem := decodeBody(t, firstRec)["items"].([]any)[0].(map[string]any)
	firstReqID := firstItem["request_id"].(string)
	firstJobID := firstItem["job_id"].(string)
	// 循环等待并取消底层工作流家族，直到 resolveLiveTrackStatus 确认进入 failed 终态（消除并发 worker 竞态）。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_ = application.supersedePlaylistFamily(firstJobID)
		st, _, _, _, _ := application.resolveLiveTrackStatus(&trackRequestRecord{
			RequestID: firstReqID,
			JobID:     firstJobID,
			Status:    trackStatusQueued,
		})
		if st == trackStatusFailed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 2. 再次提交另一条请求，触发构建 inFlightByFP，验证旧记录终态被回写并落盘持久化。
	secondRec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", tok, nil, map[string]any{
		"origin": "now_playing",
		"items":  []map[string]any{{"client_item_id": "wb-2", "title": "真的爱你", "artist": "Beyond"}},
	})
	if secondRec.Code != http.StatusAccepted {
		t.Fatalf("second create failed: %d %s", secondRec.Code, secondRec.Body.String())
	}
	store := application.trackRequestsStore()
	store.mu.Lock()
	doc, err := store.loadLocked()
	store.mu.Unlock()
	if err != nil {
		t.Fatalf("load store failed: %v", err)
	}
	persisted := doc.Requests[firstReqID]
	if persisted == nil || persisted.Status != trackStatusFailed {
		t.Fatalf("expected terminal status failed written back to disk, got %+v", persisted)
	}

	// 3. 幂等重放 ENQUEUE_FAILED：汇总口径必须与首次一致（计入 rejected，不得误计入 accepted）。
	idemKey := "idem-enqueue-failed-001"
	batchID := "trb_failed_replay"
	reqFailedID := "trq_failed_replay_1"
	now := time.Now().UTC()
	store.mu.Lock()
	doc, err = store.loadLocked()
	if err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	doc.Requests[reqFailedID] = &trackRequestRecord{
		RequestID:    reqFailedID,
		BatchID:      batchID,
		UserID:       "u_wb",
		ClientItemID: "enq-fail-1",
		Origin:       "now_playing",
		Title:        "入队失败曲目",
		Artist:       "测试歌手",
		Status:       trackStatusFailed,
		ErrorCode:    "ENQUEUE_FAILED",
		Message:      "提交入库队列失败，请稍后重试",
		Retryable:    true,
		CreatedAt:    now,
		UpdatedAt:    now,
		ExpiresAt:    now.Add(24 * time.Hour),
	}
	doc.Batches[batchID] = &trackRequestBatch{
		BatchID:        batchID,
		UserID:         "u_wb",
		Origin:         "now_playing",
		IdempotencyKey: idemKey,
		RequestIDs:     []string{reqFailedID},
		CreatedAt:      now,
		UpdatedAt:      now,
		ExpiresAt:      now.Add(24 * time.Hour),
	}
	doc.Idempotency["u_wb\x00"+idemKey] = batchID
	if err := store.saveLocked(doc); err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	store.mu.Unlock()

	replayRec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", tok, map[string]string{
		"Idempotency-Key": idemKey,
	}, map[string]any{
		"origin": "now_playing",
		"items":  []map[string]any{{"client_item_id": "enq-fail-1", "title": "入队失败曲目", "artist": "测试歌手"}},
	})
	if replayRec.Code != http.StatusOK {
		t.Fatalf("replay expected 200, got %d %s", replayRec.Code, replayRec.Body.String())
	}
	replayBody := decodeBody(t, replayRec)
	replaySummary := replayBody["summary"].(map[string]any)
	if replaySummary["rejected"].(float64) != 1 || replaySummary["accepted"].(float64) != 0 {
		t.Fatalf("idempotent replay of ENQUEUE_FAILED must count as rejected=1 accepted=0, got %+v", replaySummary)
	}
}

func TestTrackRequestsFieldBoundsCoverURLAndRetryLimit(t *testing.T) {
	t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	application := newApp(t)
	tok := issuePersonalToken(t, application, "u_sec", "secuser", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})

	longText := strings.Repeat("歌", trackRequestMaxTextLen+1)
	tooManyArtists := make([]string, trackRequestMaxArtistsCount+1)
	for i := range tooManyArtists {
		tooManyArtists[i] = fmt.Sprintf("Artist%d", i)
	}

	rec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests", tok, nil, map[string]any{
		"origin": "playlist_import",
		"items": []map[string]any{
			{"client_item_id": "long-title", "title": longText, "artist": "Beyond"},
			{"client_item_id": "long-artist", "title": "冷雨夜", "artist": longText},
			{"client_item_id": "long-album", "title": "冷雨夜", "artist": "Beyond", "album": longText},
			{"client_item_id": "many-artists", "title": "冷雨夜", "artists": tooManyArtists},
			{"client_item_id": "bad-cover-js", "title": "冷雨夜", "artist": "Beyond", "cover_url": "javascript:alert(1)"},
			{"client_item_id": "bad-cover-file", "title": "冷雨夜", "artist": "Beyond", "cover_url": "file:///etc/passwd"},
			{"client_item_id": "good-https", "title": "冷雨夜", "artist": "Beyond", "cover_url": "https://cdn.example.com/cover.jpg"},
		},
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create failed: %d %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	summary := body["summary"].(map[string]any)
	if summary["rejected"].(float64) != 6 || summary["accepted"].(float64) != 1 {
		t.Fatalf("expected 6 rejected and 1 accepted, got summary=%+v items=%+v", summary, body["items"])
	}
	items := body["items"].([]any)
	wantCodes := []string{"FIELD_TOO_LONG", "FIELD_TOO_LONG", "FIELD_TOO_LONG", "TOO_MANY_ARTISTS", "INVALID_COVER_URL", "INVALID_COVER_URL", ""}
	for idx, want := range wantCodes {
		gotCode, _ := items[idx].(map[string]any)["error_code"].(string)
		if gotCode != want {
			t.Fatalf("item[%d] error_code=%q want=%q item=%+v", idx, gotCode, want, items[idx])
		}
	}

	// RetryCount 达到上限（10 次）时，再次重试必须返回 409 RETRY_LIMIT_EXCEEDED。
	goodReqID := items[6].(map[string]any)["request_id"].(string)
	store := application.trackRequestsStore()
	store.mu.Lock()
	doc, err := store.loadLocked()
	if err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	target := doc.Requests[goodReqID]
	target.JobID = ""
	target.Status = trackStatusFailed
	target.Retryable = true
	target.ErrorCode = "JOB_FAILED"
	target.RetryCount = trackRequestMaxRetryCount
	if err := store.saveLocked(doc); err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	store.mu.Unlock()

	retryRec := openTrackCall(t, application, http.MethodPost, "/v1/open/track-requests/"+goodReqID+"/retry", tok, nil, nil)
	if retryRec.Code != http.StatusConflict || !strings.Contains(retryRec.Body.String(), "RETRY_LIMIT_EXCEEDED") {
		t.Fatalf("expected 409 RETRY_LIMIT_EXCEEDED, got %d %s", retryRec.Code, retryRec.Body.String())
	}
}
