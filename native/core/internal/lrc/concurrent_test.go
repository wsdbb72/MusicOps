package lrc

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestWriteSidecarConcurrentDifferentContentNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "song.lrc")
	contents := []string{"[00:01.00] one\n", "[00:02.00] two\n"}
	start := make(chan struct{})
	errs := make([]error, len(contents))
	var wg sync.WaitGroup
	for i := range contents {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = writeSidecarFile(target, contents[i])
		}()
	}
	close(start)
	wg.Wait()
	successes := 0
	winner := -1
	for i, err := range errs {
		if err == nil {
			successes++
			winner = i
		}
	}
	if successes != 1 {
		t.Fatalf("successes = %d, want 1 (errs=%v)", successes, errs)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != contents[winner] {
		t.Fatalf("sidecar content = %q, want winner %q", got, contents[winner])
	}
}
