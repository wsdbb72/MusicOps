package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/tagwriteback"
)

func tagWritebackPost(t *testing.T, application *App, path string, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %s: %v body=%s", path, err, recorder.Body.String())
	}
	return recorder.Code, decoded
}

func tagWritebackGet(t *testing.T, application *App, path string) (int, map[string]any) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.SetBasicAuth("musicops", "test-password-16b")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %s: %v body=%s", path, err, recorder.Body.String())
	}
	return recorder.Code, decoded
}

func writeTagWritebackFLAC(t *testing.T, application *App, rel string, tags map[string][]string) string {
	t.Helper()
	path := filepath.Join(application.Dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{Raw: tags})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readWritebackTags(t *testing.T, path string) map[string][]string {
	t.Helper()
	tags, err := flactags.ReadMetadata(path)
	if err != nil {
		t.Fatal(err)
	}
	return tags.Raw
}

func TestTagWritebackHTTPPreviewApplyRevert(t *testing.T) {
	application := newApp(t)
	firstRel := "incoming/first.flac"
	secondRel := "incoming/second.flac"
	firstPath := writeTagWritebackFLAC(t, application, firstRel, map[string][]string{
		"TITLE": {"old song"}, "ARTIST": {"artist"}, "ALBUM": {"old album"},
	})
	secondPath := writeTagWritebackFLAC(t, application, secondRel, map[string][]string{
		"TITLE": {"second song"}, "ARTIST": {"artist"},
	})
	root := filepath.Clean(application.Dir)
	cacheDoc := libraryAutomationScanDocument{
		Version: libraryAutomationScanVersion,
		Root:    root,
		Files: map[string]cachedLibraryScan{
			automationCacheKey(root, firstPath): {Title: "old song"},
		},
	}
	if err := application.saveLibraryAutomationScanCache(cacheDoc); err != nil {
		t.Fatal(err)
	}

	// 未鉴权请求被拒绝。
	unauth := httptest.NewRequest(http.MethodPost, "/v1/library/tag-writeback/preview", strings.NewReader(`{}`))
	unauth.Header.Set("Content-Type", "application/json")
	unauthRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated preview status=%d body=%s", unauthRec.Code, unauthRec.Body.String())
	}

	code, preview := tagWritebackPost(t, application, "/v1/library/tag-writeback/preview", map[string]any{
		"path": firstRel, "quote": "old song",
		"tags": map[string]any{"title": "Old Song"},
	})
	if code != http.StatusOK || preview["ok"] != true || preview["ready"] != float64(1) || preview["needs_review"] != float64(0) {
		t.Fatalf("valid preview code=%d body=%v", code, preview)
	}
	previewChanges := preview["changes"].([]any)
	change := previewChanges[0].(map[string]any)
	if change["verified"] != true || change["needs_review"] != false {
		t.Fatalf("valid preview change = %v", change)
	}
	before := change["before"].(map[string]any)
	if before["TITLE"].([]any)[0] != "old song" {
		t.Fatalf("preview before snapshot = %v", before)
	}

	// 无原文来源的提案进入 needs_review，并返回明确原因。
	code, blocked := tagWritebackPost(t, application, "/v1/library/tag-writeback/preview", map[string]any{
		"path": secondRel, "quote": "Brand New",
		"tags": map[string]any{"title": "Brand New"},
	})
	if code != http.StatusOK || blocked["needs_review"] != float64(1) || blocked["ready"] != float64(0) {
		t.Fatalf("blocked preview code=%d body=%v", code, blocked)
	}
	blockedChange := blocked["changes"].([]any)[0].(map[string]any)
	if blockedChange["needs_review"] != true || blockedChange["verified"] != false || blockedChange["reason"] == "" {
		t.Fatalf("blocked preview change = %v", blockedChange)
	}

	// 篡改版本关键词被拦截。
	code, versionBlocked := tagWritebackPost(t, application, "/v1/library/tag-writeback/preview", map[string]any{
		"path": firstRel, "quote": "old song",
		"tags": map[string]any{"title": "Old Song (Live)"},
	})
	if code != http.StatusOK || versionBlocked["needs_review"] != float64(1) {
		t.Fatalf("version guard code=%d body=%v", code, versionBlocked)
	}
	versionReason, _ := versionBlocked["changes"].([]any)[0].(map[string]any)["reason"].(string)
	if !strings.Contains(versionReason, "version_conflict") {
		t.Fatalf("version guard reason = %q", versionReason)
	}

	// 越界路径与指向库外的符号链接都被拒绝。
	if code, body := tagWritebackPost(t, application, "/v1/library/tag-writeback/preview", map[string]any{
		"path": "../outside.flac", "tags": map[string]any{"title": "Outside"},
	}); code != http.StatusBadRequest || body["ok"] != false {
		t.Fatalf("traversal preview code=%d body=%v", code, body)
	}
	outside := filepath.Join(filepath.Dir(application.Dir), "escape.flac")
	body, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{Raw: map[string][]string{"TITLE": {"escape"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, body, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(application.Dir, "incoming", "escape.flac")
	if err := os.Symlink(outside, link); err == nil {
		if code, body := tagWritebackPost(t, application, "/v1/library/tag-writeback/apply", map[string]any{
			"path": "incoming/escape.flac", "tags": map[string]any{"title": "escape"},
		}); code != http.StatusBadRequest || body["ok"] != false {
			t.Fatalf("symlink escape apply code=%d body=%v", code, body)
		}
	}

	// 批量写回：默认跳过未校验条目，已校验项写入并清理扫描缓存。
	code, applied := tagWritebackPost(t, application, "/v1/library/tag-writeback/apply", map[string]any{
		"changes": []map[string]any{
			{"path": firstRel, "quote": "old song", "tags": map[string]any{"title": "Old Song"}},
			{"path": secondRel, "quote": "Brand New", "tags": map[string]any{"title": "Brand New"}},
		},
	})
	if code != http.StatusOK || applied["ok"] != true || applied["status"] != tagwriteback.StatusPartial {
		t.Fatalf("batch apply code=%d body=%v", code, applied)
	}
	runID, _ := applied["run_id"].(string)
	if runID == "" {
		t.Fatalf("missing run_id: %v", applied)
	}
	runChanges := applied["changes"].([]any)
	if len(runChanges) != 2 {
		t.Fatalf("run changes = %v", runChanges)
	}
	changeOne := runChanges[0].(map[string]any)
	changeTwo := runChanges[1].(map[string]any)
	if changeOne["status"] != tagwriteback.ChangeApplied || changeTwo["status"] != tagwriteback.ChangeSkipped {
		t.Fatalf("batch statuses = %v", runChanges)
	}
	if got := readWritebackTags(t, firstPath)["TITLE"]; len(got) != 1 || got[0] != "Old Song" {
		t.Fatalf("first file not written: %v", got)
	}
	if got := readWritebackTags(t, secondPath)["TITLE"]; len(got) != 1 || got[0] != "second song" {
		t.Fatalf("unverified file was written: %v", got)
	}
	cache := application.loadLibraryAutomationScanCache(root)
	if _, ok := cache.Files[automationCacheKey(root, firstPath)]; ok {
		t.Fatalf("scan cache not invalidated after writeback: %+v", cache.Files)
	}

	// 显式 allow_unverified 才允许写入未校验条目。
	code, forced := tagWritebackPost(t, application, "/v1/library/tag-writeback/apply", map[string]any{
		"path": secondRel, "allow_unverified": true,
		"tags": map[string]any{"title": "Brand New"},
	})
	if code != http.StatusOK || forced["status"] != tagwriteback.StatusApplied {
		t.Fatalf("allow_unverified apply code=%d body=%v", code, forced)
	}
	forcedRunID, _ := forced["run_id"].(string)
	if got := readWritebackTags(t, secondPath)["TITLE"]; len(got) != 1 || got[0] != "Brand New" {
		t.Fatalf("allow_unverified write failed: %v", got)
	}
	if code, body := tagWritebackPost(t, application, "/v1/library/tag-writeback/revert", map[string]any{"run_id": forcedRunID}); code != http.StatusOK || body["status"] != tagwriteback.StatusReverted {
		t.Fatalf("revert forced code=%d body=%v", code, body)
	}
	if got := readWritebackTags(t, secondPath)["TITLE"]; len(got) != 1 || got[0] != "second song" {
		t.Fatalf("forced run not reverted: %v", got)
	}

	// 撤销部分执行的 run_id：恢复已写入项，再次清理扫描缓存。
	if err := application.saveLibraryAutomationScanCache(cacheDoc); err != nil {
		t.Fatal(err)
	}
	code, reverted := tagWritebackPost(t, application, "/v1/library/tag-writeback/revert", map[string]any{"run_id": runID})
	if code != http.StatusOK || reverted["ok"] != true || reverted["status"] != tagwriteback.StatusReverted {
		t.Fatalf("revert code=%d body=%v", code, reverted)
	}
	if got := readWritebackTags(t, firstPath)["TITLE"]; len(got) != 1 || got[0] != "old song" {
		t.Fatalf("first file not restored: %v", got)
	}
	if got := readWritebackTags(t, firstPath)["ARTIST"]; len(got) != 1 || got[0] != "artist" {
		t.Fatalf("untouched tag changed on revert: %v", got)
	}
	cache = application.loadLibraryAutomationScanCache(root)
	if _, ok := cache.Files[automationCacheKey(root, firstPath)]; ok {
		t.Fatalf("scan cache not invalidated after revert: %+v", cache.Files)
	}

	code, runs := tagWritebackGet(t, application, "/v1/library/tag-writeback/runs")
	if code != http.StatusOK || runs["ok"] != true {
		t.Fatalf("runs code=%d body=%v", code, runs)
	}
	list, _ := runs["runs"].([]any)
	if len(list) < 2 {
		t.Fatalf("runs list = %v", runs)
	}
	foundPartial := false
	for _, item := range list {
		run := item.(map[string]any)
		if run["run_id"] == runID {
			foundPartial = true
			if run["status"] != tagwriteback.StatusReverted {
				t.Fatalf("ledger status not reverted: %v", run)
			}
		}
	}
	if !foundPartial {
		t.Fatalf("run %s not in ledger list: %v", runID, list)
	}
	if code, body := tagWritebackPost(t, application, "/v1/library/tag-writeback/revert", map[string]any{"run_id": "twb_missing"}); code != http.StatusNotFound {
		t.Fatalf("missing run revert code=%d body=%v", code, body)
	}
}

func TestTagWritebackStartupRecoveryMarksInterrupted(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	backup := filepath.Join(root, "backups")
	if err := os.MkdirAll(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	first, err := Open(state, backup, "test-password-16b")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(tagwriteback.Run{
		RunID: "twb_interrupted", CreatedAt: time.Now().UTC(), Status: tagwriteback.StatusRunning,
		Changes: []tagwriteback.Change{{
			Path: "/library/partial.flac", Before: map[string][]string{"TITLE": {"old"}},
			After: map[string][]string{"TITLE": {"old"}}, Status: tagwriteback.ChangePending,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.engine.CompareAndSwap(nil, []dataengine.Mutation{{
		Key: []byte("app/library/tag-writeback/runs/twb_interrupted"), Value: raw,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := Open(state, backup, "test-password-16b")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := second.Close(); err != nil {
			t.Errorf("close recovered app: %v", err)
		}
	}()
	code, body := tagWritebackGet(t, second, "/v1/library/tag-writeback/runs")
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("runs after restart code=%d body=%v", code, body)
	}
	list, _ := body["runs"].([]any)
	found := false
	for _, item := range list {
		run := item.(map[string]any)
		if run["run_id"] != "twb_interrupted" {
			continue
		}
		found = true
		if run["status"] != tagwriteback.StatusInterrupted {
			t.Fatalf("interrupted run status = %v", run["status"])
		}
		changes, _ := run["changes"].([]any)
		if len(changes) != 1 || changes[0].(map[string]any)["status"] != tagwriteback.ChangeInterrupted {
			t.Fatalf("interrupted run changes = %v", changes)
		}
	}
	if !found {
		t.Fatalf("seeded run missing after recovery: %v", list)
	}
}

func TestTagWritebackHTTPRevertConflictRequiresForce(t *testing.T) {
	application := newApp(t)
	rel := "incoming/conflict.flac"
	path := writeTagWritebackFLAC(t, application, rel, map[string][]string{"TITLE": {"old song"}})
	code, applied := tagWritebackPost(t, application, "/v1/library/tag-writeback/apply", map[string]any{
		"path": rel, "quote": "old song", "tags": map[string]any{"title": "Old Song"},
	})
	if code != http.StatusOK || applied["status"] != tagwriteback.StatusApplied {
		t.Fatalf("apply code=%d body=%v", code, applied)
	}
	runID, _ := applied["run_id"].(string)
	if err := writeFLACTags(path, map[string][]string{"TITLE": {"External Edit"}}); err != nil {
		t.Fatal(err)
	}
	code, conflict := tagWritebackPost(t, application, "/v1/library/tag-writeback/revert", map[string]any{"run_id": runID})
	if code != http.StatusOK || conflict["status"] != tagwriteback.StatusPartial {
		t.Fatalf("conflict revert code=%d body=%v", code, conflict)
	}
	change := conflict["changes"].([]any)[0].(map[string]any)
	if change["status"] != tagwriteback.ChangeRevertFailed || change["error"] == "" {
		t.Fatalf("conflict change = %v", change)
	}
	if got := readWritebackTags(t, path)["TITLE"]; len(got) != 1 || got[0] != "External Edit" {
		t.Fatalf("conflict overwrote external tags: %v", got)
	}
	code, forced := tagWritebackPost(t, application, "/v1/library/tag-writeback/revert", map[string]any{"run_id": runID, "force": true})
	if code != http.StatusOK || forced["status"] != tagwriteback.StatusReverted {
		t.Fatalf("force revert code=%d body=%v", code, forced)
	}
	if got := readWritebackTags(t, path)["TITLE"]; len(got) != 1 || got[0] != "old song" {
		t.Fatalf("force revert did not restore tags: %v", got)
	}
}

func TestTagWritebackRevertRejectsMalformedJSONAndAllowsEmptyQueryBody(t *testing.T) {
	application := newApp(t)
	malformed := httptest.NewRequest(http.MethodPost, "/v1/library/tag-writeback/revert?run_id=twb_any", strings.NewReader(`{"run_id":`))
	malformed.SetBasicAuth("musicops", "test-password-16b")
	malformed.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, malformed)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("malformed revert status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	empty := httptest.NewRequest(http.MethodPost, "/v1/library/tag-writeback/revert?run_id=twb_missing", nil)
	empty.SetBasicAuth("musicops", "test-password-16b")
	recorder = httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, empty)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("empty query revert status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestTagWritebackPreviewVerificationsAndLegacySuggestions(t *testing.T) {
	application := newApp(t)
	rel := "incoming/legacy.flac"
	writeTagWritebackFLAC(t, application, rel, map[string][]string{
		"TITLE": {"Íõ·Æ"}, "ARTIST": {"artist"},
	})
	code, body := tagWritebackPost(t, application, "/v1/library/tag-writeback/preview", map[string]any{
		"path": rel, "tags": map[string]any{"title": "王菲"},
	})
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("preview code=%d body=%v", code, body)
	}
	verifications, _ := body["verifications"].([]any)
	if len(verifications) == 0 {
		t.Fatalf("missing verifications: %v", body)
	}
	verification := verifications[0].(map[string]any)
	if verification["field"] != "title" || verification["value"] != "王菲" || verification["ok"] != true {
		t.Fatalf("unexpected verification: %v", verification)
	}
	if verification["quote"] == "" || verification["source"] == "" {
		t.Fatalf("verification missing quote evidence: %v", verification)
	}
	suggestions, _ := body["legacy_suggestions"].([]any)
	if len(suggestions) == 0 {
		t.Fatalf("missing legacy suggestions: %v", body)
	}
	suggestion := suggestions[0].(map[string]any)
	if suggestion["field"] != "title" || suggestion["original"] != "Íõ·Æ" ||
		suggestion["encoding"] == "" || suggestion["value"] == "" || suggestion["decoded"] != suggestion["value"] {
		t.Fatalf("unexpected legacy suggestion: %v", suggestion)
	}
	change := body["changes"].([]any)[0].(map[string]any)
	if items, _ := change["verifications"].([]any); len(items) == 0 {
		t.Fatalf("change missing verifications: %v", change)
	}
	if items, _ := change["legacy_suggestions"].([]any); len(items) == 0 {
		t.Fatalf("change missing legacy_suggestions: %v", change)
	}
}

func TestTagWritebackStrictVerifyRejectsUnsafeApply(t *testing.T) {
	application := newApp(t)
	rel := "incoming/strict.flac"
	path := writeTagWritebackFLAC(t, application, rel, map[string][]string{"TITLE": {"old song"}})

	code, rejected := tagWritebackPost(t, application, "/v1/library/tag-writeback/apply", map[string]any{
		"path": rel, "strict_verify": true,
		"tags": map[string]any{"title": "Brand New"},
	})
	if code != http.StatusUnprocessableEntity || rejected["ok"] != false ||
		rejected["code"] != "TAG_WRITEBACK_VERIFICATION_FAILED" {
		t.Fatalf("strict apply code=%d body=%v", code, rejected)
	}
	verifications, _ := rejected["verifications"].([]any)
	if len(verifications) == 0 || verifications[0].(map[string]any)["reason"] == "" {
		t.Fatalf("strict rejection missing verifications: %v", rejected)
	}
	if got := readWritebackTags(t, path)["TITLE"]; len(got) != 1 || got[0] != "old song" {
		t.Fatalf("strict rejection modified file: %v", got)
	}

	// 默认 strict_verify=false 保持原有兼容行为：不返回 422，未校验项被跳过。
	code, compatible := tagWritebackPost(t, application, "/v1/library/tag-writeback/apply", map[string]any{
		"path": rel, "tags": map[string]any{"title": "Brand New"},
	})
	if code != http.StatusOK || compatible["ok"] != true {
		t.Fatalf("default apply code=%d body=%v", code, compatible)
	}
	if warnings, _ := compatible["verify_warnings"].(float64); warnings < 1 {
		t.Fatalf("default apply verify_warnings = %v", compatible["verify_warnings"])
	}
	if got := readWritebackTags(t, path)["TITLE"]; len(got) != 1 || got[0] != "old song" {
		t.Fatalf("default unverified apply modified file: %v", got)
	}

	// 通过校验的提案在显式 strict_verify=true 下正常写入。
	code, applied := tagWritebackPost(t, application, "/v1/library/tag-writeback/apply", map[string]any{
		"path": rel, "quote": "old song", "strict_verify": true,
		"tags": map[string]any{"title": "Old Song"},
	})
	if code != http.StatusOK || applied["status"] != tagwriteback.StatusApplied {
		t.Fatalf("verified strict apply code=%d body=%v", code, applied)
	}
	if warnings, _ := applied["verify_warnings"].(float64); warnings != 0 {
		t.Fatalf("verified strict apply verify_warnings = %v", applied["verify_warnings"])
	}
	if got := readWritebackTags(t, path)["TITLE"]; len(got) != 1 || got[0] != "Old Song" {
		t.Fatalf("verified strict apply not written: %v", got)
	}
}

func TestTagWritebackWebUIPanelExposesEndpointsAndValidJS(t *testing.T) {
	application := newApp(t)
	home := getAuth(t, application, "/")
	if home.Code != http.StatusOK {
		t.Fatalf("home status=%d", home.Code)
	}
	script := getAuth(t, application, "/app.js")
	if script.Code != http.StatusOK {
		t.Fatalf("script status=%d", script.Code)
	}
	page := home.Body.String()
	if !strings.Contains(page, `src="/app.js"`) {
		t.Fatal("home page does not load /app.js")
	}
	combined := page + script.Body.String()
	for _, expected := range []string{
		"/v1/library/tag-writeback/preview",
		"/v1/library/tag-writeback/apply",
		"/v1/library/tag-writeback/runs",
		"/v1/library/tag-writeback/revert",
	} {
		if !strings.Contains(combined, expected) {
			t.Fatalf("tag writeback web UI missing %s", expected)
		}
	}
	for _, expected := range []string{"标签批量写回与撤销", "twb-strict", "legacy_suggestions", "strict_verify"} {
		if !strings.Contains(appJS, expected) {
			t.Fatalf("tag writeback web UI missing %s", expected)
		}
	}
	if node, err := exec.LookPath("node"); err == nil {
		cmd := exec.Command(node, "--check", "-")
		cmd.Stdin = strings.NewReader(appJS)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("web UI JavaScript failed syntax check: %v\n%s", err, out)
		}
	}
}

func TestTagWritebackBackendRejectsSymlinkTargetBeforeReadWrite(t *testing.T) {
	application := newApp(t)
	path := writeTagWritebackFLAC(t, application, "incoming/target.flac", map[string][]string{"TITLE": {"old song"}})
	link := filepath.Join(application.Dir, "incoming", "link.flac")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	backend := &tagWritebackBackend{app: application}
	if err := backend.verifyTarget(link); err == nil {
		t.Fatal("symlink target passed writeback verification")
	}
	if _, err := backend.ReadTags(link); err == nil {
		t.Fatal("symlink target was readable through writeback backend")
	}
	resolved, err := application.resolveLibraryPath(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.verifyTarget(resolved); err != nil {
		t.Fatalf("regular canonical target rejected: %v", err)
	}
}
