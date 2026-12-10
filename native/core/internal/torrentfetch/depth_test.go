package torrentfetch

import (
	"bytes"
	"strings"
	"testing"
)

func TestSkipOneRejectsDeepNesting(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("d4:info")
	for i := 0; i < 200; i++ {
		buf.WriteByte('l')
	}
	for i := 0; i < 200; i++ {
		buf.WriteByte('e')
	}
	buf.WriteByte('e')

	_, err := skipOne(buf.Bytes(), 0, 1)
	if err == nil || !strings.Contains(err.Error(), "too deep") {
		t.Fatalf("expected nesting too deep error, got %v", err)
	}
}
