//go:build !windows

package parser

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestParseCueDocumentRejectsNonRegularReference(t *testing.T) {
	temporaryDirectory := t.TempDir()
	pipePath := filepath.Join(temporaryDirectory, "audio.flac")
	if err := syscall.Mkfifo(pipePath, 0o600); err != nil {
		t.Fatalf("create FIFO reference: %v", err)
	}
	path := filepath.Join(temporaryDirectory, "album.cue")
	content := "FILE \"audio.flac\" FLAC\nTRACK 01 AUDIO\nINDEX 01 00:00:00\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write FIFO-reference CUE: %v", err)
	}

	document, err := ParseCueDocument(path, AudioDuration)
	if err != nil {
		t.Fatalf("non-regular reference should be diagnosed, not fail syntax parsing: %v", err)
	}
	if len(document.Files) != 1 || document.Files[0].Status != "unsafe" || len(document.Tracks) != 1 || document.Tracks[0].ReferenceStatus != "unsafe" {
		t.Fatalf("non-regular FILE reference was accepted: %+v", document)
	}
	if len(document.Diagnostics) == 0 || !strings.Contains(document.Diagnostics[0], "not a regular file") {
		t.Fatalf("non-regular FILE diagnostic was lost: %+v", document.Diagnostics)
	}
}
