package parser

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser/parsertest"
)

func TestOpenedAudioFileRawTagsByFormat(t *testing.T) {
	const lyrics = "合成歌词"
	picture := artworkPNG(t, 1, color.NRGBA{R: 255, A: 255})
	pictureBlock := parsertest.FLACPicture(3, "image/png", 1, 1, picture)
	comments := []string{
		"TITLE=Title",
		"Rip_Source=  第一版  ",
		"lYrIcS=" + lyrics,
		"mEtAdAtA_bLoCk_PiCtUrE=" + base64.StdEncoding.EncodeToString(pictureBlock),
		"Rip_Invalid=\xff",
		"Rip_Source=第二版\n附记",
	}
	vorbisTags := []RawTag{
		{Key: "TITLE", Value: "Title"},
		{Key: "Rip_Source", Value: "  第一版  "},
		{Key: "Rip_Source", Value: "第二版\n附记"},
	}

	const major = 4
	id3Text := func(key, text string) []byte {
		return id3Frame(major, key, [2]byte{}, append([]byte{3}, text...))
	}
	id3 := id3Tag(major, 0,
		titleFrame(major, "Title"),
		id3Text("TXXX", "Rip_Source\x00  第一版  \x00第二版"),
		id3Frame(major, "COMM", [2]byte{}, usltPayload(3, []byte("Rip notes"), []byte("合成注释"))),
		id3Frame(major, "USLT", [2]byte{}, usltPayload(3, nil, []byte(lyrics))),
		id3Frame(major, "SYLT", [2]byte{}, []byte("\x03eng\x02\x01\x00合成同步歌词\x00\x00\x00\x00\x00")),
		id3Text("TXXX", "UnSyNcEdLyRiCs\x00"+lyrics),
		artworkAPIC(major, 3, picture),
		id3Text("TXXX", "Rip_Invalid\x00\xff"),
		id3Text("TXXX", "Rip_Source\x00第三版"),
	)
	id3Tags := []RawTag{
		{Key: "TIT2", Value: "Title"},
		{Key: "TXXX:Rip_Source", Value: "  第一版  "},
		{Key: "TXXX:Rip_Source", Value: "第二版"},
		{Key: "COMM:eng:Rip notes", Value: "合成注释"},
		{Key: "TXXX:Rip_Source", Value: "第三版"},
	}

	m4a := lyricsM4A("alac", bytes.Join([][]byte{
		repairM4AFreeform("Rip_Source", "  第一版  "),
		repairM4AAtom(m4aLyricsItem, repairM4AData(1, []byte(lyrics))),
		repairM4AFreeform("Lyrics", lyrics),
		repairM4AAtom("ripp", bytes.Join([][]byte{
			repairM4AData(1, []byte("第二版")),
			repairM4AData(2, repairUTF16("第三版", false)),
			repairM4AData(1, []byte{0xff}),
			repairM4AData(13, picture),
		}, nil)),
		repairM4AFreeform("Rip_Source", "第四版"),
	}, nil))
	m4aTags := []RawTag{
		{Key: "©nam", Value: "Title"},
		{Key: "©ART", Value: "Artist"},
		{Key: "©alb", Value: "Album"},
		{Key: "----:com.apple.iTunes:Rip_Source", Value: "  第一版  "},
		{Key: "ripp", Value: "第二版"},
		{Key: "ripp", Value: "第三版"},
		{Key: "----:com.apple.iTunes:Rip_Source", Value: "第四版"},
	}

	apev2 := parsertest.APEv2(2000, false,
		parsertest.APEv2Item{Key: "Title", Value: []byte("Title")},
		parsertest.APEv2Item{Key: "Rip_Source", Value: []byte("  第一版  \x00第二版")},
		parsertest.APEv2Item{Key: "LyRiCs", Value: []byte(lyrics)},
		parsertest.APEv2Item{Key: "Cover Art (Front)", Flags: 2, Value: append([]byte("cover.png\x00"), picture...)},
		parsertest.APEv2Item{Key: "Rip_Binary", Flags: 2, Value: []byte("即使内容看起来像文本也要排除")},
		parsertest.APEv2Item{Key: "Rip_Link", Flags: 4, Value: []byte("https://example.invalid/notes")},
		parsertest.APEv2Item{Key: "Rip_Notes", Value: []byte("第三版")},
	)
	apeTags := []RawTag{
		{Key: "Title", Value: "Title"},
		{Key: "Rip_Source", Value: "  第一版  "},
		{Key: "Rip_Source", Value: "第二版"},
		{Key: "Rip_Notes", Value: "第三版"},
	}

	for _, tc := range []struct {
		name string
		data []byte
		want []RawTag
	}{
		{"track.flac", parsertest.FLACWithComments(t, comments), vorbisTags},
		{"track.ogg", lyricsVorbisStream(comments...), vorbisTags},
		{"track.opus", lyricsOpusStream(comments...), vorbisTags},
		{"track.mp3", append(id3, testMP3Frames(bytes.Repeat([]byte{0x11}, 100))...), id3Tags},
		{"track.m4a", m4a, m4aTags},
		{"track.ape", append(parsertest.APE([16]byte{}, []byte{1, 2}), apev2...), apeTags},
		{"track.wv", append(parsertest.WavPackBlock(wavpackStereo44100, 4410, 4410, parsertest.WavPackMetadata(0x0a, []byte{1, 2})), apev2...), apeTags},
		{"track.aiff", parsertest.AIFF("", 44100, 16, 2, 4410, []byte{1, 2},
			parsertest.AIFFChunk("NAME", []byte("容器标题")), parsertest.AIFFChunk("ID3 ", id3),
			parsertest.AIFFChunk("AUTH", []byte("容器署名"))),
			append(append([]RawTag{{Key: "NAME", Value: "容器标题"}}, id3Tags...), RawTag{Key: "AUTH", Value: "容器署名"})},
		{"track.dsf", dsdTestDSF(make([]byte, 8192), id3, 92+8192), id3Tags},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readRawTagFixture(t, tc.name, tc.data)
			if got.Title != "Title" || got.Lyrics != lyrics || len(got.Artwork) == 0 {
				t.Fatalf("夹具应解析出标题、歌词与封面，实际标题=%q，歌词=%q，封面=%d 字节", got.Title, got.Lyrics, len(got.Artwork))
			}
			if !slices.Equal(got.RawTags, tc.want) || got.RawTagsTruncated {
				t.Errorf("raw_tags = %+v，期望 %+v，整体截断=%v", got.RawTags, tc.want, got.RawTagsTruncated)
			}
		})
	}
}

func TestOpenedAudioFileRawTagLimits(t *testing.T) {
	const valueLimit = 2 << 10
	t.Run("单值按 UTF-8 字节截断", func(t *testing.T) {
		exact := strings.Repeat("a", valueLimit)
		multibyte := strings.Repeat("a", valueLimit-1)
		data := parsertest.FLACWithComments(t, []string{"Exact=" + exact, "Long=" + multibyte + "音", "After=后续标签"})
		got := readRawTagFixture(t, "limits.flac", data)
		want := []RawTag{
			{Key: "Exact", Value: exact},
			{Key: "Long", Value: multibyte, Truncated: true},
			{Key: "After", Value: "后续标签"},
		}
		if !slices.Equal(got.RawTags, want) || got.RawTagsTruncated {
			t.Errorf("单值限额实际标签数=%d，整体截断=%v；期望三个标签，仅第二项在完整字符处截断", len(got.RawTags), got.RawTagsTruncated)
		}
	})

	const countLimit = 500
	countTags := make([]RawTag, countLimit)
	for i := range countTags {
		countTags[i] = RawTag{Key: "Rip_Source", Value: fmt.Sprintf("版次 %d", i)}
	}
	const byteLimit = 64 << 10
	byteTags := make([]RawTag, byteLimit/(valueLimit+len("X")))
	for i := range byteTags {
		byteTags[i] = RawTag{Key: "X", Value: strings.Repeat("a", valueLimit)}
	}
	byteTags = append(byteTags, RawTag{Key: "Y", Value: strings.Repeat("b", byteLimit-len(byteTags)*(valueLimit+len("X"))-len("Y"))})

	for _, tc := range []struct {
		name string
		tags []RawTag
	}{
		{"最多 500 项", countTags},
		{"键和值合计最多 64 KiB", byteTags},
	} {
		t.Run(tc.name, func(t *testing.T) {
			comments := make([]string, 0, len(tc.tags))
			for _, tag := range tc.tags {
				comments = append(comments, tag.Key+"="+tag.Value)
			}
			for _, overflow := range []bool{false, true} {
				t.Run(fmt.Sprintf("超限=%t", overflow), func(t *testing.T) {
					entries := slices.Clone(comments)
					entries = append(entries, "Lyrics=过滤项不占配额", "Invalid=\xff")
					if overflow {
						entries = append(entries, "After=超限项")
					}
					got := readRawTagFixture(t, "limits.flac", parsertest.FLACWithComments(t, entries))
					if !slices.Equal(got.RawTags, tc.tags) || got.RawTagsTruncated != overflow {
						t.Errorf("raw_tags 项数=%d，整体截断=%v；期望完整保留前 %d 项，整体截断=%v", len(got.RawTags), got.RawTagsTruncated, len(tc.tags), overflow)
					}
				})
			}
		})
	}
}

func TestOpenedAudioFileRawTagsAPEv2Overflow(t *testing.T) {
	const rawLimit = 500
	for _, count := range []int{501, 1025} {
		t.Run(fmt.Sprintf("%d项", count), func(t *testing.T) {
			items := make([]parsertest.APEv2Item, count)
			want := make([]RawTag, rawLimit)
			for i := range items {
				key := fmt.Sprintf("Rip_%04d", i)
				items[i] = parsertest.APEv2Item{Key: key, Value: []byte("版次")}
				if i < rawLimit {
					want[i] = RawTag{Key: key, Value: "版次"}
				}
			}
			data := append(parsertest.APE([16]byte{}, []byte{1, 2}), parsertest.APEv2(2000, false, items...)...)
			got := readRawTagFixture(t, "limits.ape", data)
			if !slices.Equal(got.RawTags, want) || !got.RawTagsTruncated {
				t.Errorf("APEv2 原始标签项数=%d，整体截断=%v；期望按原顺序保留前 %d 项并标记截断", len(got.RawTags), got.RawTagsTruncated, rawLimit)
			}
		})
	}
}

func readRawTagFixture(t *testing.T, name string, data []byte) AudioObservation {
	t.Helper()
	file, err := os.Open(writeFingerprintFixture(t, name, data))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	got, err := ParseOpenedAudioFileWithRawTags(file, name)
	if err != nil {
		t.Fatalf("收集原始标签：%v", err)
	}
	plain, err := ParseOpenedAudioFile(file, name)
	if err != nil {
		t.Fatalf("扫描解析：%v", err)
	}
	if plain.RawTags != nil || plain.RawTagsTruncated {
		t.Error("扫描解析应关闭原始标签收集")
	}
	withRawJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	plainJSON, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(withRawJSON, plainJSON) {
		t.Errorf("两条入口产生的解析缓存 JSON 不同\n收集：%s\n扫描：%s", withRawJSON, plainJSON)
	}
	return got
}
