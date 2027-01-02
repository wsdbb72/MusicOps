package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/listening"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func adminGet(t *testing.T, application *App, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.SetBasicAuth("musicops", "test-password-16b")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	return rec
}

func TestB1TrackRequestsSourceIDLabelTruncatePermanentErrorAndReplaySummary(t *testing.T) {
	application := newApp(t)

	// 1. UTF-8 截断不切碎多字节中文且 <= 500 字节。
	longCJK := strings.Repeat("繁星", 120) // 720 字节
	truncated := truncateUTF8Bytes(longCJK, 500)
	if len(truncated) > 500 || !utf8.ValidString(truncated) {
		t.Fatalf("bad utf8 truncate: len=%d valid=%v", len(truncated), utf8.ValidString(truncated))
	}

	// 2. 非法字符/超长 source.id 归一化后满足 workflow.ValidID。
	norm := safeTrackRequestSubjectID("netease", "track/with spaces & 中文 /"+strings.Repeat("a", 210), "trq_fallback")
	if !workflow.ValidID(norm) {
		t.Fatalf("normalized subjectID %q is not a valid workflow ID", norm)
	}

	// 3. POST /v1/open/track-requests 返回 title/artist，兼容复杂 source.id 和超长中文标题，
	//    同时校验超长 source.id(>300) 被单项拒绝；幂等重放不把已受理后 failed 的条目计入 rejected。
	tok, err := application.listeningService().Tokens.Issue("u_tr1", "alice", "Alice", false, listening.Profile{
		Scopes: []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite},
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := application.Handler()
	reqBody := map[string]any{
		"origin": "playlist_import",
		"items": []map[string]any{
			{
				"client_item_id": "ok-1",
				"title":          strings.Repeat("夜曲", 110), // 660 bytes, 220 runes (<=300)
				"artist":         strings.Repeat("周杰伦", 80), // 720 bytes, 240 runes (<=300)
				"source":         map[string]any{"platform": "wy", "id": "id/with spaces/中文"},
			},
			{
				"client_item_id": "bad-src-1",
				"title":          "Normal Song",
				"artist":         "Normal Artist",
				"source":         map[string]any{"platform": "wy", "id": strings.Repeat("9", 301)},
			},
		},
	}
	raw, _ := json.Marshal(reqBody)
	req := httptest.NewRequest(http.MethodPost, "/v1/open/track-requests", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Idempotency-Key", "idem-b1-test")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create track requests = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		OK      bool                   `json:"ok"`
		BatchID string                 `json:"batch_id"`
		Summary map[string]int         `json:"summary"`
		Items   []trackRequestItemView `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !created.OK || len(created.Items) != 2 {
		t.Fatalf("unexpected create response: %+v", created)
	}
	if created.Items[0].Title == "" || created.Items[0].Artist == "" {
		t.Fatalf("create response missing title/artist: %+v", created.Items[0])
	}
	if created.Items[0].Status != trackStatusQueued {
		t.Fatalf("first item should be queued, got %+v", created.Items[0])
	}
	if created.Items[1].Status != trackStatusRejected || created.Items[1].ErrorCode != "INVALID_SOURCE_ID" {
		t.Fatalf("overlong source.id should be rejected with INVALID_SOURCE_ID, got %+v", created.Items[1])
	}
	if created.Summary["accepted"] != 1 || created.Summary["rejected"] != 1 {
		t.Fatalf("create summary = %+v, want accepted=1 rejected=1", created.Summary)
	}

	// 模拟已受理条目后续变为 failed，再以相同 Idempotency-Key 重放：summary.accepted 仍为 1，rejected 仍为 1。
	store := application.trackRequestsStore()
	store.mu.Lock()
	doc, err := store.loadLocked()
	if err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	firstRec := doc.Requests[created.Items[0].RequestID]
	firstRec.Status = trackStatusFailed
	firstRec.ErrorCode = "JOB_FAILED"
	if err := store.saveLocked(doc); err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	store.mu.Unlock()

	replayReq := httptest.NewRequest(http.MethodPost, "/v1/open/track-requests", bytes.NewReader(raw))
	replayReq.Header.Set("Authorization", "Bearer "+tok)
	replayReq.Header.Set("Idempotency-Key", "idem-b1-test")
	replayReq.Header.Set("Content-Type", "application/json")
	replayRec := httptest.NewRecorder()
	handler.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusOK {
		t.Fatalf("idempotent replay = %d %s", replayRec.Code, replayRec.Body.String())
	}
	var replayed struct {
		Summary map[string]int         `json:"summary"`
		Items   []trackRequestItemView `json:"items"`
	}
	if err := json.Unmarshal(replayRec.Body.Bytes(), &replayed); err != nil {
		t.Fatal(err)
	}
	if replayed.Summary["accepted"] != 1 || replayed.Summary["rejected"] != 1 {
		t.Fatalf("idempotent replay misclassified failed accepted item: %+v", replayed.Summary)
	}
	if replayed.Items[0].Title == "" || replayed.Items[0].Artist == "" {
		t.Fatalf("replay response missing title/artist: %+v", replayed.Items[0])
	}

	// 4. 永久错误（dataengine.ErrInvalidRequest）在 dispatchTrackStartsLocked 中直接落盘 failed 且清除 PendingStart。
	store.mu.Lock()
	doc, err = store.loadLocked()
	if err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	badRec := &trackRequestRecord{
		PendingStart: true,
		RequestID:    "trq_perm_bad",
		BatchID:      "invalid batch id with spaces", // 故意触发 workflow.Start 返回 dataengine.ErrInvalidRequest
		UserID:       "u_tr1",
		Title:        "Song",
		Artist:       "Artist",
		JobID:        "trjob-perm-bad-1",
		Status:       trackStatusQueued,
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
		ExpiresAt:    time.Now().UTC().Add(24 * time.Hour),
	}
	doc.Requests[badRec.RequestID] = badRec
	if err := store.saveLocked(doc); err != nil {
		store.mu.Unlock()
		t.Fatal(err)
	}
	dispatchErr := application.dispatchTrackStartsLocked(store, doc)
	store.mu.Unlock()
	if dispatchErr != nil {
		t.Fatalf("permanent start rejection should be settled without retry loop, got err=%v", dispatchErr)
	}
	if badRec.PendingStart || badRec.Status != trackStatusFailed || badRec.Retryable {
		t.Fatalf("permanent failure record not settled: %+v", badRec)
	}
}

func TestB2PersonalBearerArtworkAccessAndScopeGuard(t *testing.T) {
	application := newApp(t)
	artworkDir := filepath.Join(application.Dir, "artwork")
	if err := os.MkdirAll(artworkDir, 0o700); err != nil {
		t.Fatal(err)
	}
	artKey := strings.Repeat("b", 64) + ".jpg"
	if err := os.WriteFile(filepath.Join(artworkDir, artKey), jpegBody(), 0o600); err != nil {
		t.Fatal(err)
	}

	readTok, err := application.listeningService().Tokens.Issue("u_art_read", "reader", "Reader", false, listening.Profile{
		Scopes: []string{listening.ScopeListeningRead},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeOnlyTok, err := application.listeningService().Tokens.Issue("u_art_write", "writer", "Writer", false, listening.Profile{
		Scopes: []string{listening.ScopeTrackRequestsWrite},
	})
	if err != nil {
		t.Fatal(err)
	}

	handler := application.Handler()

	// 1. 持有 listening:read 令牌允许读取合法 64 位 hex .jpg 封面。
	req := httptest.NewRequest(http.MethodGet, "/v1/media/artwork/"+artKey, nil)
	req.Header.Set("Authorization", "Bearer "+readTok)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "image/") {
		t.Fatalf("personal listening:read artwork = %d ct=%q body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}

	// 2. 缺少 listening:read 权限的个人令牌返回 403 FORBIDDEN_SCOPE。
	reqNoScope := httptest.NewRequest(http.MethodGet, "/v1/media/artwork/"+artKey, nil)
	reqNoScope.Header.Set("Authorization", "Bearer "+writeOnlyTok)
	recNoScope := httptest.NewRecorder()
	handler.ServeHTTP(recNoScope, reqNoScope)
	if recNoScope.Code != http.StatusForbidden || !strings.Contains(recNoScope.Body.String(), "FORBIDDEN_SCOPE") {
		t.Fatalf("missing scope artwork = %d %s, want 403 FORBIDDEN_SCOPE", recNoScope.Code, recNoScope.Body.String())
	}

	// 3. 非 64 位 hex .jpg 或路径穿越被拒绝（不放行个人令牌）。
	for _, badPath := range []string{
		"/v1/media/artwork/not-a-sha256.jpg",
		"/v1/media/artwork/" + strings.Repeat("a", 64) + ".png",
		"/v1/media/artwork/..%2Fsecret.jpg",
	} {
		badReq := httptest.NewRequest(http.MethodGet, badPath, nil)
		badReq.Header.Set("Authorization", "Bearer "+readTok)
		badRec := httptest.NewRecorder()
		handler.ServeHTTP(badRec, badReq)
		if badRec.Code == http.StatusOK {
			t.Fatalf("bad artwork path %q unexpectedly succeeded with personal token", badPath)
		}
	}
}

func TestB4FLACVerificationUsesPipeAndRespectsContext(t *testing.T) {
	// 1. 取消的 context 会立即中止校验（不再忽略调用方 ctx）。
	if _, err := resolveStreamFFmpegPath(); err == nil {
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		err := verifyFLACFramesWithFFmpeg(cancelled, syntheticFLAC(t, false))
		if err == nil {
			t.Fatal("expected cancelled context to abort verifyFLACFramesWithFFmpeg")
		}
	}

	// 2. managedTempDirFromContext 正确解析受管目录而非系统 /tmp。
	custom := filepath.Join(t.TempDir(), "managed-incoming")
	ctx := withManagedTempDir(context.Background(), custom)
	if got := managedTempDirFromContext(ctx); got != custom {
		t.Fatalf("managedTempDirFromContext = %q, want %q", got, custom)
	}
	if info, err := os.Stat(custom); err != nil || !info.IsDir() {
		t.Fatalf("managed temp dir was not created: %v", err)
	}

	// 3. docker/entrypoint.sh 将 TMPDIR 指向持久目录且不污染 $STATE_DIR。
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "docker", "entrypoint.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `export TMPDIR="$TMP_DIR"`) || !strings.Contains(text, `musicops-*.flac`) {
		t.Fatalf("entrypoint.sh missing persistent TMPDIR or musicops-*.flac cleanup")
	}
}

func TestB5JobsOrphanRootFallbackAndCursorCompat(t *testing.T) {
	application := newApp(t)
	// 先暂停调度器，确保新任务保持在 live 队列中以便稳定复现缺失根记录场景。
	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := application.runner.Stop(stopCtx); err != nil {
		t.Fatal(err)
	}
	res, err := application.flows.Start("start-orphan-child-1", workflow.Start{
		JobID: "child-of-missing-root", BatchID: "batch-missing", Scene: "expand", Stage: "identifying",
		Label: "Orphan Child", Payload: []byte("{}"), NowNS: 3000,
	})
	if err != nil || res.Job == nil {
		t.Fatalf("start orphan child: %v", err)
	}
	// 将该任务改写为指向缺失 root 的孤儿子任务（模拟历史数据根记录丢失）。
	orphanChild := *res.Job
	orphanChild.RootID = "missing-root-999"
	orphanChild.ParentJobID = "missing-root-999"
	childBytes, _ := json.Marshal(orphanChild)
	if _, err := application.engine.CompareAndSwap(nil, []dataengine.Mutation{
		{Key: []byte("workflow/job/" + orphanChild.ID), Value: childBytes},
	}); err != nil {
		t.Fatal(err)
	}

	rec := adminGet(t, application, "/v1/jobs?roots=1&live=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/jobs?roots=1&live=1 with missing root returned %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), orphanChild.ID) {
		t.Fatalf("expected fallback orphan child in response, got %s", rec.Body.String())
	}

	// 同时验证 cursor 参数与 after 等价兼容。
	validCursor := base64.RawURLEncoding.EncodeToString([]byte("workflow-root/99999999999999999999/child-of-missing-root"))
	recCursor := adminGet(t, application, "/v1/jobs?roots=1&cursor="+validCursor)
	if recCursor.Code != http.StatusOK {
		t.Fatalf("GET /v1/jobs with cursor = %d %s", recCursor.Code, recCursor.Body.String())
	}
}

func TestItem7LyricsBackfillSkipsIgnoredDirsAndIsolatesApp(t *testing.T) {
	dir := t.TempDir()
	// 正常目录
	goodDir := filepath.Join(dir, "Artist", "Album")
	if err := os.MkdirAll(goodDir, 0o700); err != nil {
		t.Fatal(err)
	}
	goodFLAC := filepath.Join(goodDir, "01.flac")
	goodBytes, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{
		Raw: map[string][]string{"LYRICS": {"[00:01.00]Hello world"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goodFLAC, goodBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 被跳过目录：RoonBackups、@eaDir、#recycle、.ndignore、.plexignore
	for _, skipRel := range []string{"RoonBackups", "@eaDir", "#recycle", "IgnoredND", "IgnoredPlex"} {
		skipDir := filepath.Join(dir, skipRel)
		if err := os.MkdirAll(skipDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if skipRel == "IgnoredND" {
			_ = os.WriteFile(filepath.Join(skipDir, ".ndignore"), nil, 0o600)
		}
		if skipRel == "IgnoredPlex" {
			_ = os.WriteFile(filepath.Join(skipDir, ".plexignore"), nil, 0o600)
		}
		if err := os.WriteFile(filepath.Join(skipDir, "skip.flac"), goodBytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var a1, a2 App
	a1.backfillLyricsSidecars(context.Background(), dir, true)
	_, snap1 := a1.lyricsBackfillState().snapshot()
	_, snap2 := a2.lyricsBackfillState().snapshot()
	if snap1.Scanned != 1 || snap1.Written != 1 {
		t.Fatalf("expected only 1 non-ignored track scanned/written, got %+v", snap1)
	}
	if snap2.Scanned != 0 {
		t.Fatalf("expected isolated App state, got a2 scanned=%d", snap2.Scanned)
	}
}

func TestItem7ZeroTimestampTranslationNotSkipped(t *testing.T) {
	remoteOrig := []lyricTimedEntry{
		{MS: 0, Text: "Hello zero"},
		{MS: 5000, Text: "Second line"},
	}
	translations := []translatedLyricLine{
		{MS: 0, Text: "你好零秒", OrigIndex: -1},
		{MS: 5000, Text: "第二行译文", OrigIndex: -1},
	}
	assigned := assignTranslationIndices(translations, remoteOrig)
	if len(assigned) != 2 || assigned[0].OrigIndex != 0 || assigned[1].OrigIndex != 1 {
		t.Fatalf("expected [00:00.00] translation to match index 0, got %+v", assigned)
	}
	// 无时间戳译文（MS: -1）在行数不等时不应错误吸附到 [00:00.00]。
	untimed := assignTranslationIndices([]translatedLyricLine{{MS: -1, Text: "无时间戳译文", OrigIndex: -1}}, remoteOrig)
	if len(untimed) != 0 {
		t.Fatalf("untimed line should not falsely match [00:00.00], got %+v", untimed)
	}
}

func TestItem8WebUISecurityAndPollingGuards(t *testing.T) {
	if !strings.Contains(appJS, `&#39;`) {
		t.Fatal("web.go escapeText must escape single quotes")
	}
	if !strings.Contains(appJS, `r.ok && !!(data && data.ok)`) {
		t.Fatal("web.go /v1/jobs poll must check r.ok && data.ok")
	}
	if !strings.Contains(appJS, `if (lyricsBackfillPoll) { clearInterval(lyricsBackfillPoll); lyricsBackfillPoll = 0; }`) {
		t.Fatal("web.go must clear lyricsBackfillPoll on view switch")
	}
}
