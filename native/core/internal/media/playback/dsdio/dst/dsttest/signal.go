// Package dsttest 为测试生成 DSD 音频、DST 帧和 DSDIFF 文件。
package dsttest

import (
	"fmt"
	"math"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/dsdio/sdm"
)

const frameRate = 75

// Format 使用 DSD 比特采样率；声道数范围是 1 到 6。
type Format struct {
	Channels   int
	SampleRate int
}

func (f Format) validate() error {
	if f.Channels < 1 || f.Channels > 6 {
		return fmt.Errorf("声道数 %d 超出 1–6", f.Channels)
	}
	switch f.SampleRate {
	case 44100 * 64, 44100 * 128, 44100 * 256:
		return nil
	}
	return fmt.Errorf("不支持的 DSD 采样率 %d", f.SampleRate)
}

// FrameBytes 返回一帧中每个声道的字节数。
func (f Format) FrameBytes() int { return f.SampleRate / frameRate / 8 }

// SineDSD 连续调制指定帧数，每个声道使用不同频率；返回 DFF 顺序的交错字节。
func SineDSD(f Format, frames int) ([]byte, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	if frames < 1 {
		return nil, fmt.Errorf("帧数须为正")
	}
	mod, err := sdm.New(sdm.Order5, f.SampleRate, f.Channels)
	if err != nil {
		return nil, err
	}
	samples := f.FrameBytes() * 8
	input := make([][]float64, f.Channels)
	for ch := range input {
		input[ch] = make([]float64, samples)
	}
	var out []byte
	for frame := range frames {
		for ch, channel := range input {
			step := 2 * math.Pi * float64(311+137*ch) / float64(f.SampleRate)
			for i := range channel {
				channel[i] = 0.55 * math.Sin(float64(frame*samples+i)*step)
			}
		}
		out = append(out, mod.Process(input)...)
	}
	return out, nil
}
