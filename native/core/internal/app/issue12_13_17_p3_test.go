package app

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestQualitySampleRateIgnoresBareNumbers(t *testing.T) {
	if rate := firstQualityRate("48 hours in tokyo flac"); rate != 0 {
		t.Fatalf("bare number should not match sample rate, got %d", rate)
	}
	if rate := firstQualityRate("summer 96 deluxe"); rate != 0 {
		t.Fatalf("bare number 96 should not match sample rate, got %d", rate)
	}
	if rate := firstQualityRate("24bit/96 flac"); rate != 96000 {
		t.Fatalf("expected 96000 for 24bit/96, got %d", rate)
	}
	if rate := firstQualityRate("24/192 lossless"); rate != 192000 {
		t.Fatalf("expected 192000 for 24/192, got %d", rate)
	}
	if rate := firstQualityRate("flac 48khz"); rate != 48000 {
		t.Fatalf("expected 48000 for 48khz, got %d", rate)
	}
}

func TestOptionalMediaFlagNonScalarIsUnknown(t *testing.T) {
	flags := map[string]any{
		"canUseToken": map[string]any{"nested": true},
		"empty":       "",
		"explicitNo":  "false",
	}
	if val, known := optionalMediaFlag(flags, "canUseToken"); val || known {
		t.Fatalf("non-scalar value should be unknown, got val=%v known=%v", val, known)
	}
	if val, known := optionalMediaFlag(flags, "empty"); val || known {
		t.Fatalf("empty string should be unknown, got val=%v known=%v", val, known)
	}
	if val, known := optionalMediaFlag(flags, "explicitNo"); val || !known {
		t.Fatalf("explicit false string should be known=true, val=false, got val=%v known=%v", val, known)
	}
}

func TestMillisFieldSupportsLongTracksAndDurationMillis(t *testing.T) {
	// 20 分钟 = 1,200,000 ms > 1,000,000
	if got := millisField(float64(1200000)); got != "1200" {
		t.Fatalf("millisField(1200000) = %q, want 1200", got)
	}
	if got := playlistDurationMillis("240"); got != 240000 {
		t.Fatalf("playlistDurationMillis(240) = %d, want 240000", got)
	}
}

func TestParseTablePlaylistStreamingLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString("title,artist\n")
	for i := 0; i < maxPlaylistTracks+2; i++ {
		b.WriteString("Song,Artist\n")
	}
	if _, _, err := parseTablePlaylist(b.String()); err == nil {
		t.Fatal("expected error when exceeding maxPlaylistTracks")
	}
}

func TestValidMBIDRejectsPathTraversal(t *testing.T) {
	if reValidMBID.MatchString("../../etc/passwd") {
		t.Fatal("path traversal must be rejected")
	}
	if !reValidMBID.MatchString("12345678-1234-1234-1234-1234567890ab") {
		t.Fatal("valid UUID must be accepted")
	}
	if !reValidMBID.MatchString("itunes-artist:123456") {
		t.Fatal("valid itunes artist id must be accepted")
	}
}

func TestPerformDuplicateScanCancelableWhileLockHeld(t *testing.T) {
	a := &App{}
	a.duplicateScanMu.Lock()
	defer a.duplicateScanMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	_, err := a.performDuplicateScan(ctx, nil)
	if err == nil {
		t.Fatal("expected context cancellation error while scan lock is held")
	}
}
