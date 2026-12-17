package ingest

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

func TestApplyCompilation(t *testing.T) {
	observations := func(albumArtist string, artists []string, compilations int) []SourceObservation {
		result := make([]SourceObservation, len(artists))
		for i, artist := range artists {
			result[i] = SourceObservation{SourceKind: "flac", Artist: artist, AlbumArtist: albumArtist, Compilation: i < compilations}
		}
		return result
	}
	for _, tc := range []struct {
		name                  string
		observations          []SourceObservation
		wantArtist, wantAlbum string
		wantCompilation       bool
	}{
		{"专辑艺人占位词", observations("Various Artists", []string{"甲", "乙"}, 0), "群星", "", true},
		{"全角专辑艺人占位词", observations("ＶＡ", []string{"甲", "乙"}, 0), "群星", "", true},
		{"全部曲目标为合辑", observations("", []string{"甲", "乙"}, 2), "群星", "", true},
		{"十轨仅三轨标为合辑", observations("", []string{"甲", "甲", "甲", "甲", "甲", "甲", "乙", "乙", "乙", "乙"}, 3), "甲", "甲", false},
		{"真实专辑艺人优先于合辑标志", observations("周杰伦", []string{"甲", "乙"}, 2), "周杰伦", "周杰伦", false},
		{"合辑标志为假不改变决定", observations("", []string{"甲", "甲", "乙"}, 0), "甲", "甲", false},
		{"二人合作专辑各半且有客串", observations("", []string{"A", "B", "A", "B", "A feat. C", "B feat. D"}, 0), "A / B", "A / B", false},
		{"曲目艺人多数为群星", observations("", []string{"群星", "群星", "甲"}, 0), "群星", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artist := chooseReleaseArtist(tc.observations)
			albumArtist := chooseValue(tc.observations, "album_artist", func(o SourceObservation) string { return o.AlbumArtist })
			beforeArtist, beforeAlbum := artist, albumArtist
			applyCompilation(tc.observations, &artist, &albumArtist)
			if artist.Value != tc.wantArtist || albumArtist.Value != tc.wantAlbum {
				t.Fatalf("字段决定 = %q / %q，期望 %q / %q", artist.Value, albumArtist.Value, tc.wantArtist, tc.wantAlbum)
			}
			if !tc.wantCompilation {
				if albumArtist.Source == "artist_distribution" {
					if artist.Source != "artist_distribution" || !reflect.DeepEqual(artist.Candidates, beforeArtist.Candidates) {
						t.Fatal("缺少分布来源")
					}
					return
				}
				if !reflect.DeepEqual(artist, beforeArtist) || !reflect.DeepEqual(albumArtist, beforeAlbum) {
					t.Fatalf("非合辑的原决定被改写：%+v / %+v", artist, albumArtist)
				}
				return
			}
			want := FieldDecision{
				Field: "artist", Value: "群星", Source: "compilation", Confidence: "high",
				Action: "auto_apply", RuleID: "compilation_v1", Candidates: beforeArtist.Candidates, CandidateTrackCounts: beforeArtist.CandidateTrackCounts,
			}
			if !reflect.DeepEqual(artist, want) {
				t.Fatalf("合辑决定 = %+v，期望 %+v", artist, want)
			}
			if !reflect.DeepEqual(albumArtist, FieldDecision{}) {
				t.Fatalf("合辑未清空专辑艺人决定：%+v", albumArtist)
			}
		})
	}
}

func TestOrganizeAlbumArtistVoteDistribution(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		artists                       []string
		explicit                      string
		compilation                   bool
		wantArtist, wantAlbum, source string
	}{
		{"三比二", []string{"A", "B", "A", "B", "A"}, "", false, "A", "A", "artist_distribution"},
		{"二人各半", []string{"B", "A"}, "", false, "A / B", "A / B", "artist_distribution"},
		{"三人并列", []string{"C", "B", "A"}, "", false, "A / B / C", "A / B / C", "artist_distribution"},
		{"四人并列", []string{"D", "C", "B", "A"}, "", false, "A / B / C / D", "A / B / C / D", "artist_distribution"},
		{"五人分散", []string{"E", "D", "C", "B", "A"}, "", false, "群星", "Various Artists", "artist_distribution"},
		{"五人中一人过半", []string{"A", "A", "A", "A", "A", "B", "C", "D", "E"}, "", false, "A", "A", "artist_distribution"},
		{"合辑标志", []string{"A", "B"}, "", true, "群星", "", "compilation"},
		{"显式专辑艺人优先", []string{"A", "B", "C", "D", "E"}, "Ensemble", true, "Ensemble", "Ensemble", "tag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observations []SourceObservation
			for i, artist := range tc.artists {
				observations = append(observations, SourceObservation{
					RelativePath: fmt.Sprintf("Mix/%02d.flac", i+1), TrackNumber: i + 1, Album: "Mix",
					Artist: artist + " feat. Guest", AlbumArtist: tc.explicit, Compilation: tc.compilation,
					ArtistTagEvidence: []metadata.ArtistTagEvidence{
						{Role: "track_artist", RawValue: "Guest", OccurrenceIndex: 1},
						{Role: "track_artist", RawValue: artist, OccurrenceIndex: 0},
					},
				})
			}
			c := organizeSingleCandidate(t, observations...)
			if c.Artist != tc.wantArtist || c.AlbumArtist != tc.wantAlbum {
				t.Errorf("发行艺人和专辑艺人 = %q / %q，期望 %q / %q", c.Artist, c.AlbumArtist, tc.wantArtist, tc.wantAlbum)
			}
			for _, decision := range c.Decisions {
				if (decision.Field == "artist" || decision.Field == "album_artist") && decision.Source != tc.source {
					t.Errorf("%s 来源 = %q，期望 %q", decision.Field, decision.Source, tc.source)
				}
			}
			for i, track := range c.Mediums[1] {
				if !reflect.DeepEqual(track.Observation.ArtistTagEvidence, observations[i].ArtistTagEvidence) || track.Observation.Artist != observations[i].Artist {
					t.Errorf("第 %d 轨原始署名被改写：%+v", i+1, track.Observation)
				}
			}
		})
	}
}

func TestOrganizeExplicitAlbumArtistRoster(t *testing.T) {
	artists := []string{"Artist A", "Artist B", "Artist C", "Artist D", "Artist E", "Artist F", "Artist G", "Artist H", "Artist I", "Artist J"}
	outsider := append(slices.Clone(artists[:9]), "Outside Artist")
	for _, tc := range []struct {
		name           string
		tracks, roster []string
		compilation    bool
	}{
		{"十人名单覆盖全部主艺人", artists, artists, true},
		{"三人名单覆盖全部主艺人", artists[:3], artists[:3], false},
		{"名单包含未出现在曲目中的艺人", artists, outsider, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Join(tc.roster, ", ")
			var observations []SourceObservation
			for i, artist := range tc.tracks {
				observations = append(observations, SourceObservation{
					RelativePath: fmt.Sprintf("Mix/%02d.flac", i+1), TrackNumber: i + 1,
					Album: "Mix", Artist: artist, AlbumArtist: raw,
				})
			}
			want, source := raw, "tag"
			if tc.compilation {
				want, source = "Various Artists", "artist_distribution"
			}
			c := organizeSingleCandidate(t, observations...)
			if c.Artist != want || c.AlbumArtist != want {
				t.Fatalf("发行艺人 = %q，专辑艺人 = %q，期望均为 %q", c.Artist, c.AlbumArtist, want)
			}
			for _, field := range []string{"artist", "album_artist"} {
				i := slices.IndexFunc(c.Decisions, func(d FieldDecision) bool { return d.Field == field })
				if i < 0 {
					t.Fatalf("缺少 %s 决定", field)
				}
				d := c.Decisions[i]
				if d.Value != want || d.Source != source || d.Action != "auto_apply" || d.Confidence != "high" || d.Reason != "" {
					t.Errorf("%s 决定 = %+v，期望确定采用 %q，来源 %s", field, d, want, source)
				}
			}
		})
	}
}

func TestOrganizeAlbumArtistUsesUnanimousTrackTagWhenFolderMatches(t *testing.T) {
	const splitTag = "Artist A; Artist B"
	const jointName = "Artist A & Artist B"
	const duoName = "Simon & Garfunkel"
	for _, tc := range []struct {
		name, folder, albumTag string
		trackTags              [2]string
		want, source           string
		wantNames              []string
	}{
		{
			name: "目录连接符印证标签分号", folder: jointName, trackTags: [2]string{splitTag, splitTag},
			want: splitTag, source: "artist_distribution", wantNames: []string{"Artist A", "Artist B"},
		},
		{
			name: "目录与标签完全一致", folder: jointName, trackTags: [2]string{jointName, jointName},
			want: jointName, source: "artist_distribution", wantNames: []string{jointName},
		},
		{
			name: "目录姓在前且全部曲目一致", folder: "Bush, Kate", trackTags: [2]string{"Kate Bush", "Kate Bush"},
			want: "Kate Bush", source: "artist_distribution", wantNames: []string{"Kate Bush"},
		},
		{
			name: "目录姓在前但曲目艺人不同", folder: "Bush, Kate", trackTags: [2]string{"Kate Bush", "Kate Brooks"},
			want: "Bush, Kate", source: "folder", wantNames: []string{"Bush, Kate"},
		},
		{
			name: "目录姓在前但标签是另一位艺人", folder: "Bush, Kate", trackTags: [2]string{"Kate Brooks", "Kate Brooks"},
			want: "Bush, Kate", source: "folder", wantNames: []string{"Bush, Kate"},
		},
		{
			name: "目录艺人有三段逗号分隔", folder: "Bush, Kate, Jr.", trackTags: [2]string{"Kate Bush Jr.", "Kate Bush Jr."},
			want: "Bush, Kate, Jr.", source: "folder", wantNames: []string{"Bush, Kate, Jr."},
		},
		{
			name: "全角连接符和大小写规范化", folder: "artist a ＆ ARTIST B", trackTags: [2]string{splitTag, splitTag},
			want: splitTag, source: "artist_distribution", wantNames: []string{"Artist A", "Artist B"},
		},
		{
			name: "非法字符替换为空格", folder: "22 7", trackTags: [2]string{"22/7", "22/7"},
			want: "22/7", source: "artist_distribution", wantNames: []string{"22/7"},
		},
		{
			name: "非法字符替换为下划线", folder: "AC_DC", trackTags: [2]string{"AC/DC", "AC/DC"},
			want: "AC/DC", source: "artist_distribution", wantNames: []string{"AC/DC"},
		},
		{
			name: "删除非法字符", folder: "ArtistAB", trackTags: [2]string{"ArtistA/B", "ArtistA/B"},
			want: "ArtistA/B", source: "artist_distribution", wantNames: []string{"ArtistA/B"},
		},
		{
			name: "各曲原始标签不同", folder: jointName, trackTags: [2]string{splitTag, "Artist A / Artist B"},
			want: jointName, source: "folder", wantNames: []string{jointName},
		},
		{
			name: "目录与标签艺人不同", folder: "Artist A & Artist C", trackTags: [2]string{splitTag, splitTag},
			want: "Artist A & Artist C", source: "folder", wantNames: []string{"Artist A & Artist C"},
		},
		{
			name: "目录与标签艺人顺序不同", folder: "Artist B & Artist A", trackTags: [2]string{splitTag, splitTag},
			want: "Artist B & Artist A", source: "folder", wantNames: []string{"Artist B & Artist A"},
		},
		{
			name: "真实专辑艺人优先", folder: jointName, albumTag: "Artist C", trackTags: [2]string{splitTag, splitTag},
			want: "Artist C", source: "tag", wantNames: []string{"Artist C"},
		},
		{
			name: "固定组合保留为一位", folder: duoName, trackTags: [2]string{duoName, duoName},
			want: duoName, source: "artist_distribution", wantNames: []string{duoName},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directory := tc.folder + " - Album (2020)"
			observations := make([]SourceObservation, len(tc.trackTags))
			for i, raw := range tc.trackTags {
				observations[i] = SourceObservation{
					RelativePath: fmt.Sprintf("%s/%02d.flac", directory, i+1), Directory: directory,
					Album: "Album", TrackNumber: i + 1, SourceKind: "flac_vorbis_comment",
					Artist: metadata.CanonicalTrackArtist(raw), AlbumArtist: tc.albumTag,
					ArtistTagEvidence: []metadata.ArtistTagEvidence{
						{Role: "track_artist", TagKey: "ARTIST", RawValue: raw, SourceKind: "flac_vorbis_comment"},
					},
				}
			}
			candidate := organizeSingleCandidate(t, observations...)
			if candidate.Artist != tc.want || candidate.AlbumArtist != tc.want {
				t.Errorf("发行艺人、专辑艺人 = %q / %q，期望均为 %q", candidate.Artist, candidate.AlbumArtist, tc.want)
			}
			for _, field := range []string{"artist", "album_artist"} {
				index := slices.IndexFunc(candidate.Decisions, func(decision FieldDecision) bool { return decision.Field == field })
				if index < 0 {
					t.Errorf("缺少 %s 决定", field)
					continue
				}
				got := candidate.Decisions[index]
				if got.Value != tc.want || got.Source != tc.source || got.Confidence != "high" || got.Action != "auto_apply" || got.Reason != "" {
					t.Errorf("%s 决定 = %+v，期望值 %q、来源 %q、high、auto_apply、无原因", field, got, tc.want, tc.source)
				}
				if tc.source == "artist_distribution" && got.RuleID != "artist_distribution_v3" {
					t.Errorf("%s 规则 = %q，期望 artist_distribution_v3", field, got.RuleID)
				}
			}
			if names := metadata.CanonicalArtistNames(candidate.AlbumArtist); !slices.Equal(names, tc.wantNames) {
				t.Errorf("专辑艺人拆分 = %q，期望 %q", names, tc.wantNames)
			}
		})
	}
}
