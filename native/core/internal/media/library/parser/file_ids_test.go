package parser

import (
	"encoding/binary"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser/parsertest"
)

func TestParseDeclaredFileIDs(t *testing.T) {
	const maximum = 256
	fullLength := strings.Repeat("界", 85) + "x"
	if len(fullLength) != maximum {
		t.Fatal("边界夹具应为 256 字节")
	}
	integer := binary.BigEndian.AppendUint64(nil, 4295877297)
	items := repairM4AAtom("plID", repairM4AData(21, integer))
	items = append(items, repairM4AFreeform("Archive Album", "  archive-7  ")...)
	items = append(items, repairM4AFreeform("Other Album", "not-declared")...)
	for _, tc := range []struct {
		name, extension string
		data            []byte
		keys            []string
		want            map[string][]string
	}{
		{
			name: "MP4", extension: ".m4a", data: lyricsM4A("mp4a", items),
			keys: []string{"plID", "Archive Album"},
			want: map[string][]string{"plID": {"4295877297"}, "Archive Album": {"archive-7"}},
		},
		{
			name: "Vorbis", extension: ".flac",
			data: parsertest.FLACWithComments(t, []string{
				"aRcHiVe_AlBuM= archive-7 ", "OTHER_ALBUM=not-declared",
				"BOUNDARY=" + fullLength, "TOO_LONG=" + fullLength + "x",
			}),
			keys: []string{"ARCHIVE_ALBUM", "BOUNDARY", "TOO_LONG"},
			want: map[string][]string{"ARCHIVE_ALBUM": {"archive-7"}, "BOUNDARY": {fullLength}},
		},
		{
			name: "ID3", extension: ".mp3", data: identifierID3(4, []identifierTag{
				{"Archive Album", "  archive-7  "}, {"Other Album", "not-declared"},
			}),
			keys: []string{"Archive Album"},
			want: map[string][]string{"Archive Album": {"archive-7"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "track"+tc.extension)
			if err := os.WriteFile(path, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := ParseAudioFileWithFileIDs(path, map[string][]string{tc.extension: tc.keys})
			if err != nil || !maps.EqualFunc(got.FileIDs, tc.want, slices.Equal[[]string]) {
				t.Fatalf("文件编号 = %v，期望 %v，错误 %v", got.FileIDs, tc.want, err)
			}
			got, err = ParseAudioFile(path)
			if err != nil || len(got.FileIDs) != 0 {
				t.Fatalf("未声明键时读到编号 %v，错误 %v", got.FileIDs, err)
			}
		})
	}
}

func TestCacheVersionWithFileIDKeys(t *testing.T) {
	if got := CacheVersion(".m4a"); got != "c11.f3" {
		t.Errorf("无声明键的版本 = %q，期望 c11.f3", got)
	}
	single := CacheVersion(".m4a", "plID")
	multiple := CacheVersion(".m4a", "plID", "Archive Album")
	if single == CacheVersion(".m4a") || multiple == single {
		t.Errorf("改变声明键集合后版本未变，单键 = %q，多键 = %q", single, multiple)
	}
	if got := CacheVersion(".m4a", "Archive Album", "plID", "plID"); got != multiple {
		t.Errorf("顺序或重复键改变了版本，实际 %q，期望 %q", got, multiple)
	}
}
