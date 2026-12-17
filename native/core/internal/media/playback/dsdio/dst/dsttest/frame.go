package dsttest

import (
	"fmt"
	"math/bits"
)

// FrameOptions 的零值使用压缩帧、全声道共用的直接编码表。
// FilterMap 缺省时全零；ProbabilityMap 为 nil 时复用 FilterMap。
// 非空映射和 HalfProbability 各按声道顺序给出一个值。
type FrameOptions struct {
	Uncompressed              bool
	FilterMap, ProbabilityMap []int
	HalfProbability           []bool
	Filters, Probabilities    []Table
}

// EncodeFrame 编码一帧 MSB 在前、按声道交错的 DSD 字节。
func EncodeFrame(f Format, dsd []byte, opt FrameOptions) ([]byte, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	if len(dsd) != f.FrameBytes()*f.Channels {
		return nil, fmt.Errorf("DSD 长度 %d 不等于一帧", len(dsd))
	}
	if opt.Uncompressed {
		return append([]byte{0}, dsd...), nil
	}

	w := new(bitWriter)
	w.write(15, 4) // 压缩帧，所有声道的滤波器和概率表均使用整帧分段。
	if opt.Filters == nil {
		opt.Filters = []Table{{Values: []int{-13, 5}}}
	}
	if opt.Probabilities == nil {
		opt.Probabilities = []Table{{Values: []int{104, 112, 120}}}
	}
	if opt.FilterMap == nil {
		opt.FilterMap = make([]int, f.Channels)
	}
	sameMap := opt.ProbabilityMap == nil
	if sameMap {
		w.write(1, 1)
		opt.ProbabilityMap = opt.FilterMap
	} else {
		w.write(0, 1)
	}
	if len(opt.FilterMap) != f.Channels || len(opt.ProbabilityMap) != f.Channels {
		return nil, fmt.Errorf("映射长度与声道数不符")
	}
	if err := writeMap(w, opt.FilterMap, len(opt.Filters)); err != nil {
		return nil, err
	}
	if sameMap {
		if len(opt.Filters) != len(opt.Probabilities) {
			return nil, fmt.Errorf("共用映射要求表数相同")
		}
	} else if err := writeMap(w, opt.ProbabilityMap, len(opt.Probabilities)); err != nil {
		return nil, err
	}
	if opt.HalfProbability == nil {
		opt.HalfProbability = make([]bool, f.Channels)
	}
	if len(opt.HalfProbability) != f.Channels {
		return nil, fmt.Errorf("半概率开关数量与声道数不符")
	}
	for _, half := range opt.HalfProbability {
		if half {
			w.write(1, 1)
		} else {
			w.write(0, 1)
		}
	}
	for _, t := range opt.Filters {
		if err := t.write(w, filterFormat); err != nil {
			return nil, err
		}
	}
	for _, t := range opt.Probabilities {
		if err := t.write(w, probabilityFormat); err != nil {
			return nil, err
		}
	}
	w.write(0, 1)
	a := arithmeticEncoder{width: 4095, steps: make([]interval, 0, len(dsd)*8+1)}
	xProb := int(bits.Reverse8(byte(opt.Filters[0].Values[0])&127)>>1) + 1
	a.symbol(xProb, 0)
	writeSamples(&a, f, dsd, opt)
	a.finish(w)
	return w.data, nil
}

func writeSamples(a *arithmeticEncoder, f Format, dsd []byte, opt FrameOptions) {
	// 各声道保留最近 128 个取值 ±1 的样本，直接做点积，独立于解码器的查表实现。
	history := make([][128]int, f.Channels)
	for ch := range history {
		for i := range history[ch] {
			history[ch][i] = 2*(i%2) - 1
		}
	}
	head := 0
	for sample := range f.FrameBytes() * 8 {
		for ch := range f.Channels {
			filter := opt.Filters[opt.FilterMap[ch]].Values
			prediction := 0
			for tap, coeff := range filter {
				prediction += coeff * history[ch][(head+tap)&127]
			}
			prediction = int(int16(prediction))
			probability := 128
			if !opt.HalfProbability[ch] || sample >= len(filter) {
				table := opt.Probabilities[opt.ProbabilityMap[ch]].Values
				index := max(prediction, -prediction) >> 3
				probability = table[min(index, len(table)-1)]
			}
			bit := int(dsd[sample/8*f.Channels+ch]>>(7-sample%8)) & 1
			residual := bit
			if prediction < 0 {
				residual ^= 1
			}
			a.symbol(probability, residual)
			history[ch][(head-1)&127] = 2*bit - 1
		}
		head = (head - 1) & 127
	}
}
