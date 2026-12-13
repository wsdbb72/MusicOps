package workflow

import (
	"strings"
	"testing"
)

func TestBoundDownloadRequestID(t *testing.T) {
	short := "download-job1-12345"
	if got := boundDownloadRequestID(short); got != short {
		t.Fatalf("got %q want %q", got, short)
	}
	long := "download-" + strings.Repeat("x", 200)
	h1 := boundDownloadRequestID(long)
	h2 := boundDownloadRequestID(long)
	if h1 != h2 || len(h1) > 128 || !strings.HasPrefix(h1, "dl-") {
		t.Fatalf("unexpected bounded id: %q", h1)
	}
}
