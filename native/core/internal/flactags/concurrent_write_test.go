package flactags

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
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
