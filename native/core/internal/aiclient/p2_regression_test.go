package aiclient

import (
	"bytes"
	"errors"
	"testing"
)

func TestReadBoundedAIResponseRejectsOversizedBody(t *testing.T) {
	oversized := bytes.Repeat([]byte("a"), maxAIResponseBytes+1)
	if _, err := readBoundedAIResponse(bytes.NewReader(oversized)); !errors.Is(err, ErrContract) {
		t.Fatalf("err = %v, want ErrContract for oversized response", err)
	}

	okBody := bytes.Repeat([]byte("b"), 1024)
	got, err := readBoundedAIResponse(bytes.NewReader(okBody))
	if err != nil || !bytes.Equal(got, okBody) {
		t.Fatalf("bounded read failed for normal body: len=%d err=%v", len(got), err)
	}
}
