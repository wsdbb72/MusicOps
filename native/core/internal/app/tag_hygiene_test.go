package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

func TestIsGarbageTagValue(t *testing.T) {
	garbageCases := []struct {
		field string
		value string
	}{
		{"TITLE", ""},
		{"TITLE", "   "},
		{"ARTIST", "[Unknown Artist]"},
		{"ARTIST", "[unknown]"},
		{"ALBUM", "[Unknown Album]"},
		{"ARTIST", "???"},
		{"ARTIST", "?????????"},
		{"ALBUM", "??? - ?????? I (2015)"},
		{"ALBUMARTIST", "郑秀文 - LOVE IS...+钟无艳 • ???"},
		{"ALBUM", "..."},
		{"ARTIST", "……"},
		{"ALBUM", "---"},
	}
	for _, tc := range garbageCases {
		if !isGarbageTagValue(tc.field, tc.value) {
			t.Errorf("expected garbage for %s=%q", tc.field, tc.value)
		}
	}

	validCases := []struct {
		field string
		value string
	}{
		{"ALBUM", "？"},
		{"ALBUM", "?"},
		{"TITLE", "..."},
		{"TITLE", "……"},
		{"TITLE", "20?? 年 长岛 黄昏"},
		{"ALBUM", "I am..."},
		{"ALBUM", "18..."},
		{"ARTIST", "陈一发儿"},
		{"TITLE", "Gentlewomen"},
	}
	for _, tc := range validCases {
		if isGarbageTagValue(tc.field, tc.value) {
			t.Errorf("expected valid for %s=%q", tc.field, tc.value)
		}
	}
}

func TestPlanTagWriteReplacesGarbageAndRefusesGarbageCatalogValues(t *testing.T) {
	current := &flactags.Tags{
		Raw: map[string][]string{
			"ARTIST":      {"[Unknown Artist]"},
			"ALBUM":       {"[Unknown Album]"},
			"ALBUMARTIST": {"???"},
			"TITLE":       {"真实曲名"},
		},
	}
	desired := map[string][]string{
		"ARTIST":      {"江美琪"},
		"ALBUM":       {"悄悄话"},
		"ALBUMARTIST": {"[unknown]"},
		"TITLE":       {"目录改名"},
	}
	updates, completion := planTagWrite(current, desired, false)
	if len(updates["ARTIST"]) != 1 || updates["ARTIST"][0] != "江美琪" {
		t.Fatalf("expected garbage ARTIST to be replaced, got %+v", updates)
	}
	if len(updates["ALBUM"]) != 1 || updates["ALBUM"][0] != "悄悄话" {
		t.Fatalf("expected garbage ALBUM to be replaced, got %+v", updates)
	}
	if _, exists := updates["ALBUMARTIST"]; exists {
		t.Fatalf("must not write garbage catalog value into ALBUMARTIST: %+v", updates["ALBUMARTIST"])
	}
	if _, exists := updates["TITLE"]; exists {
		t.Fatalf("must preserve valid TITLE when overwrite=false, got %+v", updates["TITLE"])
	}
	if len(completion.Kept) != 1 || completion.Kept[0].Field != "title" {
		t.Fatalf("expected valid TITLE conflict to remain kept, got %+v", completion.Kept)
	}
}

func TestGenericFieldEmptyChecksRawDiskTags(t *testing.T) {
	info := genericAudioInfo{
		Title:  "从路径推断的曲名",
		Artist: "从路径推断的歌手",
		Album:  "从路径推断的专辑",
		Tags: map[string]string{
			"title":  "",
			"artist": "[Unknown Artist]",
			"album":  "有效专辑",
		},
	}
	if !genericFieldEmpty(info, "TITLE") {
		t.Fatal("empty raw disk TITLE must be detected as empty even when inferred Title is populated")
	}
	if !genericFieldEmpty(info, "ARTIST") {
		t.Fatal("garbage raw disk ARTIST must be detected as empty")
	}
	if genericFieldEmpty(info, "ALBUM") {
		t.Fatal("valid raw disk ALBUM should not be empty")
	}
	if !maintenanceNeedsGenericTags(info) {
		t.Fatal("expected maintenanceNeedsGenericTags to return true for empty/garbage raw tags")
	}
}

func TestShouldSkipLibraryDir(t *testing.T) {
	root := t.TempDir()
	normal := filepath.Join(root, "Artist")
	roon := filepath.Join(root, "RoonBackup")
	ignored := filepath.Join(root, "IgnoredAlbum")
	for _, d := range []string{normal, roon, ignored} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ignored, ".ndignore"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if shouldSkipLibraryDir(root, root, filepath.Base(root)) {
		t.Fatal("must not skip root itself")
	}
	if shouldSkipLibraryDir(root, normal, "Artist") {
		t.Fatal("must not skip normal dir")
	}
	if !shouldSkipLibraryDir(root, roon, "RoonBackup") {
		t.Fatal("must skip RoonBackup dir")
	}
	if !shouldSkipLibraryDir(root, ignored, "IgnoredAlbum") {
		t.Fatal("must skip dir containing .ndignore")
	}
}
