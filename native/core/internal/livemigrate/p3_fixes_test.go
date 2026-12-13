package livemigrate

import (
	"testing"
	"unicode/utf8"
)

func TestTrimPreservesUTF8Boundaries(t *testing.T) {
	raw := "周杰伦专辑名称测试很长的中文标题"
	got := trim(raw, 10)
	if !utf8.ValidString(got) {
		t.Fatalf("trim produced invalid UTF-8: %q", got)
	}
	if len(got) > 10 {
		t.Fatalf("trim exceeded byte limit: len=%d", len(got))
	}
	if got != "周杰伦" {
		t.Fatalf("trim(%q, 10) = %q, want 周杰伦", raw, got)
	}
}
