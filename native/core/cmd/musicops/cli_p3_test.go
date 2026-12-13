package main

import (
	"encoding/json"
	"testing"
)

func TestParseTimeoutSecondsRejectsOverflowAndZero(t *testing.T) {
	if _, err := parseTimeoutSeconds(1e20, true); err == nil {
		t.Fatal("expected huge timeout to be rejected instead of overflowing")
	}
	if _, err := parseTimeoutSeconds(0, false); err == nil {
		t.Fatal("expected zero timeout to be rejected when allowZero=false")
	}
	if dur, err := parseTimeoutSeconds(0, true); err != nil || dur != 0 {
		t.Fatalf("expected 0 allowed when allowZero=true, got dur=%v err=%v", dur, err)
	}
	if dur, err := parseTimeoutSeconds(5, false); err != nil || dur.Seconds() != 5 {
		t.Fatalf("expected 5s, got dur=%v err=%v", dur, err)
	}
}

func TestExtractJobID(t *testing.T) {
	if got := extractJobID(json.RawMessage(`{"ok":true,"job":{"id":"job-1"}}`)); got != "job-1" {
		t.Fatalf("expected job-1, got %q", got)
	}
	if got := extractJobID(json.RawMessage(`{"ok":true,"job_id":"job-2"}`)); got != "job-2" {
		t.Fatalf("expected job-2, got %q", got)
	}
}
