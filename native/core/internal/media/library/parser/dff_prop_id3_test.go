package parser

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/dsdio"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/dsdio/dst/dsttest"
)

func TestDFFSoundPropertyID3Tags(t *testing.T) {
	wantRaw := []RawTag{
		{Key: "TIT2", Value: "Property title"},
		{Key: "TPE1", Value: "Property artist"},
		{Key: "TRCK", Value: "7/12"},
		{Key: "TYER", Value: "2024"},
		{Key: "TCON", Value: "Jazz"},
	}
	const major = 3
	var frames [][]byte
	for _, tag := range wantRaw {
		frames = append(frames, identifierID3Text(major, tag.Key, tag.Value))
	}
	id3 := dsdTestDFFChunk("ID3 ", id3Tag(major, 0, frames...))

	payload := []byte{0x96, 0x69, 0x80, 1, 0x55, 0xaa, 0x81, 0x18}
	raw := dsdTestDFF(payload, "DSD ", "DSD ")
	format := dsttest.Format{Channels: 2, SampleRate: 2822400}
	dsd, err := dsttest.SineDSD(format, 1)
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := dsttest.DSTDFF(format, dsd, dsttest.DFFOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"未压缩", raw},
		{"DST", compressed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := dffTestWithSoundPropertyChunks(t, tc.data, id3)
			got := readRawTagFixture(t, "track.dff", data)
			if got.Title != "Property title" || got.Artist != "Property artist" || got.TrackNumber != 7 || got.Year != 2024 || !slices.Equal(got.Genres, []string{"Jazz"}) {
				t.Errorf("标签错误：标题 %q，艺人 %q，音轨号 %d，年份 %d，流派 %v", got.Title, got.Artist, got.TrackNumber, got.Year, got.Genres)
			}
			if !slices.Equal(got.RawTags, wantRaw) || got.RawTagsTruncated {
				t.Errorf("RawTags = %+v，期望 %+v，截断 = %t", got.RawTags, wantRaw, got.RawTagsTruncated)
			}
		})
	}
}

func TestDFFTopLevelID3TakesPriorityOverSoundPropertyID3(t *testing.T) {
	payload := []byte{0x96, 0x69, 0x80, 1, 0x55, 0xaa, 0x81, 0x18}
	top := dsdTestDFFChunk("ID3 ", dsdTestID3("顶层标题", "顶层艺人"))
	property := dsdTestDFFChunk("ID3 ", id3Tag(3, 0,
		identifierID3Text(3, "TIT2", "Property title"),
		identifierID3Text(3, "TPE1", "Property artist"),
		identifierID3Text(3, "TYER", "2024"),
	))
	topOnly := dsdTestDFF(payload, "DSD ", "DSD ", top)
	wantRaw := []RawTag{{Key: "TIT2", Value: "顶层标题"}, {Key: "TPE1", Value: "顶层艺人"}}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"仅顶层", topOnly},
		{"顶层和 PROP 并存", dffTestWithSoundPropertyChunks(t, topOnly, property)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readRawTagFixture(t, "track.dff", tc.data)
			dsdTestObservation(t, got, "dff_diin", "dff", 32, "顶层标题", "顶层艺人")
			if got.Year != 0 {
				t.Errorf("年份 = %d，期望顶层 ID3 缺失的年份保持为空", got.Year)
			}
			if !slices.Equal(got.RawTags, wantRaw) || got.RawTagsTruncated {
				t.Errorf("RawTags = %+v，期望仅收录顶层帧 %+v，截断 = %t", got.RawTags, wantRaw, got.RawTagsTruncated)
			}
		})
	}
}

func TestDFFRejectsDuplicateID3AtSameLocation(t *testing.T) {
	payload := []byte{0x96, 0x69, 0x80, 1, 0x55, 0xaa, 0x81, 0x18}
	first := dsdTestDFFChunk("ID3 ", dsdTestID3("第一份标题", ""))
	second := dsdTestDFFChunk("ID3 ", dsdTestID3("第二份标题", ""))
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"PROP 内重复", dffTestWithSoundPropertyChunks(t, dsdTestDFF(payload, "DSD ", "DSD "), first, second)},
		{"顶层重复", dsdTestDFF(payload, "DSD ", "DSD ", first, second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseAudioFile(writeFingerprintFixture(t, "track.dff", tc.data))
			if err == nil || !strings.Contains(err.Error(), "duplicate DFF ID3 chunk") {
				t.Fatalf("期望 DFF ID3 块重复错误，实际为 %v", err)
			}
		})
	}
}

func TestDFFSoundPropertyID3TakesPriorityOverDIIN(t *testing.T) {
	payload := []byte{0x96, 0x69, 0x80, 1, 0x55, 0xaa, 0x81, 0x18}
	diin := dsdTestDIIN("DIIN 标题", "DIIN 艺人")
	base := dsdTestDFF(payload, "DSD ", "DSD ", diin)
	for _, tc := range []struct {
		name, id3Title, id3Artist string
		title, artist             string
		rawID3                    RawTag
	}{
		{"DIIN 补艺人", "ID3 标题", "", "ID3 标题", "DIIN 艺人", RawTag{Key: "TIT2", Value: "ID3 标题"}},
		{"DIIN 补标题", "", "ID3 艺人", "DIIN 标题", "ID3 艺人", RawTag{Key: "TPE1", Value: "ID3 艺人"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id3 := dsdTestDFFChunk("ID3 ", dsdTestID3(tc.id3Title, tc.id3Artist))
			data := dffTestWithSoundPropertyChunks(t, base, id3)
			got := readRawTagFixture(t, "track.dff", data)
			dsdTestObservation(t, got, "dff_diin", "dff", 32, tc.title, tc.artist)
			wantRaw := []RawTag{tc.rawID3, {Key: "DITI", Value: "DIIN 标题"}, {Key: "DIAR", Value: "DIIN 艺人"}}
			if !slices.Equal(got.RawTags, wantRaw) || got.RawTagsTruncated {
				t.Errorf("RawTags = %+v，期望 %+v，截断 = %t", got.RawTags, wantRaw, got.RawTagsTruncated)
			}
		})
	}
}

// dffTestWithSoundPropertyChunks 在夹具的声音属性中追加子块，并重算 PROP 和 FRM8 的长度。
func dffTestWithSoundPropertyChunks(t *testing.T, data []byte, children ...[]byte) []byte {
	t.Helper()
	const chunkHeaderSize = 12
	var property dsdio.Chunk
	formEnd := chunkHeaderSize + int64(binary.BigEndian.Uint64(data[4:12]))
	err := dsdio.WalkDFFChunks(bytes.NewReader(data), 16, formEnd, func(chunk dsdio.Chunk) error {
		if chunk.ID == "PROP" {
			property = chunk
		}
		return nil
	})
	if err != nil || property.ID == "" {
		t.Fatalf("DFF 夹具缺少有效 PROP 块：%v", err)
	}
	propertyBody := append(bytes.Clone(data[property.Start:property.End]), bytes.Join(children, nil)...)
	propertyEnd := property.End + (property.End-property.Start)%2
	form := bytes.Join([][]byte{
		data[chunkHeaderSize : property.Start-chunkHeaderSize],
		dsdTestDFFChunk("PROP", propertyBody),
		data[propertyEnd:formEnd],
	}, nil)
	return dsdTestDFFChunk("FRM8", form)
}
