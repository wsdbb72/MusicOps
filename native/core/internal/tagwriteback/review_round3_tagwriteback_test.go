package tagwriteback

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

func TestNormalizeInputTagsPreservesDeletionAndSignsDescriptions(t *testing.T) {
	normalized := normalizeInputTags(map[string][]string{
		"lyrics":            {},
		"description":       {"专辑简介\n- Presented by : MusicOps\n（简介来源：wikipedia）"},
		"artistdescription": {"艺人简介"},
		"title":             {},
	})
	if vals, ok := normalized["LYRICS"]; !ok || len(vals) != 0 {
		t.Fatalf("empty LYRICS deletion was not preserved: ok=%v vals=%#v", ok, vals)
	}
	if vals, ok := normalized["TITLE"]; !ok || len(vals) != 0 {
		t.Fatalf("empty TITLE deletion was not preserved: ok=%v vals=%#v", ok, vals)
	}
	wantDesc := "专辑简介\n（简介来源：wikipedia）\n" + lrc.TextAttributionText
	if got := strings.Join(normalized["DESCRIPTION"], "\n"); got != wantDesc {
		t.Fatalf("DESCRIPTION = %q, want %q", got, wantDesc)
	}
	wantArtist := "艺人简介\n" + lrc.TextAttributionText
	if got := strings.Join(normalized["ARTISTDESCRIPTION"], "\n"); got != wantArtist {
		t.Fatalf("ARTISTDESCRIPTION = %q, want %q", got, wantArtist)
	}

	// Empty LYRICS deletion must require manual review via Preview.
	backend := newFakeBackend(map[string]map[string][]string{
		"/library/01.flac": {"TITLE": {"Song"}, "LYRICS": {"[00:01.00] line"}},
	})
	service := New(openTestEngine(t), backend)
	preview, err := service.Preview([]ChangeInput{{
		Path: "/library/01.flac",
		Tags: map[string][]string{"LYRICS": {}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if preview.NeedsReview != 1 || len(preview.Changes) != 1 || !strings.Contains(preview.Changes[0].Reason, "删除标签字段") {
		t.Fatalf("expected deletion review guard, got %+v", preview)
	}
}

func TestRecoverInterruptedActiveIndexAndContextCancel(t *testing.T) {
	engine := openTestEngine(t)
	service := New(engine, newFakeBackend(map[string]map[string][]string{}))
	now := time.Now().UTC()

	// Seed an indexed running run (via saveRun) and a terminal run.
	if err := service.saveRun(&Run{
		RunID: "twb_active_running", CreatedAt: now, Status: StatusRunning,
		Changes: []Change{{Path: "/library/01.flac", Status: ChangeWriting}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := service.saveRun(&Run{
		RunID: "twb_done", CreatedAt: now, Status: StatusApplied, FinishedAt: &now,
		Changes: []Change{{Path: "/library/02.flac", Status: ChangeApplied}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// Seed a legacy directly-written running run (no active index entry).
	legacyRaw, err := json.Marshal(&Run{
		RunID: "twb_legacy_running", CreatedAt: now, Status: StatusRunning,
		Changes: []Change{{Path: "/library/03.flac", Status: ChangePending}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.CompareAndSwap(nil, []dataengine.Mutation{{
		Key: runKey("twb_legacy_running"), Value: legacyRaw,
	}}); err != nil {
		t.Fatal(err)
	}

	// Cancelled context stops cleanly without hanging.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.RecoverInterruptedContext(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	count, err := service.RecoverInterrupted()
	if err != nil || count != 2 {
		t.Fatalf("recovered=%d err=%v, want 2", count, err)
	}
	for _, id := range []string{"twb_active_running", "twb_legacy_running"} {
		got, err := service.GetRun(id)
		if err != nil || got.Status != StatusInterrupted {
			t.Fatalf("run %s after recovery = %+v err=%v", id, got, err)
		}
	}
	// Active index key must be cleaned up.
	var activeFound bool
	if err := engine.View(func(v *dataengine.View) error {
		_, activeFound, err = v.Get(activeRunKey("twb_active_running"))
		return err
	}); err != nil || activeFound {
		t.Fatalf("active index key should be deleted: found=%v err=%v", activeFound, err)
	}
}
