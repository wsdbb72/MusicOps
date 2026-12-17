package analysis

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

func TestSonicAnalyzerRealEmbedding(t *testing.T) {
	library := os.Getenv("MUSICOPS_TEST_ONNXRUNTIME")
	model := os.Getenv("MUSICOPS_TEST_SONIC_MODEL")
	heads := os.Getenv("MUSICOPS_TEST_SONIC_HEADS")
	if library == "" || model == "" || heads == "" {
		t.Skip("需要 MUSICOPS_TEST_ONNXRUNTIME、MUSICOPS_TEST_SONIC_MODEL 和 MUSICOPS_TEST_SONIC_HEADS")
	}
	library, err := filepath.Abs(library)
	if err != nil {
		t.Fatal(err)
	}
	model, err = filepath.Abs(model)
	if err != nil {
		t.Fatal(err)
	}
	ffmpeg := os.Getenv("MUSICOPS_TEST_FFMPEG")
	if ffmpeg == "" {
		ffmpeg, err = exec.LookPath("ffmpeg")
		if err != nil {
			t.Fatal(err)
		}
	}

	dir := t.TempDir()
	bin := filepath.Join(dir, "musicops-embed")
	libDir := filepath.Dir(library)
	include := filepath.Join(filepath.Dir(libDir), "include")
	build := exec.CommandContext(t.Context(), "go", "build", "-tags", "onnxruntime", "-o", bin, "../../../cmd/musicops-embed")
	build.Env = append(build.Environ(), "CGO_ENABLED=1",
		fmt.Sprintf("CGO_CFLAGS=%q", "-I"+include), fmt.Sprintf("CGO_LDFLAGS=%q", "-L"+libDir))
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("构建 musicops-embed：%v\n%s", err, output)
	}
	// 与镜像入口一样，由包装脚本传入固定模型和动态库路径。
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	wrapper := filepath.Join(dir, "embed-wrapper")
	script := fmt.Sprintf("#!/bin/sh\nexport LD_LIBRARY_PATH=%s\nexec %s --model %s --heads %s\n", quote(libDir), quote(bin), quote(model), quote(heads))
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	loudness, err := Open(ctx, ffmpeg)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := loudness.OpenSonic(ctx, wrapper)
	if err != nil {
		t.Fatal(err)
	}
	wav := filepath.Join(dir, "tone.wav")
	if err := os.WriteFile(wav, selfTestWAV(), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(wav)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	encoded, err := runner.Analyze(ctx, file, nil, nil)
	if err != nil || len(encoded.Embedding) != 2560 || len(encoded.Tags) != 1010 {
		t.Fatalf("真实执行器向量/标签 = %d/%d 字节，错误 = %v，期望 2560/1010 字节", len(encoded.Embedding), len(encoded.Tags), err)
	}
	got, err := sonic.DecodeEmbedding(encoded.Embedding)
	if err != nil {
		t.Fatal(err)
	}

	decode := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-v", "error", "-i", wav, "-map", "0:a:0",
		"-ac", "1", "-ar", "16000", "-f", "f32le", "pipe:1")
	pcm, err := decode.Output()
	if err != nil {
		t.Fatalf("准备直接推理的 PCM：%v", err)
	}
	direct := exec.CommandContext(ctx, bin, "--model", model, "--heads", heads)
	direct.Env = append(direct.Environ(), "LD_LIBRARY_PATH="+libDir)
	direct.Stdin = bytes.NewReader(pcm)
	reference, err := direct.Output()
	if err != nil || len(reference) != 7140 {
		t.Fatalf("直接输出 = %d 字节，错误 = %v，期望 7140 字节", len(reference), err)
	}
	var want struct {
		Embedding sonic.Embedding
		Tags      sonic.Tags
	}
	if _, err := binary.Decode(reference, binary.LittleEndian, &want); err != nil {
		t.Fatal(err)
	}
	wantTags, err := sonic.EncodeTags(want.Tags)
	if err != nil || !bytes.Equal(encoded.Tags, wantTags) {
		t.Fatalf("执行器标签与直接输出的 binary16 编码不一致，错误 %v", err)
	}
	var dot, gotNorm, wantNorm float64
	for i, observed := range got {
		x, y := float64(observed), float64(want.Embedding[i])
		dot += x * y
		gotNorm += x * x
		wantNorm += y * y
	}
	cosine := dot / math.Sqrt(gotNorm*wantNorm)
	t.Logf("执行器输出 %d 字节，直接输出 %d 字节，余弦相似度 %.12f", len(encoded.Embedding), len(reference), cosine)
	if !(cosine >= 0.999) {
		t.Fatalf("执行器向量与直接输出的余弦 = %.12f，期望至少 0.999", cosine)
	}
}
