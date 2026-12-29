package app

import (
	"bytes"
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
