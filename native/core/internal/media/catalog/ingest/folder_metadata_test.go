package ingest

import (
	"fmt"
	"slices"
	"testing"
)

func TestParseFolderMetadataSupportedPatterns(t *testing.T) {
	testCases := []struct {
		name    string
		folder  string
		artist  string
		album   string
		year    int
		source  string
		media   string
		label   string
		catalog string
		edition string
		pattern string
	}{
		{
			name:   "DIC 变体",
			folder: "Example Artist - Example Album (2024) {Deluxe Edition, Example Label, CAT-1001} [FLAC]",
			artist: "Example Artist", album: "Example Album", year: 2024,
			label: "Example Label", catalog: "CAT-1001", edition: "Deluxe Edition", pattern: "DIC-Variant",
		},
		{
			name:   "WEB-DL",
			folder: "Example Artist - Example Album (2023) - WEB-DL - 24bit FLAC-Source",
			artist: "Example Artist", album: "Example Album", year: 2023,
			source: "web", media: "web", pattern: "WEB-DL",
		},
		{
			name:   "EAC",
			folder: "[EAC][2022.01.02][CAT-2002][Example Artist][Example Album][First Press]",
			artist: "Example Artist", album: "Example Album", year: 2022,
			source: "cd", media: "cd", catalog: "CAT-2002", edition: "First Press", pattern: "EAC",
		},
		{
			name:   "日式横线",
			folder: "[2021.09.27] Example Artist - Example Album [CD][CAT-3003][FLAC]",
			artist: "Example Artist", album: "Example Album", year: 2021,
			source: "cd", media: "cd", catalog: "CAT-3003", pattern: "JP-PT-Dash",
		},
		{
			name:   "日期标题",
			folder: "[2020.12.22] Example Album [WEB][FLAC 48kHz-24bit]",
			album:  "Example Album", year: 2020, source: "web", media: "web", pattern: "Date-Title-Bracket",
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			got, matched := parseFolderMetadata(testCase.folder)
			if !matched {
				t.Fatal("目录名未匹配")
			}
			if got.AlbumArtist != testCase.artist || got.Album != testCase.album || got.Year != testCase.year || got.SourceType != testCase.source || got.MediaType != testCase.media || got.Label != testCase.label || got.Catalog != testCase.catalog || got.Edition != testCase.edition || got.pattern != testCase.pattern {
				t.Fatalf("目录名解析结果不符：%+v", got)
			}
		})
	}
}

func TestParseFolderMetadataSeparatesFormatsFromCatalogNumbers(t *testing.T) {
	const base = "Artist - Album (2020)"
	const eac = "[EAC][2020.01.02]"
	for _, tc := range []struct {
		name, folder              string
		catalog, format, bitDepth string
	}{
		{name: "网页下载 MP3", folder: base + " {NetEase, WEB} [MP3]", format: "mp3"},
		{name: "FLAC", folder: base + " [FLAC]", format: "flac"},
		{name: "DSD64", folder: base + " [DSD64]", format: "dsd"},
		{name: "DSD256", folder: base + " [DSD256]", format: "dsd"},
		{name: "小写 AAC", folder: base + " [aac]", format: "aac"},
		{name: "WAV", folder: base + " [WAV]", format: "wav"},
		{name: "EAC 格式词", folder: eac + "[DSD64][Artist][Album]", format: "dsd"},
		{name: "扩展字段格式词", folder: base + " {NetEase, WEB, MP3} [Deluxe Edition]", format: "mp3"},
		{name: "扩展字段目录号与格式并存", folder: base + " {ABCD-1234, DSD256} [Deluxe Edition]", catalog: "ABCD-1234", format: "dsd"},
		{name: "方括号目录号与格式并存", folder: base + " [ABCD-1234][MP3]", catalog: "ABCD-1234", format: "mp3"},
		{name: "EAC 真实目录号", folder: eac + "[ABCD-1234][Artist][Album]", catalog: "ABCD-1234"},
		{name: "含格式前缀的真实目录号", folder: base + " [DSD-1234]", catalog: "DSD-1234"},
		{name: "组合格式与位深", folder: base + " [FLAC 24bit]", format: "flac", bitDepth: "24bit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, matched := parseFolderMetadata(tc.folder)
			if !matched {
				t.Fatalf("目录名 %q 未匹配", tc.folder)
			}
			if got.Catalog != tc.catalog || got.format != tc.format || got.bitDepth != tc.bitDepth {
				t.Errorf("目录号、格式、位深 = %q / %q / %q，期望 %q / %q / %q", got.Catalog, got.format, got.bitDepth, tc.catalog, tc.format, tc.bitDepth)
			}
		})
	}
}

func TestParseFolderMetadataCatalogLabelAndEdition(t *testing.T) {
	const base = "Artist - Album (2020)"
	for _, tc := range []struct {
		name, suffix                   string
		catalog, label, media, edition string
	}{
		{name: "分组数字", suffix: " [74321 33102 2]", catalog: "74321 33102 2"},
		{name: "八位分组数字", suffix: " [123 45678]", catalog: "123 45678"},
		{name: "七位分组数字", suffix: " [123 4567]", edition: "123 4567"},
		{name: "厂牌、单字母编号和介质", suffix: " {雨林, H-011, CD}", catalog: "H-011", label: "雨林", media: "cd"},
		{name: "厂牌在编号和介质之后", suffix: " {H-011, CD, 雨林}", catalog: "H-011", label: "雨林", media: "cd"},
		{name: "乘号 CD", suffix: " {2×CD}", media: "cd"},
		{name: "字母 x CD", suffix: " {2xCD}", media: "cd"},
		{name: "空格 CD", suffix: " {2 CD}", media: "cd"},
		{name: "方括号 CD", suffix: " [2CD]", media: "cd"},
		{name: "多张黑胶", suffix: " {3xVinyl}", media: "vinyl"},
		{name: "多张 SACD", suffix: " {2SACD}", media: "sacd"},
		{name: "多张 DVD", suffix: " {2 DVD}", media: "dvd"},
		{name: "多张 Blu-ray", suffix: " {2×Blu-ray}", media: "blu-ray"},
		{name: "版本末尾带编号", suffix: " {First Press CP32-5086}", catalog: "CP32-5086", edition: "First Press"},
		{name: "编号不在末尾", suffix: " {CP32-5086 First Press}", edition: "CP32-5086 First Press"},
		{name: "单字母编号只有一位数字", suffix: " [H-1]", edition: "H-1"},
		{name: "方括号版本末尾的编号与花括号介质", suffix: " [First Press CP32-5086] {CD}", catalog: "CP32-5086", media: "cd", edition: "First Press"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, matched := parseFolderMetadata(base + tc.suffix)
			if !matched || got.Catalog != tc.catalog || got.Label != tc.label || got.MediaType != tc.media || got.Edition != tc.edition {
				t.Errorf("匹配、编号、厂牌、介质、版本 = %t、%q、%q、%q、%q，期望 true、%q、%q、%q、%q",
					matched, got.Catalog, got.Label, got.MediaType, got.Edition, tc.catalog, tc.label, tc.media, tc.edition)
			}
		})
	}
}

func TestOrganizeNumberedMediaInSingleDirectory(t *testing.T) {
	const dir = "Artist - Album (2026) {Pacific Audio & Video, PSAH-8740, 2CD}"
	c := organizeSingleCandidate(t, SourceObservation{
		RelativePath: dir + "/01.flac", Directory: dir, Album: "Album", Artist: "Artist", TrackNumber: 1,
	})
	if c.Label != "Pacific Audio & Video" || c.CatalogNumber != "PSAH-8740" || c.MediaType != "cd" || c.Edition != "" {
		t.Fatalf("厂牌、目录号、介质、版本 = %q / %q / %q / %q", c.Label, c.CatalogNumber, c.MediaType, c.Edition)
	}
	if len(c.Mediums) != 1 || len(c.Mediums[1]) != 1 {
		t.Fatalf("目录中的介质数量改变了实际碟数：%+v", c.Mediums)
	}
}

func TestOrganizeFolderYearWithTrackTags(t *testing.T) {
	for _, tc := range []struct {
		name, scope                       string
		tagYears                          [2]int
		value, confidence, action, reason string
		candidates                        []string
	}{
		{"目录与标签冲突", "Artist - Album (2017)", [2]int{2020, 2020}, "2020", "low", "uncertain_apply", "inconsistent_candidates", []string{"2017", "2020"}},
		{"目录与标签一致", "Artist - Album (2020)", [2]int{2020, 2020}, "2020", "high", "auto_apply", "", []string{"2020"}},
		{"目录年份不打破标签平票", "Artist - Album (2017)", [2]int{2017, 2020}, "", "low", "uncertain_apply", "tied_candidates", []string{"2017", "2020"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tracks []SourceObservation
			for index, year := range tc.tagYears {
				tracks = append(tracks, SourceObservation{
					RelativePath: fmt.Sprintf("%s/%02d.flac", tc.scope, index+1), Directory: tc.scope,
					Album: "Album", Artist: "Artist", TrackNumber: index + 1, Year: year, SourceKind: "flac_vorbis_comment",
				})
			}
			candidate := organizeSingleCandidate(t, tracks...)
			index := slices.IndexFunc(candidate.Decisions, func(d FieldDecision) bool { return d.Field == "year" })
			if index < 0 {
				t.Fatal("缺少年份决定")
			}
			decision := candidate.Decisions[index]
			candidates := slices.Clone(decision.Candidates)
			slices.Sort(candidates)
			if decision.Value != tc.value || decision.Confidence != tc.confidence || decision.Action != tc.action ||
				decision.Reason != tc.reason || decision.Source != "tag" || !slices.Equal(candidates, tc.candidates) {
				t.Errorf("年份决定 = %+v，期望标签来源的 %q、%s、%s、%q，候选 %v",
					decision, tc.value, tc.confidence, tc.action, tc.reason, tc.candidates)
			}
		})
	}
}

func TestParseFolderMetadataRejectsUnmatchedAndOversizedNames(t *testing.T) {
	if _, matched := parseFolderMetadata("plain-folder"); matched {
		t.Fatal("普通目录名不应被当作结构化 metadata")
	}
	oversized := make([]byte, folderMetadataMaxBytes+1)
	for index := range oversized {
		oversized[index] = 'x'
	}
	if _, matched := parseFolderMetadata(string(oversized)); matched {
		t.Fatal("超长目录名不应进入正则解析")
	}
}

func TestFolderMetadataOnlySupplementsMissingCandidateFields(t *testing.T) {
	scope := "Example Artist - Folder Album (2024) {Folder Edition, Folder Label, CAT-1001} [FLAC]"
	candidates := OrganizeObservations([]SourceObservation{{
		RelativePath:   scope + "/01.flac",
		Directory:      scope,
		Album:          "Tagged Album",
		AlbumArtist:    "Tagged Artist",
		TrackNumber:    1,
		DiscNumber:     1,
		SourceKind:     "flac_vorbis_comment",
		InferredFields: map[string]bool{},
	}})
	if len(candidates) != 1 {
		t.Fatalf("候选数量 = %d，期望 1", len(candidates))
	}
	candidate := candidates[0]
	if candidate.Title != "Tagged Album" || candidate.AlbumArtist != "Tagged Artist" {
		t.Fatalf("目录证据覆盖了标签：%+v", candidate)
	}
	if releaseYear(candidate) != 2024 || candidate.CatalogNumber != "CAT-1001" || candidate.Edition != "Folder Edition" || candidate.Label != "Folder Label" {
		t.Fatalf("目录证据没有补齐缺失字段：%+v", candidate)
	}
	for _, decision := range candidate.Decisions {
		if decision.Field == "year" || decision.Field == "catalog_number" || decision.Field == "edition" || decision.Field == "label" {
			if decision.Source != "folder" || decision.Confidence != "high" {
				t.Fatalf("目录字段证据来源不正确：%+v", decision)
			}
		}
	}
}

func TestFolderMetadataDoesNotChangeCandidateIdentity(t *testing.T) {
	scope := "Example Artist - Folder Album (2024) - WEB-DL - 24bit FLAC-Source"
	observations := []SourceObservation{{
		RelativePath:   scope + "/01.flac",
		Directory:      scope,
		Album:          scope,
		Artist:         "未知艺术家",
		TrackNumber:    1,
		DiscNumber:     1,
		SourceKind:     "flac_vorbis_comment",
		InferredFields: map[string]bool{"album": true, "artist": true},
	}}
	candidates := OrganizeObservations(observations)
	if len(candidates) != 1 {
		t.Fatalf("候选数量 = %d，期望 1", len(candidates))
	}
	candidate := candidates[0]
	if candidate.Anchor.Kind != CandidateOrdinary || candidate.Anchor.Scope != scope || candidate.Anchor.Partition != "" {
		t.Fatalf("目录 metadata 改变了候选身份：%+v", candidate.Anchor)
	}
	if candidate.Title != "Folder Album" || candidate.AlbumArtist != "Example Artist" || candidate.SourceType != "web" || candidate.MediaType != "web" {
		t.Fatalf("目录 metadata 没有补齐发行字段：%+v", candidate)
	}
}

func TestStrictMultidiscFolderMetadataDoesNotUseParentScope(t *testing.T) {
	parent := "Example Artist - Example Album (2024) {Example Label, CAT-1001, 2CD} [FLAC]"
	candidates := OrganizeObservations([]SourceObservation{
		{
			RelativePath: parent + "/Disc 1/01.flac",
			Directory:    parent + "/Disc 1",
			Album:        "Tagged Album",
			AlbumArtist:  "Tagged Artist",
			TrackNumber:  1,
			DiscNumber:   1,
		},
		{
			RelativePath: parent + "/Disc 2/01.flac",
			Directory:    parent + "/Disc 2",
			Album:        "Tagged Album",
			AlbumArtist:  "Tagged Artist",
			TrackNumber:  1,
			DiscNumber:   2,
		},
	})
	if len(candidates) != 1 || candidates[0].Anchor.Kind != CandidateMultiDisc {
		t.Fatalf("严格多碟候选不正确：%+v", candidates)
	}
	if candidates[0].CatalogNumber != "" || candidates[0].Label != "" {
		t.Fatalf("严格多碟父目录制造了 V0 不存在的 metadata：%+v", candidates[0])
	}
	for _, decision := range candidates[0].Decisions {
		if decision.Source == "folder" && (decision.Field == "catalog_number" || decision.Field == "label") {
			t.Fatalf("严格多碟父目录产生了高置信度决定：%+v", decision)
		}
	}
}
