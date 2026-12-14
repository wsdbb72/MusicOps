package rpc

import (
	"net/http"
	"testing"
)

func TestIssue24_16R23_CheckpointIdempotentReplay(t *testing.T) {
	h := fixture(t)

	req := Request{
		Operation: "checkpoint",
		Params:    params(map[string]any{"checkpoint_id": "ckpt-idempotent-1"}),
	}
	code1, body1 := call(t, h, req)
	if code1 != http.StatusOK {
		t.Fatalf("first checkpoint failed: status=%d body=%v", code1, body1)
	}
	code2, body2 := call(t, h, req)
	if code2 != http.StatusOK {
		t.Fatalf("replayed checkpoint should be idempotent 200, got status=%d body=%v", code2, body2)
	}
}
