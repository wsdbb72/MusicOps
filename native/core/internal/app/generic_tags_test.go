package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenericFFmpegMetadataArgsUseStandardContainerKeys(t *testing.T) {
	updates := map[string][]string{
		"ALBUMARTIST": {"Various Artists"},
		"TRACKNUMBER": {"3"},
		"DISCNUMBER":  {"2"},
		"DATE":        {"2026"},
		"GENRE":       {"Pop"},
		"TITLE":       {"Song"},
		"ARTIST":      {"Artist A", "Artist B"},
		"ALBUM":       {"Album"},
	}
	for _, ext := range []string{".mp3", ".m4a"} {
		path := filepath.Join("/music", "song"+ext)
		tempPath := filepath.Join("/music", ".tmp"+ext)
		args := genericFFmpegMetadataArgs(path, tempPath, updates)
		metadata := map[string]string{}
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-metadata" {
				key, value, _ := strings.Cut(args[i+1], "=")
				metadata[key] = value
			}
		}
		if metadata["album_artist"] != "Various Artists" || metadata["track"] != "3" || metadata["disc"] != "2" {
			t.Fatalf("%s metadata=%v", ext, metadata)
		}
		if metadata["date"] != "2026" || metadata["genre"] != "Pop" || metadata["title"] != "Song" || metadata["album"] != "Album" {
			t.Fatalf("%s metadata=%v", ext, metadata)
		}
		for _, nonStandard := range []string{"albumartist", "tracknumber", "discnumber"} {
			if _, present := metadata[nonStandard]; present {
				t.Fatalf("%s wrote non-standard key %q: %v", ext, nonStandard, metadata)
			}
		}
		hasMP3Flags := strings.Contains(strings.Join(args, " "), "-id3v2_version 3")
		if ext == ".mp3" && !hasMP3Flags {
			t.Fatalf("mp3 args missing id3v2 flags: %v", args)
		}
		if ext == ".m4a" && hasMP3Flags {
			t.Fatalf("m4a args unexpectedly have id3v2 flags: %v", args)
		}
		if args[len(args)-1] != tempPath {
			t.Fatalf("output temp path is not last: %v", args)
		}
	}
}

func TestWriteGenericTagsRefusesHardlinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song.mp3")
	original := []byte("placeholder audio bytes")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	alias := path + ".alias"
	if err := os.Link(path, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if _, err := writeGenericTags(context.Background(), path, map[string][]string{"TITLE": {"New"}}); err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Fatalf("writeGenericTags on hardlink err=%v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(original) {
		t.Fatalf("hardlinked file changed: %q err=%v", after, err)
	}
}
