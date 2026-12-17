package lrc

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
)

func TestWriteSidecarFallsBackWhenHardLinkUnsupported(t *testing.T) {
	unsupportedErrors := []error{
		syscall.EPERM, syscall.ENOTSUP, syscall.ENOSYS, syscall.EXDEV,
		errors.ErrUnsupported, os.ErrPermission,
	}
	if runtime.GOOS == "windows" {
		unsupportedErrors = append(unsupportedErrors, syscall.Errno(1), syscall.Errno(50), syscall.Errno(5))
	}
	for _, unsupported := range unsupportedErrors {
		previous := linkFile
		linkFile = func(string, string) error { return unsupported }
		dir := t.TempDir()
		target := filepath.Join(dir, "song.lrc")
		first := "[00:01.00] one\n"
		second := "[00:02.00] two\n"
		if err := writeSidecarFile(target, first); err != nil {
			linkFile = previous
			t.Fatalf("fallback for %v failed: %v", unsupported, err)
		}
		if err := writeSidecarFile(target, first); err != nil {
			linkFile = previous
			t.Fatalf("identical fallback write for %v failed: %v", unsupported, err)
		}
		if err := writeSidecarFile(target, second); err == nil {
			linkFile = previous
			t.Fatalf("fallback for %v overwrote existing different sidecar", unsupported)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != first {
			linkFile = previous
			t.Fatalf("sidecar changed under %v: %q err=%v", unsupported, got, err)
		}
		matches, _ := filepath.Glob(filepath.Join(dir, ".lrc-*"))
		if len(matches) != 0 {
			linkFile = previous
			t.Fatalf("temp files remain under %v: %v", unsupported, matches)
		}
		linkFile = previous
	}
}

func TestWriteSidecarFallbackConcurrentDifferentContentNeverOverwrites(t *testing.T) {
	previous := linkFile
	linkFile = func(string, string) error { return syscall.ENOTSUP }
	defer func() { linkFile = previous }()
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
	if err != nil || string(got) != contents[winner] {
		t.Fatalf("sidecar content = %q, want winner %q err=%v", got, contents[winner], err)
	}
}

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

func TestLinkUnsupportedWindowsErrnosAreWindowsOnly(t *testing.T) {
	for _, code := range []syscall.Errno{1, 50, 5} {
		if !linkUnsupportedForOS(code, "windows") {
			t.Fatalf("windows errno %d should be treated as link unsupported", code)
		}
	}
	if runtime.GOOS != "windows" {
		for _, code := range []syscall.Errno{50, 5} {
			if linkUnsupportedForOS(code, runtime.GOOS) {
				t.Fatalf("posix errno %d must not be treated as link unsupported", code)
			}
		}
	}
}
