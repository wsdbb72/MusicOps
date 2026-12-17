package dsttest

import "math/bits"

type bitWriter struct {
	data []byte
	pos  int
}

func (w *bitWriter) write(value, width int) {
	for i := width - 1; i >= 0; i-- {
		if w.pos%8 == 0 {
			w.data = append(w.data, 0)
		}
		w.data[w.pos/8] |= byte(value>>i&1) << (7 - w.pos%8)
		w.pos++
	}
}

type interval struct {
	base  uint16
	shift uint8
}

// 正序划分区间只依赖区间宽度和符号，记录子区间起点及归一化位数即可。
type arithmeticEncoder struct {
	width int
	steps []interval
}

func (a *arithmeticEncoder) symbol(prob, bit int) {
	scale := (a.width >> 8) | ((a.width >> 7) & 1)
	upper := scale * prob
	lower := a.width - upper
	base := 0
	a.width = lower
	if bit == 0 {
		base, a.width = lower, upper
	}
	shift := 12 - bits.Len(uint(a.width))
	a.steps = append(a.steps, interval{uint16(base), uint8(shift)})
	a.width <<= shift
}

func (a *arithmeticEncoder) finish(w *bitWriter) {
	// 取末区间内的码值 0，逆推每个符号。低 shift 位恰是解码器归一化时读入的位，
	// 其余位加上子区间起点就得到前一个码值。最前面的码值用 12 位初始化解码器。
	code := 0
	for i := len(a.steps) - 1; i >= 0; i-- {
		s := a.steps[i]
		a.steps[i].base = uint16(code & ((1 << s.shift) - 1))
		code = (code >> s.shift) + int(s.base)
	}
	w.write(code, 12)
	for _, s := range a.steps {
		w.write(int(s.base), int(s.shift))
	}
}
