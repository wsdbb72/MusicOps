package dsttest

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestFFmpegDST(t *testing.T) {
	ffmpeg := os.Getenv("MUSICOPS_TEST_FFMPEG")
	if ffmpeg == "" {
		t.Skip("未设置 MUSICOPS_TEST_FFMPEG")
	}
	for _, tc := range CompressionCases() {
		t.Run(tc.Name, func(t *testing.T) {
			f := Format{tc.Channels, 44100 * tc.Multiple}
			data, err := SineDSD(f, 2)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := RawDFF(f, data, Tags{})
			if err != nil {
				t.Fatal(err)
			}
			compressed, err := DSTDFF(f, data, tc.Options)
			if err != nil {
				t.Fatal(err)
			}
			want := readFFmpeg(t, ffmpeg, "raw.dff", raw, "-f", "f32le")
			got := readFFmpeg(t, ffmpeg, "dst.dff", compressed, "-f", "f32le")
			if len(want) != len(data)*4 || len(got) != len(want) {
				t.Fatalf("PCM 长度：DST %d，DSD %d，期望 %d", len(got), len(want), len(data)*4)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("PCM 第 %d 字节不同：DST %02x，DSD %02x", i, got[i], want[i])
				}
			}
		})
	}
}

// FFmpeg 7.1.1 的 dstdec.c 连续复制原样负载，随即以四倍步长取样转 PCM。
// 直接从解复用器取出帧，独立核对原样标志和每个声道的每个 DSD 字节。
func TestFFmpegUncompressedPackets(t *testing.T) {
	ffmpeg := os.Getenv("MUSICOPS_TEST_FFMPEG")
	if ffmpeg == "" {
		t.Skip("未设置 MUSICOPS_TEST_FFMPEG")
	}
	f := Format{2, 44100 * 64}
	data, err := SineDSD(f, 2)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := DSTDFF(f, data, DFFOptions{Frames: []FrameOptions{{Uncompressed: true}}, CRC: true, Index: true})
	if err != nil {
		t.Fatal(err)
	}
	got := readFFmpeg(t, ffmpeg, "dst.dff", dst, "-c:a", "copy", "-f", "data")
	stride := f.FrameBytes() * f.Channels
	if len(got) != len(data)+2 {
		t.Fatalf("两个原样包共 %d 字节", len(got))
	}
	for i := range 2 {
		pkt := got[i*(stride+1) : (i+1)*(stride+1)]
		if pkt[0] != 0 || !bytes.Equal(pkt[1:], data[i*stride:(i+1)*stride]) {
			t.Fatalf("第 %d 帧的标志或 DSD 负载不符", i)
		}
	}
}

func readFFmpeg(t *testing.T, ffmpeg, name string, file []byte, outputArgs ...string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, file, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	args := []string{"-nostdin", "-v", "error", "-xerror", "-i", path, "-map", "0:a:0"}
	args = append(args, outputArgs...)
	cmd := exec.CommandContext(ctx, ffmpeg, append(args, "-")...)
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s 解码失败：%v，%s", name, err, &diagnostics)
	}
	return out
}
