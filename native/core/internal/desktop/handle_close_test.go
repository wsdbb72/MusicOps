package desktop

import (
	"os"
	"testing"
)

func TestCoreHandleCloseIdempotentAndClosesPipe(t *testing.T) {
	var nilHandle *CoreHandle
	if err := nilHandle.Close(); err != nil {
		t.Fatalf("nil CoreHandle.Close returned error: %v", err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	h := &CoreHandle{URL: "http://127.0.0.1:12345", PID: 1, StartedByUs: true, stdinW: w}
	if err := h.Close(); err != nil {
		t.Fatalf("first Close returned error: %v", err)
	}
	if h.stdinW != nil {
		t.Fatal("expected stdinW to be nil after Close")
	}
	if err := h.Close(); err != nil {
		t.Fatalf("second Close returned error: %v", err)
	}
	buf := make([]byte, 1)
	if n, err := r.Read(buf); n != 0 || err == nil {
		t.Fatalf("expected EOF on read end after Close, got n=%d err=%v", n, err)
	}
}
