package ioprio

import (
	"sync"
	"testing"
)

func TestLowerBackgroundDoesNotFail(t *testing.T) {
	restore := LowerBackground()
	if restore == nil {
		t.Fatal("LowerBackground returned nil restore")
	}
	// restore 必须幂等，允许 defer 与显式调用同时存在。
	restore()
	restore()
}

func TestLowerBackgroundConcurrent(t *testing.T) {
	const goroutines = 16
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			restore := LowerBackground()
			if restore == nil {
				errs <- errNilRestore
				return
			}
			defer restore()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent LowerBackground failed: %v", err)
	}
}

var errNilRestore = restoreError("nil restore")

type restoreError string

func (e restoreError) Error() string { return string(e) }
