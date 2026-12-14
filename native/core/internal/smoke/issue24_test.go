package smoke

import (
	"path/filepath"
	"testing"
	"time"
)

func TestIssue24_16R13_RequireBundledFFmpegRefusesMissingToolsDir(t *testing.T) {
	emptyTools := filepath.Join(t.TempDir(), "tools")
	if err := checkFFmpegWithOptions(emptyTools, time.Second, true); err == nil {
		t.Fatal("expected requireBundled=true to fail when tools dir has no bundled ffmpeg/ffprobe")
	}
	if err := checkFFmpegWithOptions("", time.Second, true); err == nil {
		t.Fatal("expected requireBundled=true to fail when tools dir is empty")
	}
}
