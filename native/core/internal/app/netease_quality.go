package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
)

// neteaseSpectrumReport 是一次 Hi-Res 频谱真实性检查的结果。
// 网易云部分 Hi-Res 音源是把 44.1kHz 升频/扩频得到的假 Hi-Res；这里通过
// 采样率 + 22.05kHz 以上实际频谱能量判断，假 Hi-Res 会被弃用并回退 44.1kHz 无损。
type neteaseSpectrumReport struct {
	Analyzed      bool
	SampleRate    uint32
	BitsPerSample int
	Above22kDB    float64
	FakeHiRes     bool
	Reason        string
}

// neteaseSpectrumAnalyzer 允许单元测试注入频谱判定结果。
var neteaseSpectrumAnalyzer = analyzeNeteaseFLACSpectrum

// classifyNeteaseFLACQuality 返回是否属于需要弃用的假 Hi-Res（升频/AI 扩频）。
// 44.1kHz 及以下的无损直接接受；无法分析（缺 ffmpeg/解码失败）时保守放行。
func classifyNeteaseFLACQuality(ctx context.Context, data []byte) (fake bool, reason string, sampleRate uint32, bits int) {
	tags, err := flactags.ReadBytes(data)
	if err != nil {
		return false, "", 0, 0
	}
	sampleRate = tags.StreamInfo.SampleRate
	bits = tags.StreamInfo.BitsPerSample
	if sampleRate <= 44100 {
		return false, "", sampleRate, bits
	}
	report, err := neteaseSpectrumAnalyzer(ctx, data)
	if err != nil {
		return false, "", sampleRate, bits
	}
	if report.FakeHiRes {
		return true, report.Reason, sampleRate, bits
	}
	return false, "", sampleRate, bits
}

func analyzeNeteaseFLACSpectrum(ctx context.Context, data []byte) (neteaseSpectrumReport, error) {
	tags, err := flactags.ReadBytes(data)
	if err != nil {
		return neteaseSpectrumReport{}, err
	}
	report := neteaseSpectrumReport{SampleRate: tags.StreamInfo.SampleRate, BitsPerSample: tags.StreamInfo.BitsPerSample}
	if report.SampleRate <= 44100 {
		return report, nil
	}
	ffmpegPath, err := resolveStreamFFmpegPath()
	if err != nil {
		return report, errors.New("没有可用的 ffmpeg 进行频谱分析")
	}
	tmp, err := os.CreateTemp("", "musicops-spectrum-*.flac")
	if err != nil {
		return report, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return report, err
	}
	if err := tmp.Close(); err != nil {
		return report, err
	}
	duration := 0.0
	if tags.StreamInfo.SampleRate > 0 && tags.StreamInfo.TotalSamples > 0 {
		duration = float64(tags.StreamInfo.TotalSamples) / float64(tags.StreamInfo.SampleRate)
	}
	start, take := 0.0, 15.0
	if duration > 40 {
		start = duration * 0.35
	} else if duration > take {
		start = (duration - take) / 2
	} else if duration > 0 {
		take = duration
	}
	runCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, ffmpegPath, "-nostdin", "-v", "error",
		"-ss", strconv.FormatFloat(start, 'f', 3, 64), "-t", strconv.FormatFloat(take, 'f', 3, 64),
		"-i", tmpPath, "-map", "0:a:0", "-ac", "1", "-ar", strconv.Itoa(int(report.SampleRate)),
		"-f", "s16le", "-")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return report, fmt.Errorf("ffmpeg 解码失败: %v %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return report, err
	}
	if len(out) < 8192 {
		return report, errors.New("音频太短，无法进行频谱分析")
	}
	highDB, err := flacHighBandRelativeDB(out, float64(report.SampleRate))
	if err != nil {
		return report, err
	}
	report.Analyzed = true
	report.Above22kDB = highDB
	// 真正的 Hi-Res 在 22.05kHz 以上会有可测量的连续音乐内容；阈值取 -65dB，
	// 低于该值基本是 44.1kHz 升频/带限后的底噪或 AI 扩频填充，直接回退 44.1kHz。
	if highDB < -65 {
		report.FakeHiRes = true
		report.Reason = fmt.Sprintf("Hi-Res（%dHz）22.05kHz 以上频谱能量仅 %.1fdB，疑似升频/AI 扩频", report.SampleRate, highDB)
	}
	return report, nil
}

func flacHighBandRelativeDB(pcm []byte, sampleRate float64) (float64, error) {
	samples := make([]float64, len(pcm)/2)
	for i := range samples {
		samples[i] = float64(int16(binary.LittleEndian.Uint16(pcm[i*2:]))) / 32768.0
	}
	const fftSize = 8192
	if len(samples) < fftSize {
		return 0, errors.New("PCM 样本不足")
	}
	windows := 24
	if maxWindows := len(samples) / fftSize; maxWindows < windows {
		windows = maxWindows
	}
	if windows < 1 {
		return 0, errors.New("PCM 样本不足")
	}
	power := make([]float64, fftSize/2+1)
	re := make([]float64, fftSize)
	im := make([]float64, fftSize)
	hann := make([]float64, fftSize)
	for i := range hann {
		hann[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(fftSize-1))
	}
	step := 0
	if windows > 1 {
		step = (len(samples) - fftSize) / (windows - 1)
	}
	for w := 0; w < windows; w++ {
		base := w * step
		for i := 0; i < fftSize; i++ {
			re[i] = samples[base+i] * hann[i]
			im[i] = 0
		}
		fftRadix2(re, im)
		for i := range power {
			power[i] += re[i]*re[i] + im[i]*im[i]
		}
	}
	nyquist := sampleRate / 2
	avgBand := func(lo, hi float64) float64 {
		if hi > nyquist {
			hi = nyquist
		}
		if hi <= lo {
			return 0
		}
		sum, count := 0.0, 0
		for i := 1; i < len(power); i++ {
			freq := float64(i) * sampleRate / float64(fftSize)
			if freq >= lo && freq < hi {
				sum += power[i]
				count++
			}
		}
		if count == 0 {
			return 0
		}
		return sum / float64(count)
	}
	mid := avgBand(8000, 16000)
	above := avgBand(22050, 48000)
	if mid <= 0 {
		return 0, errors.New("参考频段没有音频能量")
	}
	if above <= 0 {
		return -120, nil
	}
	return 10 * math.Log10(above/mid), nil
}

// fftRadix2 performs an in-place iterative radix-2 Cooley-Tukey FFT.
func fftRadix2(re, im []float64) {
	n := len(re)
	j := 0
	for i := 1; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	for length := 2; length <= n; length <<= 1 {
		angle := -2 * math.Pi / float64(length)
		wr, wi := math.Cos(angle), math.Sin(angle)
		half := length >> 1
		for start := 0; start < n; start += length {
			cr, ci := 1.0, 0.0
			for k := 0; k < half; k++ {
				i := start + k
				j := i + half
				vR := re[j]*cr - im[j]*ci
				vI := re[j]*ci + im[j]*cr
				re[j], im[j] = re[i]-vR, im[i]-vI
				re[i], im[i] = re[i]+vR, im[i]+vI
				cr, ci = cr*wr-ci*wi, cr*wi+ci*wr
			}
		}
	}
}
