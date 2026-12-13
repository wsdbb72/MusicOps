package wavflac

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"unicode/utf8"
)

func TestID3AndWAVTextProduceValidUTF8(t *testing.T) {
	// ID3v2 编码 0（ISO-8859-1）含 0xE9 ('é')，必须转为合法 UTF-8。
	got := id3Text([]byte{0, 'C', 'a', 'f', 0xE9})
	if !utf8.ValidString(got) || got != "Café" {
		t.Fatalf("id3Text latin1 got %q (valid=%v), want %q", got, utf8.ValidString(got), "Café")
	}

	// ID3v2 COMM 编码 0（ISO-8859-1）同样必须产出合法 UTF-8。
	comm := id3Comm([]byte{0, 'e', 'n', 'g', 0, 'N', 'a', 0xEF, 'v', 'e'})
	if !utf8.ValidString(comm) || comm != "Naïve" {
		t.Fatalf("id3Comm latin1 got %q (valid=%v), want %q", comm, utf8.ValidString(comm), "Naïve")
	}

	// WAV LIST/bext 非 UTF-8 字节也必须转为合法 UTF-8。
	wavText := decodeWAVText([]byte{'M', 0xFC, 'n', 'c', 'h', 'e', 'n'})
	if !utf8.ValidString(wavText) || wavText != "München" {
		t.Fatalf("decodeWAVText got %q (valid=%v), want %q", wavText, utf8.ValidString(wavText), "München")
	}
}

func TestWriteBlockRejectsOversizedPayload(t *testing.T) {
	var buf bytes.Buffer
	oversized := make([]byte, maxFLACBlockBytes+1)
	if err := writeBlock(&buf, 4, oversized, false); err == nil {
		t.Fatal("expected error for payload > 24-bit FLAC block size")
	}
	if buf.Len() != 0 {
		t.Fatalf("expected nothing written on oversized block, wrote %d bytes", buf.Len())
	}
}

func TestWriteCanonicalNonMultipleOf8BitDepths(t *testing.T) {
	for _, tc := range []struct {
		bits   int
		sample int32
		width  int
	}{
		{bits: 12, sample: 0x07AB, width: 2},
		{bits: 20, sample: 0x054321, width: 3},
	} {
		dst := make([]byte, tc.width)
		writeCanonical(dst, tc.sample, tc.bits)
		if dst[0] != byte(tc.sample) {
			t.Fatalf("bits=%d: unexpected lsb %x", tc.bits, dst[0])
		}
	}
}

func TestOversizedWAVMetadataChunksAreBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fake.wav")
	if err := os.WriteFile(path, make([]byte, 64), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var info Info
	if err := readFormat(f, 0, maxWAVFormatChunkBytes+1, &info); err == nil {
		t.Fatal("expected oversized fmt chunk to be refused")
	}

	var tags Tags
	// 超大 LIST / ID3 块应直接跳过，不触发大内存分配。
	readLIST(f, 0, maxWAVLISTChunkBytes+1, &tags)
	readID3(f, 0, maxWAVID3ChunkBytes+1, &tags)

	// bext 只读前 346 字节，即使声明极大 size 也不分配大缓冲。
	bextPath := filepath.Join(t.TempDir(), "bext.bin")
	bextData := make([]byte, 400)
	copy(bextData[0:], []byte("bext comment"))
	copy(bextData[320:], []byte("2025-01-01"))
	if err := os.WriteFile(bextPath, bextData, 0o600); err != nil {
		t.Fatal(err)
	}
	bf, err := os.Open(bextPath)
	if err != nil {
		t.Fatal(err)
	}
	defer bf.Close()
	readBext(bf, 0, 1<<30, &tags)
	if tags.Comment != "bext comment" || tags.Date != "2025-01-01" {
		t.Fatalf("unexpected bext tags: %+v", tags)
	}
	_ = binary.LittleEndian
}
