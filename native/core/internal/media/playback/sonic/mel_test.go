package sonic_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

const pcmHopBytes = 256 * 4

func TestMelFramesMatchEssentia(t *testing.T) {
	var metadata struct {
		SampleRate int `json:"sample_rate"`
		FrameSize  int `json:"frame_size"`
		HopSize    int `json:"hop_size"`
		Frames     int `json:"frames"`
	}
	if err := json.Unmarshal(sonicFixture(t, "meta.json"), &metadata); err != nil {
		t.Fatal(err)
	}
	pcm := sonicFixture(t, "signal.f32")
	got := collectMelFrames(t, bytes.NewReader(pcm))
	if len(got) != metadata.Frames {
		t.Fatalf("梅尔帧数 = %d，期望 %d", len(got), metadata.Frames)
	}
	want := make([]sonic.MelFrame, metadata.Frames)
	fixture := sonicFixture(t, "mel.f32")
	if n, err := binary.Decode(fixture, binary.LittleEndian, want); err != nil || n != len(fixture) {
		t.Fatalf("解码梅尔夹具，消耗 %d / %d 字节：%v", n, len(fixture), err)
	}

	var maxError float64
	var maxFrame, maxBand int
	for i, frame := range got {
		for j, value := range frame {
			delta := math.Abs(float64(value) - float64(want[i][j]))
			if math.IsNaN(delta) || math.IsInf(delta, 0) {
				t.Fatalf("第 %d 帧第 %d 带不是有限值：%g（夹具 %g）", i, j, value, want[i][j])
			}
			if delta > maxError {
				maxError, maxFrame, maxBand = delta, i, j
			}
		}
	}
	// 夹具实测最大绝对误差为 1.14440918e-5，阈值留一个数量级余量。
	const tolerance = 1.2e-4
	t.Logf("%d 帧的最大绝对误差 %.9g（第 %d 帧第 %d 带）", len(got), maxError, maxFrame, maxBand)
	if maxError > tolerance {
		t.Errorf("最大绝对误差 %.9g 超过 %.9g", maxError, tolerance)
	}

	t.Run("silence", func(t *testing.T) {
		// 仅检查分析窗完全落在 2.5 至 3.0 秒静音段内的帧。
		start, end := 5*metadata.SampleRate/2, 3*metadata.SampleRate
		checked := 0
		for i, frame := range got {
			left := i*metadata.HopSize - metadata.FrameSize/2
			if left < start || left+metadata.FrameSize > end {
				continue
			}
			checked++
			for j, value := range frame {
				if value != 0 {
					t.Fatalf("静音段第 %d 帧第 %d 带 = %g，期望 0", i, j, value)
				}
			}
		}
		if checked == 0 {
			t.Fatal("夹具里没有完整的静音帧")
		}
		t.Logf("%d 个完整静音帧的所有梅尔带均为零", checked)
	})
}

func TestMelFramesIgnoreReadBoundaries(t *testing.T) {
	pcm := sonicFixture(t, "signal.f32")
	want := collectMelFrames(t, bytes.NewReader(pcm))
	for _, chunk := range []int{1, 7, 4096} {
		t.Run(strconv.Itoa(chunk), func(t *testing.T) {
			reader := chunkReader{Reader: bytes.NewReader(pcm), size: chunk}
			got := collectMelFrames(t, reader)
			if len(got) != len(want) {
				t.Fatalf("梅尔帧数 = %d，期望 %d", len(got), len(want))
			}
			for i, frame := range got {
				for j, value := range frame {
					if math.Float32bits(value) != math.Float32bits(want[i][j]) {
						t.Fatalf("第 %d 帧第 %d 带 = %g，期望 %g", i, j, value, want[i][j])
					}
				}
			}
		})
	}
}

func TestMelFramesRejectIncompleteSample(t *testing.T) {
	pcm := sonicFixture(t, "signal.f32")
	for _, trailing := range []int{1, 2, 3} {
		t.Run(strconv.Itoa(trailing), func(t *testing.T) {
			reader := chunkReader{Reader: bytes.NewReader(pcm[:pcmHopBytes+trailing]), size: 7}
			frames := 0
			err := sonic.MelFrames(reader, func(sonic.MelFrame) error {
				frames++
				return nil
			})
			if err == nil || err.Error() != "incomplete float32 PCM sample" {
				t.Errorf("残缺样本错误 = %v，期望 incomplete float32 PCM sample", err)
			}
			if frames != 1 {
				t.Errorf("检测到残缺样本前交付了 %d 帧，期望 1 帧", frames)
			}
		})
	}
}

func TestPatchesOverlapPadAndDiscard(t *testing.T) {
	pcm := sonicFixture(t, "signal.f32")
	for _, tc := range []struct {
		frames int
		starts []int
	}{
		{127, []int{0}},
		{128, []int{0}},
		{129, []int{0}},
		{190, []int{0, 62}},
	} {
		t.Run(strconv.Itoa(tc.frames), func(t *testing.T) {
			// 整数个帧移的 PCM 会额外交付一帧，首帧中心位于样本 0。
			input := pcm[:(tc.frames-1)*pcmHopBytes]
			frames := collectMelFrames(t, bytes.NewReader(input))
			if len(frames) != tc.frames {
				t.Fatalf("测试输入产生 %d 帧，期望 %d 帧", len(frames), tc.frames)
			}
			var patches []sonic.Patch
			err := sonic.Patches(bytes.NewReader(input), func(patch *sonic.Patch) error {
				patches = append(patches, *patch)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(patches) != len(tc.starts) {
				t.Fatalf("切片数 = %d，期望 %d", len(patches), len(tc.starts))
			}
			for i, start := range tc.starts {
				var want sonic.Patch
				copy(want[:], frames[start:])
				for j, frame := range patches[i] {
					if frame != want[j] {
						t.Fatalf("第 %d 片第 %d 帧与预期切片不一致（起始帧 %d）", i, j, start)
					}
				}
			}
		})
	}
}

type chunkReader struct {
	io.Reader
	size int
}

func (r chunkReader) Read(p []byte) (int, error) {
	return r.Reader.Read(p[:min(len(p), r.size)])
}

func collectMelFrames(t *testing.T, pcm io.Reader) []sonic.MelFrame {
	t.Helper()
	var frames []sonic.MelFrame
	if err := sonic.MelFrames(pcm, func(frame sonic.MelFrame) error {
		frames = append(frames, frame)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return frames
}

func sonicFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}
