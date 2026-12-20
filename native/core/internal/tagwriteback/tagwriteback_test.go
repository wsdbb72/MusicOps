package tagwriteback

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

type fakeBackend struct {
	mu              sync.Mutex
	files           map[string]map[string][]string
	writes          []string
	invalidated     []string
	restoreFailures int
	writeHook       func(path string)
}

func newFakeBackend(files map[string]map[string][]string) *fakeBackend {
	return &fakeBackend{files: files}
}

func (f *fakeBackend) ResolvePath(raw string) (string, error) {
	if !strings.HasPrefix(raw, "/library/") || strings.Contains(raw, "..") {
		return "", errors.New("path is outside the library")
	}
	return raw, nil
}

func (f *fakeBackend) ReadTags(path string) (map[string][]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tags, ok := f.files[path]
	if !ok {
		return nil, errors.New("file missing")
	}
	return cloneTagMap(tags), nil
}

func (f *fakeBackend) WriteTags(path string, updates map[string][]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeHook != nil {
		f.writeHook(path)
	}
	tags, ok := f.files[path]
	if !ok {
		return errors.New("file missing")
	}
	for key, values := range updates {
		if len(values) == 0 {
			delete(tags, key)
		} else {
			tags[key] = append([]string(nil), values...)
		}
	}
	f.writes = append(f.writes, path)
	return nil
}

func (f *fakeBackend) RestoreTags(path string, before map[string][]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.restoreFailures > 0 {
		f.restoreFailures--
		return errors.New("injected restore failure")
	}
	if _, ok := f.files[path]; !ok {
		return errors.New("file missing")
	}
	f.files[path] = cloneTagMap(before)
	f.writes = append(f.writes, path)
	return nil
}

func (f *fakeBackend) InvalidateScanCache(paths ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidated = append(f.invalidated, paths...)
}

func (f *fakeBackend) tags(path string) map[string][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneTagMap(f.files[path])
}

func openTestEngine(t *testing.T) *dataengine.Engine {
	t.Helper()
	engine, err := dataengine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	return engine
}

func TestPreviewVerifiesQuotesLegacyAndVersionGuards(t *testing.T) {
	legacy, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("王菲"))
	if err != nil {
		t.Fatal(err)
	}
	backend := newFakeBackend(map[string]map[string][]string{
		"/library/01.flac":     {"TITLE": {"old song"}, "ARTIST": {"artist"}},
		"/library/02.flac":     {"TITLE": {"safe"}},
		"/library/legacy.flac": {"TITLE": {string(legacy)}},
	})
	service := New(openTestEngine(t), backend)

	result, err := service.Preview([]ChangeInput{
		{Path: "/library/01.flac", Tags: map[string][]string{"TITLE": {"Old Song"}}, Quote: "old song"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Ready != 1 || result.NeedsReview != 0 || !result.Changes[0].Verified || result.Changes[0].NeedsReview {
		t.Fatalf("verified preview = %+v", result)
	}

	result, err = service.Preview([]ChangeInput{
		{Path: "/library/legacy.flac", Tags: map[string][]string{"TITLE": {"王菲"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Ready != 1 || !result.Changes[0].Verified {
		t.Fatalf("legacy decoded preview = %+v", result)
	}

	unverified, err := service.Preview([]ChangeInput{
		{Path: "/library/02.flac", Tags: map[string][]string{"TITLE": {"Invented Title"}}, Quote: "Invented Title"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if unverified.NeedsReview != 1 || unverified.Changes[0].Verified || !unverified.Changes[0].NeedsReview || unverified.Changes[0].Reason == "" {
		t.Fatalf("unverified preview = %+v", unverified)
	}

	version, err := service.Preview([]ChangeInput{
		{Path: "/library/02.flac", Tags: map[string][]string{"TITLE": {"Safe (Live)"}}, Quote: "safe"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if version.NeedsReview != 1 || !strings.Contains(version.Changes[0].Reason, "version_conflict") {
		t.Fatalf("version conflict preview = %+v", version)
	}

	if _, err := service.Preview([]ChangeInput{
		{Path: "../outside.flac", Tags: map[string][]string{"TITLE": {"x"}}},
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("outside path error = %v", err)
	}
}

func TestApplySkipsUnverifiedAndAllowUnverifiedWrites(t *testing.T) {
	backend := newFakeBackend(map[string]map[string][]string{
		"/library/01.flac": {"TITLE": {"old song"}},
	})
	engine := openTestEngine(t)
	service := New(engine, backend)

	run, err := service.Apply([]ChangeInput{
		{Path: "/library/01.flac", Tags: map[string][]string{"TITLE": {"Completely New"}}},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusFailed || len(run.Changes) != 1 || run.Changes[0].Status != ChangeSkipped {
		t.Fatalf("default apply should skip unverified: %+v", run)
	}
	if got := backend.tags("/library/01.flac")["TITLE"]; len(got) != 1 || got[0] != "old song" {
		t.Fatalf("unverified write changed tags: %v", got)
	}
	if len(backend.writes) != 0 {
		t.Fatalf("unverified write touched backend: %v", backend.writes)
	}

	forced, err := service.Apply([]ChangeInput{
		{Path: "/library/01.flac", Tags: map[string][]string{"TITLE": {"Completely New"}}},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if forced.Status != StatusApplied || forced.Changes[0].Status != ChangeApplied || !forced.AllowUnverified {
		t.Fatalf("allow_unverified apply = %+v", forced)
	}
	if got := backend.tags("/library/01.flac")["TITLE"]; len(got) != 1 || got[0] != "Completely New" {
		t.Fatalf("allowed write did not land: %v", got)
	}
	if len(backend.invalidated) == 0 || backend.invalidated[0] != "/library/01.flac" {
		t.Fatalf("scan cache not invalidated after write: %v", backend.invalidated)
	}
	runs, err := service.Runs()
	if err != nil || len(runs) != 2 {
		t.Fatalf("persisted runs = %+v err=%v", runs, err)
	}
}

func TestApplyBatchAndRevertRestoresBeforeSnapshot(t *testing.T) {
	backend := newFakeBackend(map[string]map[string][]string{
		"/library/01.flac": {"TITLE": {"old song"}, "ARTIST": {"artist"}},
		"/library/02.flac": {"TITLE": {"second song"}, "ALBUM": {"old album"}},
	})
	service := New(openTestEngine(t), backend)
	run, err := service.Apply([]ChangeInput{
		{Path: "/library/01.flac", Tags: map[string][]string{"TITLE": {"Old Song"}}},
		{Path: "/library/02.flac", Tags: map[string][]string{"TITLE": {"Second Song"}, "ALBUM": {"Old Album"}}},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusApplied || len(run.Changes) != 2 {
		t.Fatalf("batch apply = %+v", run)
	}
	for _, change := range run.Changes {
		if change.Status != ChangeApplied || !change.Verified || change.NeedsReview {
			t.Fatalf("change = %+v", change)
		}
		if len(change.Before) == 0 || len(change.After) == 0 {
			t.Fatalf("missing snapshots: %+v", change)
		}
	}
	if got := backend.tags("/library/02.flac")["ALBUM"]; len(got) != 1 || got[0] != "Old Album" {
		t.Fatalf("second file not written: %v", got)
	}

	reverted, err := service.Revert(run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if reverted.Status != StatusReverted || reverted.RevertedAt == nil {
		t.Fatalf("revert run = %+v", reverted)
	}
	for _, change := range reverted.Changes {
		if change.Status != ChangeReverted {
			t.Fatalf("revert change = %+v", change)
		}
	}
	if got := backend.tags("/library/01.flac"); got["TITLE"][0] != "old song" || got["ARTIST"][0] != "artist" {
		t.Fatalf("first file not restored: %v", got)
	}
	if got := backend.tags("/library/02.flac"); got["TITLE"][0] != "second song" || got["ALBUM"][0] != "old album" {
		t.Fatalf("second file not restored: %v", got)
	}
	stored, err := service.GetRun(run.RunID)
	if err != nil || stored.Status != StatusReverted {
		t.Fatalf("persisted revert = %+v err=%v", stored, err)
	}
	// 重复撤销是幂等的，不再写文件。
	writesBefore := len(backend.writes)
	again, err := service.Revert(run.RunID)
	if err != nil || again.Status != StatusReverted || len(backend.writes) != writesBefore {
		t.Fatalf("second revert = %+v err=%v writes=%v", again, err, backend.writes)
	}
	if _, err := service.Revert("missing-run"); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("missing run error = %v", err)
	}
	if _, err := service.Revert("../bad"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid run id error = %v", err)
	}
}

func TestRecoverInterruptedMarksOnlyRunningRuns(t *testing.T) {
	engine := openTestEngine(t)
	service := New(engine, newFakeBackend(map[string]map[string][]string{}))
	now := time.Now().UTC()
	running := &Run{
		RunID: "twb_running", CreatedAt: now, Status: StatusRunning,
		Changes: []Change{{Path: "/library/01.flac", Status: ChangePending}},
	}
	applied := &Run{
		RunID: "twb_applied", CreatedAt: now, Status: StatusApplied, FinishedAt: &now,
		Changes: []Change{{Path: "/library/02.flac", Status: ChangeApplied}},
	}
	if err := service.saveRun(running, nil); err != nil {
		t.Fatal(err)
	}
	if err := service.saveRun(applied, nil); err != nil {
		t.Fatal(err)
	}
	restarted := New(engine, nil)
	count, err := restarted.RecoverInterrupted()
	if err != nil || count != 1 {
		t.Fatalf("recovered=%d err=%v", count, err)
	}
	got, err := restarted.GetRun("twb_running")
	if err != nil || got.Status != StatusInterrupted || got.Changes[0].Status != ChangeInterrupted || got.FinishedAt == nil {
		t.Fatalf("running run after recovery = %+v err=%v", got, err)
	}
	untouched, err := restarted.GetRun("twb_applied")
	if err != nil || untouched.Status != StatusApplied || untouched.Changes[0].Status != ChangeApplied {
		t.Fatalf("applied run changed during recovery: %+v err=%v", untouched, err)
	}
	again, err := restarted.RecoverInterrupted()
	if err != nil || again != 0 {
		t.Fatalf("idempotent recovery=%d err=%v", again, err)
	}
}

func TestConcurrentApplyLedgerIsSerialized(t *testing.T) {
	files := map[string]map[string][]string{}
	for i := 0; i < 8; i++ {
		files[fmt.Sprintf("/library/%02d.flac", i)] = map[string][]string{"TITLE": {"old song"}}
	}
	backend := newFakeBackend(files)
	service := New(openTestEngine(t), backend)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			path := fmt.Sprintf("/library/%02d.flac", i)
			run, err := service.Apply([]ChangeInput{{Path: path, Tags: map[string][]string{"TITLE": {"Old Song"}}}}, false)
			if err != nil {
				t.Errorf("apply %s: %v", path, err)
				return
			}
			if run.Status != StatusApplied {
				t.Errorf("run %s status=%s", path, run.Status)
			}
		}(i)
	}
	wg.Wait()
	runs, err := service.Runs()
	if err != nil || len(runs) != 8 {
		t.Fatalf("runs=%d err=%v", len(runs), err)
	}
}

func readPersistedRun(t *testing.T, engine *dataengine.Engine, runID string) *Run {
	t.Helper()
	var raw []byte
	var found bool
	if err := engine.View(func(v *dataengine.View) error {
		var err error
		raw, found, err = v.Get(runKey(runID))
		return err
	}); err != nil || !found {
		t.Fatalf("read persisted run %s found=%v err=%v", runID, found, err)
	}
	var run Run
	if err := json.Unmarshal(raw, &run); err != nil {
		t.Fatal(err)
	}
	return &run
}

func TestApplyPersistsWritingBeforeWrite(t *testing.T) {
	backend := newFakeBackend(map[string]map[string][]string{
		"/library/01.flac": {"TITLE": {"old song"}},
	})
	engine := openTestEngine(t)
	service := New(engine, backend)
	sawWriting := false
	backend.writeHook = func(path string) {
		runs, err := service.Runs()
		if err != nil || len(runs) != 1 {
			t.Errorf("runs during write = %+v err=%v", runs, err)
			return
		}
		run := readPersistedRun(t, engine, runs[0].RunID)
		if path != "/library/01.flac" || run.Status != StatusRunning || len(run.Changes) != 1 {
			t.Errorf("ledger during write = %+v path=%s", run, path)
			return
		}
		change := run.Changes[0]
		if change.Status != ChangeWriting || len(change.Before) == 0 || len(change.After) == 0 {
			t.Errorf("change was not persisted as writing with snapshots before write: %+v", change)
			return
		}
		sawWriting = true
	}
	run, err := service.Apply([]ChangeInput{
		{Path: "/library/01.flac", Tags: map[string][]string{"TITLE": {"Old Song"}}},
	}, false)
	if err != nil || run.Status != StatusApplied {
		t.Fatalf("apply = %+v err=%v", run, err)
	}
	if !sawWriting {
		t.Fatal("write hook did not observe persisted writing state")
	}
}

func TestRevertRetriesFailedChangeBeforeMarkingReverted(t *testing.T) {
	backend := newFakeBackend(map[string]map[string][]string{
		"/library/01.flac": {"TITLE": {"old song"}},
	})
	service := New(openTestEngine(t), backend)
	run, err := service.Apply([]ChangeInput{
		{Path: "/library/01.flac", Tags: map[string][]string{"TITLE": {"Old Song"}}},
	}, false)
	if err != nil || run.Status != StatusApplied {
		t.Fatalf("apply = %+v err=%v", run, err)
	}
	backend.restoreFailures = 1
	first, err := service.Revert(run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != StatusPartial || len(first.Changes) != 1 || first.Changes[0].Status != ChangeRevertFailed || first.Changes[0].Error == "" {
		t.Fatalf("first failed revert = %+v", first)
	}
	if got := backend.tags("/library/01.flac")["TITLE"]; len(got) != 1 || got[0] != "Old Song" {
		t.Fatalf("failed revert changed tags: %v", got)
	}
	second, err := service.Revert(run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != StatusReverted || second.Changes[0].Status != ChangeReverted {
		t.Fatalf("second revert should retry revert_failed: %+v", second)
	}
	if got := backend.tags("/library/01.flac")["TITLE"]; len(got) != 1 || got[0] != "old song" {
		t.Fatalf("retry revert did not restore tags: %v", got)
	}
}

func TestRecoverInterruptedWritingReconcilesCurrentTags(t *testing.T) {
	engine := openTestEngine(t)
	backend := newFakeBackend(map[string]map[string][]string{
		"/library/written.flac":   {"TITLE": {"new title"}},
		"/library/untouched.flac": {"TITLE": {"old title"}},
	})
	service := New(engine, backend)
	now := time.Now().UTC()
	seeded := &Run{
		RunID: "twb_writing", CreatedAt: now, Status: StatusRunning,
		Changes: []Change{
			{Path: "/library/written.flac", Before: map[string][]string{"TITLE": {"old title"}}, After: map[string][]string{"TITLE": {"new title"}}, Status: ChangeWriting},
			{Path: "/library/untouched.flac", Before: map[string][]string{"TITLE": {"old title"}}, After: map[string][]string{"TITLE": {"new title"}}, Status: ChangeWriting},
		},
	}
	if err := service.saveRun(seeded, nil); err != nil {
		t.Fatal(err)
	}
	restarted := New(engine, backend)
	count, err := restarted.RecoverInterrupted()
	if err != nil || count != 1 {
		t.Fatalf("recover count=%d err=%v", count, err)
	}
	recovered, err := restarted.GetRun("twb_writing")
	if err != nil || recovered.Status != StatusInterrupted {
		t.Fatalf("recovered = %+v err=%v", recovered, err)
	}
	for _, change := range recovered.Changes {
		if change.Status != ChangeInterrupted {
			t.Fatalf("writing change not marked interrupted: %+v", change)
		}
	}
	reverted, err := restarted.Revert("twb_writing")
	if err != nil || reverted.Status != StatusReverted {
		t.Fatalf("revert interrupted run = %+v err=%v", reverted, err)
	}
	for _, change := range reverted.Changes {
		if change.Status != ChangeReverted {
			t.Fatalf("interrupted change not reconciled/reverted: %+v", change)
		}
	}
	if got := backend.tags("/library/written.flac")["TITLE"]; len(got) != 1 || got[0] != "old title" {
		t.Fatalf("written interrupted file not restored: %v", got)
	}
	if got := backend.tags("/library/untouched.flac")["TITLE"]; len(got) != 1 || got[0] != "old title" {
		t.Fatalf("untouched interrupted file changed: %v", got)
	}
	if len(backend.writes) != 1 || backend.writes[0] != "/library/written.flac" {
		t.Fatalf("untouched file should not be rewritten during reconcile: %v", backend.writes)
	}
}

func TestRevertConflictRequiresForce(t *testing.T) {
	backend := newFakeBackend(map[string]map[string][]string{
		"/library/01.flac": {"TITLE": {"old song"}},
	})
	service := New(openTestEngine(t), backend)
	run, err := service.Apply([]ChangeInput{
		{Path: "/library/01.flac", Tags: map[string][]string{"TITLE": {"Old Song"}}},
	}, false)
	if err != nil || run.Status != StatusApplied {
		t.Fatalf("apply = %+v err=%v", run, err)
	}
	if err := backend.WriteTags("/library/01.flac", map[string][]string{"TITLE": {"External Edit"}}); err != nil {
		t.Fatal(err)
	}
	conflict, err := service.Revert(run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if conflict.Status != StatusPartial || conflict.Changes[0].Status != ChangeRevertFailed ||
		!strings.Contains(conflict.Changes[0].Error, "revert conflict") {
		t.Fatalf("external modification was not reported as conflict: %+v", conflict)
	}
	if got := backend.tags("/library/01.flac")["TITLE"]; len(got) != 1 || got[0] != "External Edit" {
		t.Fatalf("conflict revert overwrote external tags: %v", got)
	}
	forced, err := service.RevertWithOptions(run.RunID, true)
	if err != nil || forced.Status != StatusReverted || forced.Changes[0].Status != ChangeReverted {
		t.Fatalf("forced revert = %+v err=%v", forced, err)
	}
	if got := backend.tags("/library/01.flac")["TITLE"]; len(got) != 1 || got[0] != "old song" {
		t.Fatalf("forced revert did not restore before tags: %v", got)
	}
}
