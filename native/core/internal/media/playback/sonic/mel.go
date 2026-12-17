// Package sonic 从 16 kHz 单声道小端 float32 PCM 提取 Discogs-EffNet 的输入特征。
package sonic

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/bits"
	"math/cmplx"
)

const (
	frameSize = 512
	hopSize   = frameSize / 2
	Bands     = 96
)

type MelFrame [Bands]float32

type melFilter struct {
	start   int
	weights []float32
}

type melTransform struct {
	window  [frameSize]float32
	roots   [hopSize]complex128
	filters [Bands]melFilter
}

var transform = newMelTransform()

func newMelTransform() *melTransform {
	t := new(melTransform)
	for i := range t.window {
		t.window[i] = float32(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/(frameSize-1)))
	}
	for k := range t.roots {
		t.roots[k] = cmplx.Rect(1, -2*math.Pi*float64(k)/frameSize)
	}

	// 与 Essentia 相同，Mel 边界在 float32 下逐步累加，1 kHz 以上使用 Slaney 对数刻度。
	logStep := float32(math.Log(6.4) / 27)
	maxMel := float32(15 + math.Log(8)/float64(logStep))
	increment := maxMel / (Bands + 1)
	var mel float32
	var hz [Bands + 2]float32
	for i := range hz {
		if mel < 15 {
			hz[i] = mel / float32(3.0/200)
		} else {
			hz[i] = 1000 * float32(math.Exp(float64((mel-15)*logStep)))
		}
		mel += increment
	}

	const binHz = 16000.0 / frameSize
	for i := range t.filters {
		left, center, right := hz[i], hz[i+1], hz[i+2]
		up, down := center-left, right-center
		area := (up + down) / 2
		start := int(math.Ceil(float64(left / binHz)))
		end := int(right / binHz)
		filter := melFilter{start: start, weights: make([]float32, end-start+1)}
		for j := range filter.weights {
			f := float32(start+j) * binHz
			weight := (right - f) / down
			if f < center {
				weight = (f - left) / up
			}
			filter.weights[j] = weight / area
		}
		t.filters[i] = filter
	}
	return t
}

// 偶、奇样本打包为一个 256 点复数 FFT，再用共轭对称还原 512 点实数 FFT 的非负频率。
func (t *melTransform) frame(samples *[frameSize]float32) (out MelFrame) {
	var z [hopSize]complex128
	for i := range z {
		z[bits.Reverse8(uint8(i))] = complex(float64(samples[2*i]*t.window[2*i]), float64(samples[2*i+1]*t.window[2*i+1]))
	}
	for size := 2; size <= len(z); size *= 2 {
		for base := 0; base < len(z); base += size {
			for k := 0; k < size/2; k++ {
				a := z[base+k]
				b := z[base+k+size/2] * t.roots[k*(frameSize/size)]
				z[base+k], z[base+k+size/2] = a+b, a-b
			}
		}
	}
	var power [hopSize + 1]float32
	dc, nyquist := real(z[0])+imag(z[0]), real(z[0])-imag(z[0])
	power[0], power[hopSize] = float32(dc*dc), float32(nyquist*nyquist)
	for k := 1; k < hopSize; k++ {
		a, b := z[k], cmplx.Conj(z[hopSize-k])
		v := 0.5 * (a + b - 1i*t.roots[k]*(a-b))
		power[k] = float32(real(v)*real(v) + imag(v)*imag(v))
	}
	for i, filter := range t.filters {
		var sum float32
		for j, weight := range filter.weights {
			sum += weight * power[filter.start+j]
		}
		out[i] = float32(math.Log10(float64(1 + 10000*sum)))
	}
	return out
}

// MelFrames 以样本 0 为首帧中心，依次交付对数梅尔帧。末尾残缺的 float32 返回错误。
func MelFrames(pcm io.Reader, emit func(MelFrame) error) error {
	var samples [frameSize]float32
	var buf [hopSize * 4]byte
	haveSamples := false
	for {
		n, err := io.ReadFull(pcm, buf[:])
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		if n%4 != 0 {
			return errors.New("incomplete float32 PCM sample")
		}
		clear(samples[hopSize:])
		for i := 0; i < n/4; i++ {
			samples[hopSize+i] = math.Float32frombits(binary.LittleEndian.Uint32(buf[4*i:]))
		}
		if n == 0 {
			if haveSamples {
				return emit(transform.frame(&samples))
			}
			return nil
		}
		haveSamples = true
		if err := emit(transform.frame(&samples)); err != nil {
			return err
		}
		copy(samples[:hopSize], samples[hopSize:])
		if n < len(buf) {
			// 部分帧之后仍需交付一个中心越过末尾的帧；空输入没有梅尔帧。
			clear(samples[hopSize:])
			return emit(transform.frame(&samples))
		}
	}
}
