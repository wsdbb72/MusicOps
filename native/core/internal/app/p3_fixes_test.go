package app

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestEngineIDFieldFloat64UpperBound(t *testing.T) {
	if got := engineIDField(float64(uint64(1) << 63)); got != "" {
		t.Fatalf("expected 2^63 float64 to be rejected, got %q", got)
	}
	if got := engineIDField(math.NaN()); got != "" {
		t.Fatalf("expected NaN to be rejected, got %q", got)
	}
	if got := engineIDField(math.Inf(1)); got != "" {
		t.Fatalf("expected +Inf to be rejected, got %q", got)
	}
	if got := engineIDField(float64(12345)); got != "12345" {
		t.Fatalf("expected 12345, got %q", got)
	}
}

func TestRecheckDelayHandlesNaNAndInf(t *testing.T) {
	for _, raw := range []string{"NaN", "nan", "+Inf", "-Inf", "Inf"} {
		if got := recheckDelay(raw); got != 60*time.Second {
			t.Fatalf("recheckDelay(%q) = %v, want 60s", raw, got)
		}
	}
	if got := recheckDelay("120"); got != 120*time.Second {
		t.Fatalf("recheckDelay(120) = %v, want 120s", got)
	}
}

func TestDownloadFailureRecoveryRequestIDBounded(t *testing.T) {
	shortID := "job-123"
	if got := downloadFailureRecoveryRequestID(shortID); got != "download-infra-fallback-job-123" {
		t.Fatalf("short job id should keep compatible prefix, got %q", got)
	}
	longID := strings.Repeat("a", 200)
	got1 := downloadFailureRecoveryRequestID(longID)
	got2 := downloadFailureRecoveryRequestID(longID)
	if len(got1) > 128 {
		t.Fatalf("long request id exceeded 128 bytes: len=%d", len(got1))
	}
	if got1 != got2 {
		t.Fatalf("request id must be deterministic: %q vs %q", got1, got2)
	}
}

func TestAPEMetadataUTF8SafeTruncation(t *testing.T) {
	// 构造超过 4096 字节的中文字符串，确认截断后仍是合法 UTF-8 且不超过 4096 字节。
	longCN := strings.Repeat("音", 1500) // 4500 bytes
	got := truncateUTF8Bytes(longCN, 4096)
	if len(got) > 4096 {
		t.Fatalf("truncated length %d > 4096", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncated string is not valid UTF-8")
	}
}

func TestWAVStreamInfoWithLeadingJUNKChunk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "with_junk.wav")

	var buf []byte
	buf = append(buf, []byte("RIFF")...)
	buf = append(buf, 0, 0, 0, 0) // placeholder size
	buf = append(buf, []byte("WAVE")...)

	// 前置 JUNK 块（奇数长度 5 字节，测试 RIFF 偶字节对齐填充）
	junk := []byte("hello")
	buf = append(buf, []byte("JUNK")...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(junk)))
	buf = append(buf, junk...)
	buf = append(buf, 0) // padding byte

	// fmt 块：PCM, 2ch, 96000Hz, 24bit
	fmtChunk := make([]byte, 16)
	binary.LittleEndian.PutUint16(fmtChunk[0:2], 1)
	binary.LittleEndian.PutUint16(fmtChunk[2:4], 2)
	binary.LittleEndian.PutUint32(fmtChunk[4:8], 96000)
	binary.LittleEndian.PutUint32(fmtChunk[8:12], 96000*2*3)
	binary.LittleEndian.PutUint16(fmtChunk[12:14], 6)
	binary.LittleEndian.PutUint16(fmtChunk[14:16], 24)
	buf = append(buf, []byte("fmt ")...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(fmtChunk)))
	buf = append(buf, fmtChunk...)

	// 回填 RIFF 大小
	binary.LittleEndian.PutUint32(buf[4:8], uint32(len(buf)-8))

	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	rate, ch, bits, err := wavStreamInfo(path)
	if err != nil {
		t.Fatalf("wavStreamInfo failed: %v", err)
	}
	if rate != 96000 || ch != 2 || bits != 24 {
		t.Fatalf("got rate=%d ch=%d bits=%d, want 96000/2/24", rate, ch, bits)
	}
}

func TestLyricsBackfillFailureCapAndContextCancel(t *testing.T) {
	var report lyricsBackfillReport
	for i := 0; i < lyricsBackfillMaxFailed+25; i++ {
		report.recordFailure("err")
	}
	if report.FailedCount != lyricsBackfillMaxFailed+25 {
		t.Fatalf("FailedCount = %d, want %d", report.FailedCount, lyricsBackfillMaxFailed+25)
	}
	if len(report.Failed) != lyricsBackfillMaxFailed {
		t.Fatalf("len(Failed) = %d, want %d", len(report.Failed), lyricsBackfillMaxFailed)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.flac"), []byte("not-a-flac"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var a App
	lyricsBackfill.mu.Lock()
	lyricsBackfill.report = lyricsBackfillReport{}
	lyricsBackfill.mu.Unlock()

	a.backfillLyricsSidecars(ctx, dir, true)
	_, snap := lyricsBackfill.snapshot()
	if snap.Error == "" {
		t.Fatal("expected cancelled context to be recorded in report.Error")
	}
	if snap.Scanned != 0 {
		t.Fatalf("expected 0 scanned when ctx already cancelled, got %d", snap.Scanned)
	}
}
