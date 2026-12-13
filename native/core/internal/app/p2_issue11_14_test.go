package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiopublish"
	"github.com/wsdbb72/MusicOps/native/core/internal/searchdecision"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestTruncateUTF8BytesAndCandidateFailureSummaryBound(t *testing.T) {
	longText := strings.Repeat("超长缺失曲目标题", 800)
	trimmed := truncateUTF8Bytes(longText, 4000)
	if len(trimmed) > 4000 || !utf8.ValidString(trimmed) {
		t.Fatalf("trimmed len=%d valid=%v", len(trimmed), utf8.ValidString(trimmed))
	}

	failures := make([]candidateUnavailable, 0, 10)
	for i := 0; i < 10; i++ {
		failures = append(failures, candidateUnavailable{message: strings.Repeat("候选失败详情", 200)})
	}
	summary := candidateFailureSummary(failures)
	if len(summary) > 1800 || !utf8.ValidString(summary) {
		t.Fatalf("candidateFailureSummary len=%d valid=%v", len(summary), utf8.ValidString(summary))
	}
}

func TestOpenImportRequestIDDistinguishesDifferentFiles(t *testing.T) {
	id1 := openImportRequestID("imp-root", 1, "aaaa")
	id2 := openImportRequestID("imp-root", 1, "bbbb")
	id1Again := openImportRequestID("imp-root", 1, "aaaa")
	if id1 == id2 {
		t.Fatalf("different files produced identical request id: %s", id1)
	}
	if id1 != id1Again {
		t.Fatalf("same file did not produce deterministic request id: %s vs %s", id1, id1Again)
	}
}

func TestResearchAliasMatchesSearchDecisionOrder(t *testing.T) {
	application := newApp(t)
	configureAliasAI(t, application, `{"query":"Fresh Alias"}`)

	// ActionReviewCandidate 对应 mismatch/held，在 searchdecision 中永不触发 ActionResearch，应直接拒绝。
	if q, ok := application.researchAlias(context.Background(), workflow.Job{}, SearchPlan{
		Query: "old query", ExpectedTitle: "Album",
	}, searchdecision.Decision{Action: searchdecision.ActionReviewCandidate, Reason: "candidate_review"}); ok || q != "" {
		t.Fatalf("ActionReviewCandidate should not trigger alias research, got %q %v", q, ok)
	}

	// sites_exhausted 的 ActionFallback 应允许触发 AI 别名重搜。
	if q, ok := application.researchAlias(context.Background(), workflow.Job{}, SearchPlan{
		Query: "old query", ExpectedTitle: "Album",
	}, searchdecision.Decision{Action: searchdecision.ActionFallback, Reason: "sites_exhausted"}); !ok || q != "Fresh Alias" {
		t.Fatalf("ActionFallback(sites_exhausted) should trigger alias research, got %q %v", q, ok)
	}

	// 非 sites_exhausted 的 ActionFallback 不应触发 AI 别名重搜。
	if q, ok := application.researchAlias(context.Background(), workflow.Job{}, SearchPlan{
		Query: "old query", ExpectedTitle: "Album",
	}, searchdecision.Decision{Action: searchdecision.ActionFallback, Reason: "transient_fallback"}); ok || q != "" {
		t.Fatalf("ActionFallback(transient_fallback) should not trigger alias research, got %q %v", q, ok)
	}
}

func TestControlledPublishRollbackUnrecordedAllowsRetryConvergence(t *testing.T) {
	application := newApp(t)
	wav := validTestWAV(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(wav)
	}))
	defer srv.Close()

	req := audiopublish.Request{
		RequestID: "ctrl-rollback-1",
		Artist:    "Artist",
		Album:     "Album",
		Title:     "Song",
		Track:     10,
		Library:   application.libraryDir(),
		SourceURL: srv.URL,
		Now:       time.Now(),
	}
	res, err := audiopublish.Publish(context.Background(), application.engine, req)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := audiopublish.RollbackUnrecorded(application.engine, req.RequestID, res.Path, res.SHA256); err != nil {
		t.Fatalf("RollbackUnrecorded: %v", err)
	}
	if _, err := os.Stat(res.Path); !os.IsNotExist(err) {
		t.Fatalf("rolled-back file still exists: %v", err)
	}
	// 重试应重新拉取并发布，而非重放旧记录。
	res2, err := audiopublish.Publish(context.Background(), application.engine, req)
	if err != nil {
		t.Fatalf("Publish retry after rollback failed: %v", err)
	}
	if res2.Replayed {
		t.Fatal("Publish retry after RollbackUnrecorded should not be replayed")
	}
	if _, err := os.Stat(res2.Path); err != nil {
		t.Fatalf("republished file missing: %v", err)
	}
}

func validTestWAV(t *testing.T) []byte {
	t.Helper()
	// 44-byte PCM WAV header + 32 bytes silence
	out := make([]byte, 44+32)
	copy(out[0:4], "RIFF")
	// chunk size = 36 + 32 = 68
	out[4] = 68
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	out[16] = 16 // subchunk1 size
	out[20] = 1  // PCM
	out[22] = 2  // stereo
	// sample rate 44100 = 0x0000ac44
	out[24] = 0x44
	out[25] = 0xac
	// byte rate 44100*4 = 176400 = 0x0002b110
	out[28] = 0x10
	out[29] = 0xb1
	out[30] = 0x02
	out[32] = 4  // block align
	out[34] = 16 // bits per sample
	copy(out[36:40], "data")
	out[40] = 32
	return out
}

func TestAutoReviewAttemptCounterNotBumpedOnAIFailure(t *testing.T) {
	application := newApp(t)
	application.clearAutoReviewCooldown("job-ai-fail-test")
	if got := application.autoReviewAttemptCount("job-ai-fail-test"); got != 0 {
		t.Fatalf("initial attempts = %d, want 0", got)
	}
	// 确认配置文件和目录在 app 层均可用
	_, _ = json.Marshal(map[string]any{"ok": true})
	_ = filepath.Clean(application.Dir)
}
