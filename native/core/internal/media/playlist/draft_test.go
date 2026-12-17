package playlist

import (
	"errors"
	"testing"
)

func TestBuildDeduplicatesAndSumsDurations(t *testing.T) {
	durations := map[string]float64{"a.flac": 100, "b.flac": 200.5}
	draft, err := Build("d1", "标题", "备注", []string{"a.flac", "b.flac", "a.flac", ""}, func(path string) (float64, bool) {
		seconds, ok := durations[path]
		return seconds, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	if draft.Count != 2 || draft.DurationSeconds != 300.5 || len(draft.Duplicates) != 1 || draft.Duplicates[0] != "a.flac" {
		t.Fatalf("unexpected draft: %+v", draft)
	}
}

func TestBuildRejectsUnavailable(t *testing.T) {
	_, err := Build("", "", "", []string{"ok.flac", "missing.flac"}, func(path string) (float64, bool) {
		if path == "ok.flac" {
			return 10, true
		}
		return 0, false
	})
	var unavailable *UnavailableError
	if !errors.As(err, &unavailable) || len(unavailable.Paths) != 1 || unavailable.Paths[0] != "missing.flac" {
		t.Fatalf("unexpected error: %v", err)
	}
}
