// 移植自 FFmpeg libavcodec/dstdec.c，Copyright (c) 2014 Peter Ross。
// 原许可 LGPL-2.1-or-later，依 LGPL-2.1 第 3 条改按 GPL-3.0 发布，随本项目以 AGPL-3.0 分发。

package dst

import (
	"encoding/binary"
	"math/bits"
)

// 32 位零填充覆盖 12 位算术寄存器的帧尾预读及一次重归一化。
const maxPaddingBits = 32

type bitReader struct {
	data        []byte
	cache       uint64
	available   int
	paddingBits int
}

func (r *bitReader) read(n int) int {
	if r.available < n {
		if len(r.data) >= 4 {
			r.cache = r.cache<<32 | uint64(binary.BigEndian.Uint32(r.data))
			r.data = r.data[4:]
			r.available += 32
		} else {
			for _, b := range r.data {
				r.cache = r.cache<<8 | uint64(b)
				r.available += 8
			}
			r.data = nil
			if r.available < n {
				missing := n - r.available
				r.paddingBits += missing
				r.cache <<= missing
				r.available = n
			}
		}
	}
	r.available -= n
	return int(r.cache >> r.available & ((1 << n) - 1))
}

func (r *bitReader) truncated() bool { return r.paddingBits > maxPaddingBits }

type arithmetic struct {
	interval, code int
}

func (a *arithmetic) decode(r *bitReader, probability int) int {
	scale := (a.interval >> 8) | ((a.interval >> 7) & 1)
	width := scale * probability
	split := a.interval - width
	bit := 1
	if a.code < split {
		a.interval = split
	} else {
		bit = 0
		a.interval = width
		a.code -= split
	}
	if a.interval < 2048 {
		n := 12 - bits.Len(uint(a.interval))
		a.interval <<= n
		a.code = a.code<<n | r.read(n)
	}
	return bit
}
