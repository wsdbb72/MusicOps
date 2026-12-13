package flactags

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteToStreamsAudioAndPreservesPayload(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "track.flac")

	// 构造最小合法 FLAC（fLaC + STREAMINFO + 音频字节）
	var raw bytes.Buffer
	raw.WriteString(flacMagic)
	streamInfo := make([]byte, streamInfoSize)
	streamInfo[0], streamInfo[1] = 0x10, 0x00 // min block size 4096
	streamInfo[2], streamInfo[3] = 0x10, 0x00 // max block size 4096
	// sample rate 44100 (0x0ac44), 2 ch, 16 bps
	streamInfo[10] = 0x0a
	streamInfo[11] = 0xc4
	streamInfo[12] = 0x42
	streamInfo[13] = 0xf0
	raw.Write([]byte{0x80 | blockStreamInfo, 0, 0, streamInfoSize})
	raw.Write(streamInfo)
	audioPayload := bytes.Repeat([]byte{0xff, 0xf8, 0x69, 0x0c}, 256)
	raw.Write(audioPayload)

	if err := os.WriteFile(src, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(src, Tags{
		Title:  "Streamed Song",
		Artist: "Streamed Artist",
	}); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	gotData, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	pf, err := parseFLAC(gotData)
	if err != nil {
		t.Fatalf("parseFLAC after Write failed: %v", err)
	}
	if !bytes.Equal(pf.audio, audioPayload) {
		t.Fatal("audio payload changed after streaming WriteTo")
	}
	tags, err := ReadFile(src)
	if err != nil {
		t.Fatalf("ReadFile after Write failed: %v", err)
	}
	if tags.Title != "Streamed Song" || tags.Artist != "Streamed Artist" {
		t.Fatalf("tags = %+v", tags)
	}
}
