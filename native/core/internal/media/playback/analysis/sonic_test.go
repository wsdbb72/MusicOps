package analysis

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

func TestSonicAnalyzerHelperOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("测试夹具是 POSIX shell 脚本，Windows 无法直接执行")
	}
	helper := filepath.Join(t.TempDir(), "embed")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexec cat \"$0.bin\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Skip("true binary not available")
	}
	runner := &SonicAnalyzer{ffmpeg: truePath, embed: helper}
	const tagOffset = sonic.EmbeddingDim * 4
	const outputSize = tagOffset + sonic.TagCount*4
	for _, tc := range []struct {
		name   string
		size   int
		offset int
		value  float32
	}{
		{name: "valid", size: outputSize},
		{name: "truncated", size: outputSize - 1},
		{name: "oversized", size: outputSize + 400},
		{name: "embedding-nan", size: outputSize, offset: 4, value: float32(math.NaN())},
		{name: "embedding-inf", size: outputSize, offset: tagOffset - 4, value: float32(math.Inf(-1))},
		{name: "tag-nan", size: outputSize, offset: tagOffset, value: float32(math.NaN())},
		{name: "tag-inf", size: outputSize, offset: tagOffset, value: float32(math.Inf(1))},
		{name: "tag-negative", size: outputSize, offset: tagOffset, value: -0.01},
		{name: "tag-above-one", size: outputSize, offset: outputSize - 4, value: 1.01},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := make([]byte, tc.size)
			binary.LittleEndian.PutUint32(output, math.Float32bits(-2))
			binary.LittleEndian.PutUint32(output[tagOffset:], math.Float32bits(0.5))
			if tc.value != 0 {
				binary.LittleEndian.PutUint32(output[tc.offset:], math.Float32bits(tc.value))
			}
			if err := os.WriteFile(helper+".bin", output, 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := runner.Analyze(t.Context(), nil, nil, nil)
			if tc.name != "valid" {
				var failure *Failure
				if !errors.As(err, &failure) || failure.Category != "embed_output" || got.Embedding != nil || got.Tags != nil {
					t.Fatalf("无效输出返回 %d 字节向量、%d 字节标签和错误 %v，期望空结果和 embed_output", len(got.Embedding), len(got.Tags), err)
				}
				return
			}
			if err != nil || len(got.Embedding) != 2560 || len(got.Tags) != 1010 {
				t.Fatalf("输出 = %d/%d 字节，错误 %v，期望 2560/1010 字节", len(got.Embedding), len(got.Tags), err)
			}
			if vec, tag := binary.LittleEndian.Uint16(got.Embedding), binary.LittleEndian.Uint16(got.Tags); vec != 0xc000 || tag != 0x3800 {
				t.Fatalf("首个向量值与标签 = %#04x/%#04x，期望 -2 与 0.5", vec, tag)
			}
		})
	}
}
