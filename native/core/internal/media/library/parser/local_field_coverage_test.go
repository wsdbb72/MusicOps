package parser

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser/parsertest"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

var localFieldTagFormats = []string{"flac", "ogg", "ape", "mp3", "wav", "aiff", "m4a"}
var localFieldID3Formats = []string{"mp3", "wav", "aiff"}

func localFieldFixture(t *testing.T, format string, major byte, tags ...identifierTag) AudioObservation {
	t.Helper()
	var data []byte
	var raw []RawTag
	switch format {
	case "flac", "ogg", "ape":
		switch format {
		case "flac":
			data = parsertest.FLACWithComments(t, identifierComments(tags))
		case "ogg":
			data = lyricsVorbisStream(identifierComments(tags)...)
		case "ape":
			data = append(parsertest.APE([16]byte{}, []byte{1, 2}), identifierAPEv2(tags)...)
		}
		for _, tag := range tags {
			raw = append(raw, RawTag{Key: tag.key, Value: tag.value})
		}
	case "mp3", "wav", "aiff":
		var frames [][]byte
		for _, tag := range tags {
			frame, value := tag.key, tag.value
			if name, ok := strings.CutPrefix(frame, "TXXX:"); ok {
				frame, value = "TXXX", name+"\x00"+value
			}
			frames = append(frames, identifierID3Text(major, frame, value))
			raw = append(raw, RawTag{Key: tag.key, Value: tag.value})
		}
		id3 := id3Tag(major, 0, frames...)
		switch format {
		case "mp3":
			data = append(id3, testMP3Frames(bytes.Repeat([]byte{0x11}, 100))...)
		case "wav":
			data = localFieldWAV(testWAVChunk("id3 ", id3))
		case "aiff":
			data = parsertest.AIFF("", 44100, 16, 2, 1, []byte{1, 2, 3, 4}, parsertest.AIFFChunk("ID3 ", id3))
		}
	case "m4a":
		var items []byte
		for _, tag := range tags {
			key := tag.key
			if name, ok := strings.CutPrefix(key, "----:"); ok {
				items = append(items, repairM4AFreeform(name, tag.value)...)
				key = "----:com.apple.iTunes:" + name
			} else {
				atom := strings.ReplaceAll(key, "©", "\xa9")
				items = append(items, repairM4AAtom(atom, repairM4AData(1, []byte(tag.value)))...)
			}
			raw = append(raw, RawTag{Key: key, Value: tag.value})
		}
		data = localFieldM4A(items)
	case "wav-info":
		var info = []byte("INFO")
		for _, tag := range tags {
			info = append(info, testWAVChunk(tag.key, []byte(tag.value+"\x00"))...)
			raw = append(raw, RawTag{Key: tag.key, Value: tag.value})
		}
		data = localFieldWAV(testWAVChunk("LIST", info))
	default:
		t.Fatalf("未知夹具格式 %q", format)
	}
	extension := strings.TrimSuffix(format, "-info")
	got := readRawTagFixture(t, "fields."+extension, data)
	if got.Format != "."+extension {
		t.Errorf("识别格式 = %q，期望 %q", got.Format, "."+extension)
	}
	if !slices.Equal(got.RawTags, raw) || got.RawTagsTruncated {
		t.Errorf("原始标签 = %+v，期望 %+v，截断 = %t", got.RawTags, raw, got.RawTagsTruncated)
	}
	return got
}

func localFieldWAV(chunks ...[]byte) []byte {
	body := append([]byte("WAVE"), testWAVChunk("fmt ", testWAVFormat())...)
	for _, chunk := range chunks {
		body = append(body, chunk...)
	}
	body = append(body, testWAVChunk("data", []byte{1, 2, 3, 4})...)
	return append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body))), body...)
}

func TestLocalFieldCoverageTagKeys(t *testing.T) {
	for _, tc := range []struct {
		field, value       string
		comments, id3, mp4 []string
		wav                string
		want               any
		read               func(AudioObservation) any
	}{
		{"介质", "Vinyl", []string{"MEDIA", "MEDIATYPE"}, []string{"TMED", "TXXX:MEDIA", "TXXX:MEDIATYPE"}, []string{"----:MEDIA"}, "IMED",
			"Vinyl", func(o AudioObservation) any { return o.MediaType }},
		{"版本", "Expanded", []string{"SUBTITLE", "EDITION", "VERSION"}, []string{"TIT3", "TXXX:SUBTITLE", "TXXX:EDITION", "TXXX:VERSION"}, []string{"----:SUBTITLE", "----:EDITION", "----:VERSION"}, "",
			"Expanded", func(o AudioObservation) any { return o.Edition }},
		{"厂牌", "Synthetic Label", []string{"LABEL", "PUBLISHER", "ORGANIZATION"}, []string{"TXXX:LABEL", "TXXX:PUBLISHER", "TXXX:ORGANIZATION"}, []string{"----:LABEL", "----:PUBLISHER", "----:ORGANIZATION"}, "",
			"Synthetic Label", func(o AudioObservation) any { return o.Label }},
		{"来源", "WEB", []string{"SOURCE"}, []string{"TXXX:SOURCE"}, []string{"----:SOURCE"}, "",
			"WEB", func(o AudioObservation) any { return o.SourceType }},
		{"介质标题", "Bonus Disc", []string{"DISCSUBTITLE"}, []string{"TSST", "TXXX:DISCSUBTITLE"}, []string{"----:DISCSUBTITLE"}, "",
			"Bonus Disc", func(o AudioObservation) any { return o.MediumTitle }},
		{"流派", "Rock", []string{"GENRE"}, []string{"TCON"}, []string{"©gen"}, "IGNR",
			[]string{"Rock"}, func(o AudioObservation) any { return o.Genres }},
		{"年份", "2024-03-14", []string{"DATE"}, []string{"TDRC"}, []string{"©day"}, "ICRD",
			2024, func(o AudioObservation) any { return o.Year }},
		{"曲号", "7", []string{"TRACKNUMBER"}, []string{"TRCK"}, []string{"----:TRACKNUMBER"}, "ITRK",
			7, func(o AudioObservation) any { return o.TrackNumber }},
		{"地区", "JP", []string{"RELEASECOUNTRY", "MUSICBRAINZ ALBUM RELEASE COUNTRY"}, []string{"TXXX:MusicBrainz Album Release Country", "TXXX:RELEASECOUNTRY"}, []string{"----:RELEASECOUNTRY"}, "ICNT",
			"JP", func(o AudioObservation) any { return o.Country }},
		{"语言", "jpn", []string{"LANGUAGE"}, []string{"TLAN", "TXXX:LANGUAGE"}, []string{"----:LANGUAGE"}, "ILNG",
			"jpn", func(o AudioObservation) any { return o.Language }},
		{"文字", "Jpan", []string{"SCRIPT"}, []string{"TXXX:SCRIPT"}, []string{"----:SCRIPT"}, "",
			"Jpan", func(o AudioObservation) any { return o.Script }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			for _, format := range localFieldTagFormats {
				keys := tc.comments
				if slices.Contains(localFieldID3Formats, format) {
					keys = tc.id3
				} else if format == "m4a" {
					keys = tc.mp4
				}
				for _, key := range keys {
					t.Run(format+"/"+key, func(t *testing.T) {
						got := localFieldFixture(t, format, 4, identifierTag{key, tc.value})
						if value := tc.read(got); !reflect.DeepEqual(value, tc.want) {
							t.Errorf("%s=%q 解析为 %v，期望 %v", key, tc.value, value, tc.want)
						}
					})
				}
			}
			if tc.wav != "" {
				t.Run("wav-info/"+tc.wav, func(t *testing.T) {
					got := localFieldFixture(t, "wav-info", 0, identifierTag{tc.wav, tc.value})
					if value := tc.read(got); !reflect.DeepEqual(value, tc.want) {
						t.Errorf("%s=%q 解析为 %v，期望 %v", tc.wav, tc.value, value, tc.want)
					}
				})
			}
		})
	}
}

func TestLocalFieldCoverageCreditsArtistsAndBootleg(t *testing.T) {
	for _, format := range localFieldTagFormats {
		t.Run(format, func(t *testing.T) {
			prefix, artistsKey := "", "ARTISTS"
			if slices.Contains(localFieldID3Formats, format) {
				prefix, artistsKey = "TXXX:", "Artists"
			} else if format == "m4a" {
				prefix = "----:"
			}
			for _, statusKey := range []string{"RELEASESTATUS", "MusicBrainz Album Status", "MUSICBRAINZ_ALBUMSTATUS"} {
				t.Run(statusKey, func(t *testing.T) {
					got := localFieldFixture(t, format, 4,
						identifierTag{prefix + artistsKey, "Synthetic Artist"}, identifierTag{prefix + statusKey, "bootleg"})
					if got.Status != "bootleg" || got.ScanTags == nil || got.ScanTags.Bootleg == nil || !*got.ScanTags.Bootleg {
						t.Errorf("%s=bootleg 解析为状态 %q、快照 %+v", statusKey, got.Status, got.ScanTags)
					}
					want := metadata.ArtistTagEvidence{Role: "track_artist", TagKey: prefix + "ARTISTS", RawValue: "Synthetic Artist", SourceKind: got.SourceKind}
					if got.Artist != "Synthetic Artist" || !slices.Equal(got.ArtistTagEvidence, []metadata.ArtistTagEvidence{want}) {
						t.Errorf("ARTISTS 解析为艺人 %q、证据 %+v，期望 %+v", got.Artist, got.ArtistTagEvidence, want)
					}
				})
			}
		})
	}

	for _, tc := range []struct {
		format, key, role, detail string
	}{
		{"mp3", "TPE4", "producer", "remix"},
		{"wav", "TPE4", "producer", "remix"},
		{"aiff", "TPE4", "producer", "remix"},
		{"wav-info", "IMUS", "composer", ""},
		{"wav-info", "IENG", "producer", "recording"},
	} {
		t.Run(tc.format+"/"+tc.key, func(t *testing.T) {
			got := localFieldFixture(t, tc.format, 4, identifierTag{tc.key, "Synthetic Credit"})
			want := []metadata.Credit{{Role: tc.role, Name: "Synthetic Credit", Detail: tc.detail, Source: "tag"}}
			if !slices.Equal(got.Credits, want) {
				t.Errorf("%s 署名 = %+v，期望 %+v", tc.key, got.Credits, want)
			}
		})
	}
}

func TestLocalFieldCoverageISRC(t *testing.T) {
	const raw = "gb-a1b-25-00003"
	for _, tc := range []struct {
		format, key string
	}{
		{"flac", "ISRC"}, {"ogg", "ISRC"}, {"ape", "ISRC"}, {"mp3", "TXXX:ISRC"}, {"mp3", "TSRC"},
		{"wav", "TXXX:ISRC"}, {"wav", "TSRC"}, {"aiff", "TXXX:ISRC"}, {"aiff", "TSRC"}, {"m4a", "----:ISRC"},
	} {
		t.Run(tc.format+"/"+tc.key, func(t *testing.T) {
			got := localFieldFixture(t, tc.format, 4, identifierTag{tc.key, raw})
			if got.ISRC != raw {
				t.Errorf("%s=%q 的 ISRC = %q，期望 %q", tc.key, raw, got.ISRC, raw)
			}
			requireParsedIdentifiers(t, got, metadata.Identifier{Kind: "isrc", Value: "GBA1B2500003"})
		})
	}
}

func TestLocalFieldCoverageTagPriority(t *testing.T) {
	for _, format := range localFieldTagFormats {
		t.Run(format, func(t *testing.T) {
			prefix := ""
			publishers := []string{"PUBLISHER", "ORGANIZATION"}
			if slices.Contains(localFieldID3Formats, format) {
				prefix = "TXXX:"
				publishers = []string{"TXXX:PUBLISHER", "TPUB", "TXXX:ORGANIZATION"}
			} else if format == "m4a" {
				prefix = "----:"
				publishers = []string{"----:PUBLISHER", "©pub", "----:ORGANIZATION"}
			}
			for _, publisher := range publishers {
				for _, input := range [][]identifierTag{
					{{prefix + "LABEL", "Label"}, {publisher, "Publisher"}},
					{{publisher, "Publisher"}, {prefix + "LABEL", "Label"}},
				} {
					t.Run(publisher+"/"+input[0].value, func(t *testing.T) {
						tags := append(input, identifierTag{prefix + "CATALOGNUMBER", "FIRST-001"}, identifierTag{prefix + "CATALOGNUMBER", "SECOND-002"})
						got := localFieldFixture(t, format, 4, tags...)
						if got.Label != "Label" || got.Catalog != "FIRST-001" {
							t.Errorf("输入 %v，厂牌/目录号 = %q/%q，期望 Label/FIRST-001", tags, got.Label, got.Catalog)
						}
					})
				}
			}
		})
	}
}

func TestLocalFieldCoverageDates(t *testing.T) {
	for _, format := range localFieldTagFormats {
		t.Run(format, func(t *testing.T) {
			dateKey, prefix, otherDate, otherOriginal := "DATE", "", "TDRC", "TDOR"
			if slices.Contains(localFieldID3Formats, format) {
				dateKey, prefix = "TXXX:DATE", "TXXX:"
			} else if format == "m4a" {
				dateKey, prefix, otherDate, otherOriginal = "©day", "----:", "----:TDRC", "----:TDOR"
			}
			tags := []identifierTag{
				{dateKey, "2024-03-14"}, {otherDate, "2010"}, {prefix + "ORIGINALDATE", "1998-09"},
				{otherOriginal, "1997"}, {prefix + "ORIGINALYEAR", "1996"},
			}
			for range 2 {
				got := localFieldFixture(t, format, 4, tags...)
				if got.Year != 2024 || got.ScanTags == nil ||
					!reflect.DeepEqual(got.ScanTags.ReleaseDate, &metadata.ScanDate{Year: 2024, Month: 3, Day: 14}) ||
					!reflect.DeepEqual(got.ScanTags.OriginalReleaseDate, &metadata.ScanDate{Year: 1998, Month: 9}) {
					t.Errorf("输入 %v，年份 = %d、日期快照 = %+v", tags, got.Year, got.ScanTags)
				}
				slices.Reverse(tags)
			}
		})
	}
	for _, format := range localFieldID3Formats {
		t.Run(format+"/TYER+TDAT", func(t *testing.T) {
			got := localFieldFixture(t, format, 3, identifierTag{"TDAT", "1403"}, identifierTag{"TYER", "2024"})
			want := &metadata.ScanDate{Year: 2024, Month: 3, Day: 14}
			if got.Year != 2024 || got.ScanTags == nil || !reflect.DeepEqual(got.ScanTags.ReleaseDate, want) {
				t.Errorf("TYER=2024 和 TDAT=1403 解析为年份 %d、快照 %+v，期望日期 %+v", got.Year, got.ScanTags, want)
			}
		})
	}
}

func TestLocalFieldCoverageM4ANumbersAndGenre(t *testing.T) {
	t.Run("空原子总数回退", func(t *testing.T) {
		items := bytes.Join([][]byte{
			localFieldMP4Number("trkn", 2, 0), localFieldMP4Number("disk", 3, 0),
			repairM4AFreeform("TRACKTOTAL", "12"), repairM4AFreeform("DISCTOTAL", "4"),
		}, nil)
		got := readRawTagFixture(t, "totals.m4a", localFieldM4A(items))
		if got.TrackNumber != 2 || got.DiscNumber != 3 || got.ScanTags == nil || got.ScanTags.TrackTotal != 12 || got.ScanTags.DiscTotal != 4 {
			t.Errorf("轨/碟号 = %d/%d，总数快照 = %+v，期望轨/碟号 2/3、总数 12/4", got.TrackNumber, got.DiscNumber, got.ScanTags)
		}
		want := []RawTag{{Key: "----:com.apple.iTunes:TRACKTOTAL", Value: "12"}, {Key: "----:com.apple.iTunes:DISCTOTAL", Value: "4"}}
		if !slices.Equal(got.RawTags, want) {
			t.Errorf("原始总数标签 = %+v，期望 %+v", got.RawTags, want)
		}
	})

	for _, tc := range []struct {
		raw, media  string
		disc, total int
		inferred    bool
	}{
		{"Vinyl", "Vinyl", 1, 0, true},
		{"CD/SACD", "CD/SACD", 1, 0, true},
		{"3", "", 3, 0, false},
		{"3/4", "", 3, 4, false},
	} {
		t.Run("MEDIA="+tc.raw, func(t *testing.T) {
			got := localFieldFixture(t, "m4a", 0, identifierTag{"----:MEDIA", tc.raw})
			total := 0
			if got.ScanTags != nil {
				total = got.ScanTags.DiscTotal
			}
			inferred := got.InferredFields["disc_number"]
			if got.MediaType != tc.media || got.DiscNumber != tc.disc || total != tc.total || inferred != tc.inferred {
				t.Errorf("介质/碟号/碟数/碟号推断 = %q/%d/%d/%t，期望 %q/%d/%d/%t", got.MediaType, got.DiscNumber, total, inferred, tc.media, tc.disc, tc.total, tc.inferred)
			}
		})
	}

	t.Run("数字流派", func(t *testing.T) {
		numeric := repairM4AAtom("gnre", repairM4AData(0, []byte{0, 18}))
		text := repairM4AAtom("\xa9gen", repairM4AData(1, []byte("Jazz")))
		for _, tc := range []struct {
			atoms []byte
			want  string
		}{
			{numeric, "Rock"}, {bytes.Join([][]byte{numeric, text}, nil), "Jazz"}, {bytes.Join([][]byte{text, numeric}, nil), "Jazz"},
		} {
			got := readRawTagFixture(t, "genre.m4a", localFieldM4A(tc.atoms))
			if !slices.Equal(got.Genres, []string{tc.want}) {
				t.Errorf("gnre=18 的流派 = %v，期望 [%s]", got.Genres, tc.want)
			}
		}
	})
}

func localFieldMP4Number(key string, number, total uint16) []byte {
	data := make([]byte, 8)
	binary.BigEndian.PutUint16(data[2:4], number)
	binary.BigEndian.PutUint16(data[4:6], total)
	return repairM4AAtom(key, repairM4AData(0, data))
}

func localFieldM4A(items []byte) []byte {
	return append(testM4AFtyp(), repairM4AMoovWithTagItems("alac", 2, 16, 44100, 88200, items)...)
}
