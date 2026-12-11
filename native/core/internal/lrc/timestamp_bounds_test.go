package lrc

import "testing"

func TestParseRejectsWrappingMinuteCount(t *testing.T) {
	// 10^19 minutes would wrap (minutes*60+seconds)*1000 on int64.
	got, err := Parse("[99999999999999999999:00]huge\n[00:01.00]normal\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got.Lines) != 1 || got.Lines[0].Text != "normal" {
		t.Fatalf("wrapped timestamp line was kept: %+v", got.Lines)
	}
	if len(got.Malformed) != 1 {
		t.Fatalf("want one malformed timestamp, got %+v", got.Malformed)
	}
	for _, line := range got.Lines {
		if line.TimeMS < 0 {
			t.Fatalf("timestamp wrapped to a negative value: %d", line.TimeMS)
		}
	}
}

func TestParseKeepsLongButSaneMinutes(t *testing.T) {
	got, err := Parse("[999999:59.99]long\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got.Lines) != 1 || got.Lines[0].TimeMS <= 0 {
		t.Fatalf("sane long timestamp rejected: %+v %+v", got.Lines, got.Malformed)
	}
}
