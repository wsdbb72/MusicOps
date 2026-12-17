package parser

import (
	"fmt"
	"strings"
	"testing"
)

func TestCacheVersionKnownExtensions(t *testing.T) {
	for _, tc := range []struct {
		extension string
		version   int
	}{
		{".ape", 1},
		{".wv", 1},
		{".aif", 2},
		{".aiff", 2},
		{".flac", 1},
		{".mp3", 2},
		{".ogg", 1},
		{".opus", 1},
		{".wav", 2},
		{".m4a", 3},
		{".dsf", 2},
		{".dff", 3},
	} {
		t.Run(tc.extension, func(t *testing.T) {
			want := fmt.Sprintf("c%d.f%d", CommonVersion, tc.version)
			if got := CacheVersion(tc.extension); got != want {
				t.Errorf("CacheVersion(%q) = %q，期望 %q", tc.extension, got, want)
			}
		})
	}
}

func TestCacheVersionUnknownExtensions(t *testing.T) {
	for _, extension := range []string{"", ".unknown", ".aac", ".cue", "flac"} {
		t.Run(extension, func(t *testing.T) {
			if got := CacheVersion(extension); got != "" {
				t.Fatalf("CacheVersion(%q) = %q，未知格式不应进入缓存", extension, got)
			}
		})
	}
}

func TestCacheVersionCaseInsensitive(t *testing.T) {
	for _, extension := range []string{".flac", ".mp3", ".ogg", ".opus", ".wav", ".m4a", ".ape", ".wv", ".aif", ".aiff"} {
		for _, variant := range []string{strings.ToUpper(extension), strings.ToUpper(extension[:2]) + extension[2:]} {
			t.Run(variant, func(t *testing.T) {
				if got, want := CacheVersion(variant), CacheVersion(extension); got == "" || got != want {
					t.Fatalf("CacheVersion(%q) = %q，期望与小写扩展名相同的版本 %q", variant, got, want)
				}
			})
		}
	}
}

func TestCreditRoleCommonVersion(t *testing.T) {
	if CommonVersion < 2 {
		t.Fatalf("署名读取规则变更后 CommonVersion = %d，期望至少为 2 以失效旧解析缓存", CommonVersion)
	}
}

func TestIdentifiersCommonVersion(t *testing.T) {
	if CommonVersion < 4 {
		t.Fatalf("CommonVersion = %d，期望至少为扫描标识版本 4", CommonVersion)
	}
}
