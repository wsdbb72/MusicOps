package parser

import (
	"bytes"
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const mp3FFmpegDurationTolerance = 0.1

func TestFFmpegMP3XingDurationMatchesDecodedSamples(t *testing.T) {
	ffmpeg := os.Getenv("MUSICOPS_TEST_FFMPEG")
	if ffmpeg == "" {
		t.Skip("未设置 MUSICOPS_TEST_FFMPEG")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	path := filepath.Join(t.TempDir(), "vbr-xing.mp3")
	generateFFmpegXingMP3(t, ctx, ffmpeg, path)
	decodedSeconds := decodeFFmpegMP3Duration(t, ctx, ffmpeg, path)
	if math.Abs(decodedSeconds-10) >= 0.01 {
		t.Fatalf("解码样本时长 = %.6f 秒，期望约 10 秒", decodedSeconds)
	}
	assertMP3ScanDuration(t, path, decodedSeconds)
}

func TestFFmpegMP3首帧前有填充时匹配解码时长(t *testing.T) {
	ffmpeg := os.Getenv("MUSICOPS_TEST_FFMPEG")
	if ffmpeg == "" {
		t.Skip("未设置 MUSICOPS_TEST_FFMPEG")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	data := generateFFmpegXingMP3(t, ctx, ffmpeg, filepath.Join(t.TempDir(), "vbr-xing.mp3"))
	start, _, err := mp3AudioRange(bytes.NewReader(data), int64(len(data)))
	if err != nil || start == 0 {
		t.Fatalf("生成的 VBR MP3 缺少可跳过的前置 ID3 标签：音频起点 %d，错误 %v", start, err)
	}
	for _, tc := range []struct {
		name    string
		padding []byte
	}{
		{"4 KiB 零填充", make([]byte, 4*1024)},
		{"3 KiB 非零杂字节", bytes.Repeat([]byte{0x5a}, 3*1024)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			padded := bytes.Join([][]byte{data[:start], tc.padding, data[start:]}, nil)
			path := writeFingerprintFixture(t, "带填充的 VBR.mp3", padded)
			assertMP3ScanDuration(t, path, decodeFFmpegMP3Duration(t, ctx, ffmpeg, path))
		})
	}
}

func generateFFmpegXingMP3(t *testing.T, ctx context.Context, ffmpeg, path string) []byte {
	t.Helper()
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo:d=4",
		"-f", "lavfi", "-i", "anoisesrc=r=44100:d=6:a=0.3:seed=1",
		"-filter_complex", "[0:a][1:a]concat=n=2:v=0:a=1,aformat=channel_layouts=stereo",
		"-c:a", "libmp3lame", "-q:a", "0", path}
	if output, err := exec.CommandContext(ctx, ffmpeg, args...).CombinedOutput(); err != nil {
		t.Fatalf("生成 Xing VBR MP3：%v：%s", err, output)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data[:min(len(data), 512)], []byte("Xing")) {
		t.Fatal("生成的 VBR MP3 缺少 Xing 头")
	}
	return data
}

func decodeFFmpegMP3Duration(t *testing.T, ctx context.Context, ffmpeg, path string) float64 {
	t.Helper()
	decode := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error",
		"-i", path, "-map", "0:a:0", "-ac", "1", "-ar", "44100", "-f", "s16le", "pipe:1")
	var stderr bytes.Buffer
	decode.Stderr = &stderr
	pcm, err := decode.Output()
	if err != nil {
		t.Fatalf("解码 Xing VBR MP3：%v：%s", err, stderr.String())
	}
	return float64(len(pcm)) / (2 * 44100)
}

func assertMP3ScanDuration(t *testing.T, path string, decodedSeconds float64) {
	t.Helper()
	got, err := ParseAudioFile(path)
	if err != nil || got.Format != ".mp3" {
		t.Fatalf("解析 Xing VBR MP3：格式 %q，错误 %v", got.Format, err)
	}
	diff := math.Abs(got.DurationSeconds - decodedSeconds)
	if diff >= mp3FFmpegDurationTolerance {
		t.Fatalf("扫描时长 %.6f 秒与解码时长 %.6f 秒相差 %.6f 秒，期望 < %.1f 秒", got.DurationSeconds, decodedSeconds, diff, mp3FFmpegDurationTolerance)
	}
	t.Logf("Xing 扫描 %.6f 秒，真实解码 %.6f 秒，差值 %.6f 秒", got.DurationSeconds, decodedSeconds, diff)
}
