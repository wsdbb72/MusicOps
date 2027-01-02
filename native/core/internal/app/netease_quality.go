package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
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

type managedTempDirContextKey struct{}

func withManagedTempDir(ctx context.Context, dir string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ctx
	}
	return context.WithValue(ctx, managedTempDirContextKey{}, dir)
}

func (a *App) managedTempDir() string {
	if a == nil {
		return ""
	}
	if a.engine != nil {
		return a.workPath("incoming")
	}
	if strings.TrimSpace(a.Dir) != "" {
		return filepath.Join(a.Dir, "incoming")
	}
	return ""
}

func managedTempDirFromContext(ctx context.Context) string {
	if ctx != nil {
		if dir, ok := ctx.Value(managedTempDirContextKey{}).(string); ok && strings.TrimSpace(dir) != "" {
			if err := os.MkdirAll(dir, 0o700); err == nil {
				return dir
			}
		}
	}
	return ""
}

// neteaseSpectrumAnalyzer 允许单元测试注入频谱判定结果。
var neteaseSpectrumAnalyzer = analyzeNeteaseFLACSpectrum

// classifyNeteaseFLACQuality 返回是否属于需要弃用的假 Hi-Res（升频/AI 扩频）。
// 44.1kHz 及以下的无损直接接受；高于 44.1kHz 的文件在缺少解码器、解码失败或
// 未完成频谱分析时按“未验证”处理并拒绝，避免把未校验的 Hi-Res 当成真无损入库。
func classifyNeteaseFLACQuality(ctx context.Context, data []byte) (fake bool, reason string, sampleRate uint32, bits int) {
	tags, err := flactags.ReadBytes(data)
	if err != nil {
		return true, "网易云返回的 FLAC 标签解析失败，无法验证音质：" + err.Error(), 0, 0
	}
	sampleRate = tags.StreamInfo.SampleRate
	bits = tags.StreamInfo.BitsPerSample
	if sampleRate <= 44100 {
		return false, "", sampleRate, bits
	}
	report, err := neteaseSpectrumAnalyzer(ctx, data)
	if err != nil {
		return true, fmt.Sprintf("Hi-Res（%dHz）频谱无法验证（%s）", sampleRate, err.Error()), sampleRate, bits
	}
	if report.FakeHiRes {
		reason := strings.TrimSpace(report.Reason)
		if reason == "" {
			reason = fmt.Sprintf("Hi-Res（%dHz）频谱不符合真无损特征", sampleRate)
		}
		return true, reason, sampleRate, bits
	}
	if !report.Analyzed {
		return true, fmt.Sprintf("Hi-Res（%dHz）频谱未完成分析，按未验证处理", sampleRate), sampleRate, bits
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
	tmpDir := managedTempDirFromContext(ctx)
	tmp, err := os.CreateTemp(tmpDir, "musicops-spectrum-*.flac")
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
	// 取前/中/后三段窗口并取最高高频能量：单段静音或过渡段会误杀真 Hi-Res。
	starts := spectrumWindowStarts(duration)
	maxDB := math.Inf(-1)
	analyzed := 0
	var lastErr error
	for _, start := range starts {
		take := 10.0
		if duration > 0 && start+take > duration {
			take = duration - start
		}
		if duration > 0 && take < 0.2 {
			continue
		}
		highDB, err := flacSpectrumWindowDB(ctx, ffmpegPath, tmpPath, report.SampleRate, start, take)
		if err != nil {
			lastErr = err
			continue
		}
		analyzed++
		if highDB > maxDB {
			maxDB = highDB
		}
		// 任意一段窗口已证明 22.05kHz 以上存在真实音乐能量，立即短路返回真 Hi-Res，省去其余窗口解码。
		if maxDB >= -65 {
			break
		}
	}
	if analyzed == 0 {
		if lastErr != nil {
			return report, lastErr
		}
		return report, errors.New("音频太短，无法进行频谱分析")
	}
	report.Analyzed = true
	report.Above22kDB = maxDB
	// 真正的 Hi-Res 在 22.05kHz 以上会有可测量的连续音乐内容；阈值取 -65dB，
	// 低于该值基本是 44.1kHz 升频/带限后的底噪或 AI 扩频填充，直接回退 44.1kHz。
	if maxDB < -65 {
		report.FakeHiRes = true
		report.Reason = fmt.Sprintf("Hi-Res（%dHz）22.05kHz 以上频谱能量仅 %.1fdB，疑似升频/AI 扩频", report.SampleRate, maxDB)
	}
	return report, nil
}

// spectrumWindowStarts 返回用于频谱分析的时间起点（秒）。
func spectrumWindowStarts(duration float64) []float64 {
	if duration <= 0 || duration <= 20 {
		return []float64{0}
	}
	late := duration * 0.8
	if duration-late < 1 {
		late = duration - 1
	}
	return []float64{duration * 0.1, duration * 0.45, late}
}

func flacSpectrumWindowDB(ctx context.Context, ffmpegPath, flacPath string, sampleRate uint32, start, take float64) (float64, error) {
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, ffmpegPath, "-nostdin", "-v", "error",
		"-ss", strconv.FormatFloat(start, 'f', 3, 64), "-t", strconv.FormatFloat(take, 'f', 3, 64),
		"-i", flacPath, "-map", "0:a:0", "-ac", "1", "-ar", strconv.Itoa(int(sampleRate)),
		"-f", "s16le", "-")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return 0, fmt.Errorf("ffmpeg 解码失败: %v %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return 0, err
	}
	if len(out) < 8192 {
		return 0, errors.New("音频太短，无法进行频谱分析")
	}
	return flacHighBandRelativeDB(out, float64(sampleRate))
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
