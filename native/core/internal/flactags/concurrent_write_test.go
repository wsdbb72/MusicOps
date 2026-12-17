package flactags

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
)

func minimalWriteToFLAC() []byte {
	var raw bytes.Buffer
	raw.WriteString(flacMagic)
	streamInfo := make([]byte, streamInfoSize)
	streamInfo[0], streamInfo[1] = 0x10, 0x00
	streamInfo[2], streamInfo[3] = 0x10, 0x00
	streamInfo[10], streamInfo[11], streamInfo[12], streamInfo[13] = 0x0a, 0xc4, 0x42, 0xf0
	raw.Write([]byte{0x80 | blockStreamInfo, 0, 0, streamInfoSize})
	raw.Write(streamInfo)
	raw.Write(bytes.Repeat([]byte{0xff, 0xf8, 0x69, 0x0c}, 64))
	return raw.Bytes()
}

func TestWriteToFallsBackWhenHardLinkUnsupported(t *testing.T) {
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
		src := filepath.Join(dir, "src.flac")
		dst := filepath.Join(dir, "dst.flac")
		if err := os.WriteFile(src, minimalWriteToFLAC(), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte("existing"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := WriteTo(src, dst, Tags{Title: "x"}); err == nil {
			linkFile = previous
			t.Fatalf("fallback for %v overwrote existing destination", unsupported)
		}
		if got, _ := os.ReadFile(dst); string(got) != "existing" {
			linkFile = previous
			t.Fatalf("existing destination changed under %v: %q", unsupported, got)
		}
		if err := os.Remove(dst); err != nil {
			t.Fatal(err)
		}
		if err := WriteTo(src, dst, Tags{Title: "Copied"}); err != nil {
			linkFile = previous
			t.Fatalf("fallback WriteTo fresh dst under %v: %v", unsupported, err)
		}
		got, err := ReadFile(dst)
		if err != nil || got.Title != "Copied" {
			linkFile = previous
			t.Fatalf("fallback tags=%+v err=%v", got, err)
		}
		linkFile = previous
	}
}

func TestWriteToFallbackConcurrentNeverOverwrites(t *testing.T) {
	previous := linkFile
	linkFile = func(string, string) error { return syscall.ENOTSUP }
	defer func() { linkFile = previous }()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.flac")
	dst := filepath.Join(dir, "dst.flac")
	if err := os.WriteFile(src, minimalWriteToFLAC(), 0o600); err != nil {
		t.Fatal(err)
	}
	tags := []Tags{{Title: "one"}, {Title: "two"}}
	start := make(chan struct{})
	errs := make([]error, len(tags))
	var wg sync.WaitGroup
	for i := range tags {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = WriteTo(src, dst, tags[i])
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
		t.Fatalf("WriteTo fallback successes = %d, want 1 (errs=%v)", successes, errs)
	}
	got, err := ReadFile(dst)
	if err != nil || got.Title != tags[winner].Title {
		t.Fatalf("dst title = %q, want winner %q err=%v", got.Title, tags[winner].Title, err)
	}
}

func TestWriteToConcurrentDifferentTagsNeverOverwritesDestination(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.flac")
	dst := filepath.Join(dir, "dst.flac")
	if err := os.WriteFile(src, minimalWriteToFLAC(), 0o600); err != nil {
		t.Fatal(err)
	}
	tags := []Tags{{Title: "one"}, {Title: "two"}}
	start := make(chan struct{})
	errs := make([]error, len(tags))
	var wg sync.WaitGroup
	for i := range tags {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = WriteTo(src, dst, tags[i])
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
		t.Fatalf("WriteTo successes = %d, want 1 (errs=%v)", successes, errs)
	}
	got, err := ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != tags[winner].Title {
		t.Fatalf("dst title = %q, want winner %q", got.Title, tags[winner].Title)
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
