// 移植自 FFmpeg libavcodec/dstdec.c，Copyright (c) 2014 Peter Ross。
// 原许可 LGPL-2.1-or-later，依 LGPL-2.1 第 3 条改按 GPL-3.0 发布，随本项目以 AGPL-3.0 分发。

// Package dst 将独立 DST 帧解成按声道交错、MSB 在前的 DSD 字节。
package dst

import (
	"errors"
	"fmt"
	"io"
	"math/bits"
)

var (
	ErrCorrupt     = errors.New("dst: corrupt frame")
	ErrUnsupported = errors.New("dst: unsupported feature")

	errTruncated    = fmt.Errorf("%w: truncated bitstream: %w", ErrCorrupt, io.ErrUnexpectedEOF)
	errReserved     = fmt.Errorf("%w: nonzero reserved bits", ErrCorrupt)
	errMapping      = fmt.Errorf("%w: invalid channel mapping", ErrCorrupt)
	errTable        = fmt.Errorf("%w: invalid table coefficient or coding method", ErrCorrupt)
	errFilter       = fmt.Errorf("%w: filter lookup exceeds int16", ErrCorrupt)
	errRawLength    = fmt.Errorf("%w: incorrect uncompressed frame length", ErrCorrupt)
	errOutput       = fmt.Errorf("%w: incorrect output buffer size", ErrCorrupt)
	errSegmentation = fmt.Errorf("%w: segmentation", ErrUnsupported)
)

const maxChannels = 6

// FrameSize 校验 DST 声道数与采样率，返回每帧每声道的 DSD 字节数。
func FrameSize(channels, sampleRate int) (int, error) {
	if channels < 1 || channels > maxChannels || (sampleRate != 44100*64 && sampleRate != 44100*128 && sampleRate != 44100*256) {
		return 0, fmt.Errorf("dst: invalid format (%d channels, %d Hz)", channels, sampleRate)
	}
	return sampleRate / 75 / 8, nil
}

// Decoder 可复用工作区，各帧独立解码，同一实例不支持并发调用。
type Decoder struct {
	channels, frameBytes   int
	filters, probabilities [maxChannels]table
	lookup                 [maxChannels]filterLookup
}

func NewDecoder(channels, sampleRate int) (*Decoder, error) {
	size, err := FrameSize(channels, sampleRate)
	if err != nil {
		return nil, err
	}
	return &Decoder{channels: channels, frameBytes: size}, nil
}

func (d *Decoder) FrameBytes() int { return d.frameBytes }

func (d *Decoder) Decode(frame, out []byte) error {
	if len(out) != d.frameBytes*d.channels {
		return errOutput
	}
	if len(frame) == 0 {
		return errTruncated
	}
	if frame[0]&0x80 == 0 {
		if frame[0]&0x3f != 0 {
			return errReserved
		}
		if len(frame)-1 != len(out) {
			return errRawLength
		}
		copy(out, frame[1:])
		return nil
	}
	r := bitReader{data: frame}
	r.read(1)
	if r.read(3) != 7 {
		return errSegmentation
	}
	sameMap := r.read(1) != 0
	var filters, probabilities [maxChannels]int
	filterCount, err := readMap(&r, filters[:d.channels])
	if err != nil {
		return err
	}
	probCount := filterCount
	if sameMap {
		probabilities = filters
	} else {
		probCount, err = readMap(&r, probabilities[:d.channels])
		if err != nil {
			return err
		}
	}

	var channels [maxChannels]channel
	for ch := range channels[:d.channels] {
		c := &channels[ch]
		c.filter = &d.lookup[filters[ch]]
		c.prob = &d.probabilities[probabilities[ch]]
		c.lo, c.hi = 0xaaaaaaaaaaaaaaaa, 0xaaaaaaaaaaaaaaaa
		if r.read(1) != 0 {
			c.halfBits = 1
		}
	}
	if err := readTables(&r, d.filters[:filterCount], &filterFormat); err != nil {
		return err
	}
	if err := readTables(&r, d.probabilities[:probCount], &probabilityFormat); err != nil {
		return err
	}
	if r.read(1) != 0 {
		return errReserved
	}
	ac := arithmetic{interval: 4095, code: r.read(12)}
	for i := range d.filters[:filterCount] {
		if err := d.lookup[i].build(&d.filters[i]); err != nil {
			return err
		}
	}
	for ch := range channels[:d.channels] {
		channels[ch].halfBits *= d.filters[filters[ch]].length
	}
	ac.decode(&r, int(bits.Reverse8(byte(d.filters[0].coeff[0])&127)>>1)+1)
	return decodeSamples(&r, &ac, channels[:d.channels], out)
}

func decodeSamples(r *bitReader, ac *arithmetic, channels []channel, out []byte) error {
	for pos := 0; pos < len(out); pos += len(channels) {
		if r.truncated() {
			return errTruncated
		}
		for b := 0; b < 8; b++ {
			for ch := range channels {
				c := &channels[ch]
				prediction := int(c.filter.predict(c.lo, c.hi))
				probability := 128
				if c.halfBits == 0 {
					index := max(prediction, -prediction) >> 3
					probability = c.prob.coeff[min(index, c.prob.length-1)]
				} else {
					c.halfBits--
				}
				bit := (prediction>>15 ^ ac.decode(r, probability)) & 1
				c.hi = c.hi<<1 | c.lo>>63
				c.lo = c.lo<<1 | uint64(bit)
			}
		}
		for ch := range channels {
			out[pos+ch] = byte(channels[ch].lo)
		}
	}
	if r.truncated() {
		return errTruncated
	}
	return nil
}

type channel struct {
	filter   *filterLookup
	prob     *table
	lo, hi   uint64
	halfBits int
}
