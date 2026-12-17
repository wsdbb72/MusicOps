package parser

import (
	"slices"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

func TestScanReadReleaseTypeTags(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tags    []string
		want    []string
		bootleg bool
	}{
		{name: "分号分隔", tags: []string{"RELEASETYPE=album; live"}, want: []string{"Album", "Live"}},
		{name: "斜线分隔", tags: []string{"RELEASE_TYPE=Album/Live"}, want: []string{"Album", "Live"}},
		{
			name: "复合类型和状态词",
			tags: []string{"MUSICBRAINZ ALBUM TYPE=Mixtape/Street, official", "MUSICBRAINZ_ALBUMTYPE=bootleg"},
			want: []string{"Mixtape/Street"}, bootleg: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observation := scanReadVorbis(t, tc.tags...)
			// 扫描器用同一个规范化入口从标签词元得到入库值。
			types, _ := metadata.NormalizeAlbumTypes(observation.AlbumTypeTags)
			if !slices.Equal(types, tc.want) {
				t.Errorf("标签 %q 得到类型 %q，期望 %q", tc.tags, types, tc.want)
			}
			scan := observation.ScanTags
			bootleg := scan != nil && scan.Bootleg != nil && *scan.Bootleg
			if bootleg != tc.bootleg {
				t.Errorf("标签 %q 的私录标记为 %t，期望 %t", tc.tags, bootleg, tc.bootleg)
			}
		})
	}
}
