package qbittorrent

import (
	"net/url"
	"testing"
)

func TestValidateBaseURLPreservesIPv6ZoneEscaping(t *testing.T) {
	got, err := ValidateBaseURL("https://[fe80::1%25eth0]:8443")
	if err != nil {
		t.Fatalf("ValidateBaseURL rejected valid IPv6 zone URL: %v", err)
	}
	if got != "https://[fe80::1%25eth0]:8443" {
		t.Fatalf("ValidateBaseURL = %q, want %q", got, "https://[fe80::1%25eth0]:8443")
	}
	if _, err := url.Parse(got); err != nil {
		t.Fatalf("rebuilt URL %q is invalid: %v", got, err)
	}
}

func TestParseMetainfoV2MultiFileIncludesRootName(t *testing.T) {
	root1 := make([]byte, 32)
	root2 := make([]byte, 32)
	for i := range root1 {
		root1[i] = 1
		root2[i] = 2
	}
	tree := map[string]any{
		"01.flac": map[string]any{
			"": map[string]any{"length": int64(100), "pieces root": root1},
		},
		"02.flac": map[string]any{
			"": map[string]any{"length": int64(200), "pieces root": root2},
		},
	}
	info := map[string]any{
		"file tree":    tree,
		"meta version": int64(2),
		"name":         "MyAlbum",
		"piece length": int64(16384),
	}
	data := benc(map[string]any{"info": info, "piece layers": map[string]any{}})
	meta, err := ParseMetainfo(data)
	if err != nil {
		t.Fatalf("ParseMetainfo v2 multi-file: %v", err)
	}
	if len(meta.Files) != 2 || meta.Files[0].Path != "MyAlbum/01.flac" || meta.Files[1].Path != "MyAlbum/02.flac" {
		t.Fatalf("v2 multi-file paths = %+v, want MyAlbum/01.flac and MyAlbum/02.flac", meta.Files)
	}
}

func TestParseMetainfoV2SingleFileMatchingNameHasNoDuplicatePrefix(t *testing.T) {
	root := make([]byte, 32)
	for i := range root {
		root[i] = 9
	}
	tree := map[string]any{
		"single.flac": map[string]any{
			"": map[string]any{"length": int64(50), "pieces root": root},
		},
	}
	info := map[string]any{
		"file tree":    tree,
		"meta version": int64(2),
		"name":         "single.flac",
		"piece length": int64(16384),
	}
	data := benc(map[string]any{"info": info, "piece layers": map[string]any{}})
	meta, err := ParseMetainfo(data)
	if err != nil {
		t.Fatalf("ParseMetainfo v2 single-file: %v", err)
	}
	if len(meta.Files) != 1 || meta.Files[0].Path != "single.flac" {
		t.Fatalf("v2 single-file paths = %+v, want single.flac", meta.Files)
	}
}
