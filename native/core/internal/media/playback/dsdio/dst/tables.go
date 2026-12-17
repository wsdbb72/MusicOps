// 移植自 FFmpeg libavcodec/dstdec.c，Copyright (c) 2014 Peter Ross。
// 原许可 LGPL-2.1-or-later，依 LGPL-2.1 第 3 条改按 GPL-3.0 发布，随本项目以 AGPL-3.0 分发。

package dst

import (
	"math"
	"math/bits"
)

type table struct {
	length int
	coeff  [128]int
}

type tableFormat struct {
	lengthBits, valueBits int
	signed                bool
	predictor             [3][3]int
}

var filterFormat = tableFormat{7, 9, true, [3][3]int{{-8}, {-16, 8}, {-9, -5, 6}}}
var probabilityFormat = tableFormat{6, 7, false, [3][3]int{{-8}, {-16, 8}, {-24, 24, -8}}}

func readMap(r *bitReader, mapping []int) (int, error) {
	count := 1
	if r.read(1) == 0 {
		for ch := 1; ch < len(mapping); ch++ {
			index := r.read(bits.Len(uint(count)))
			if index > count {
				return 0, errMapping
			}
			if index == count {
				count++
			}
			mapping[ch] = index
		}
	}
	return count, nil
}

func readTables(r *bitReader, tables []table, format *tableFormat) error {
	for i := range tables {
		t := &tables[i]
		t.length = r.read(format.lengthBits) + 1
		direct := t.length
		method := 0
		predicted := r.read(1) != 0
		if predicted {
			method = r.read(2)
			if method == 3 {
				return errTable
			}
			direct = method + 1
		}
		for j := 0; j < direct; j++ {
			value := r.read(format.valueBits)
			if !format.signed {
				value++
			} else if value&(1<<(format.valueBits-1)) != 0 {
				value -= 1 << format.valueBits
			}
			t.coeff[j] = value
		}
		if predicted {
			k := r.read(3)
			for j := direct; j < t.length; j++ {
				var prediction int
				for p := 0; p < direct; p++ {
					prediction += format.predictor[method][p] * t.coeff[j-p-1]
				}
				residual, err := readRice(r, k)
				if err != nil {
					return err
				}
				// 有符号右移按负无穷取整，与参考实现分正负的舍入相同。
				value := residual - ((prediction + 4) >> 3)
				if value < -math.MaxInt16 || value > math.MaxInt16 || (!format.signed && (value < 1 || value > 128)) {
					return errTable
				}
				t.coeff[j] = value
			}
		}
		if r.truncated() {
			return errTruncated
		}
	}
	return nil
}

func readRice(r *bitReader, k int) (int, error) {
	quotient := 0
	for r.read(1) == 0 {
		if r.truncated() {
			return 0, errTruncated
		}
		quotient++
		// 合法系数可装入 int16；三阶预测的残差也在此界限内。
		if quotient > (1<<18)>>k {
			return 0, errTable
		}
	}
	value := quotient<<k | r.read(k)
	if value != 0 && r.read(1) != 0 {
		value = -value
	}
	if r.truncated() {
		return 0, errTruncated
	}
	return value, nil
}

type filterLookup [16][256]int16

func (f *filterLookup) build(t *table) error {
	for group := range f {
		start := min(group*8, t.length)
		coeff := t.coeff[start:min(start+8, t.length)]
		row := &f[group]
		var sum, magnitude int
		for _, v := range coeff {
			sum += v
			magnitude += max(v, -v)
		}
		// 所有正负组合的最大值是绝对值之和。
		if magnitude > math.MaxInt16 {
			return errFilter
		}
		row[0] = int16(-sum)
		for i, v := range coeff {
			width := 1 << i
			for j := 0; j < width; j++ {
				row[width+j] = int16(int(row[j]) + 2*v)
			}
		}
		for width := 1 << len(coeff); width < len(row); width *= 2 {
			copy(row[width:2*width], row[:width])
		}
	}
	return nil
}

func (f *filterLookup) predict(lo, hi uint64) int16 {
	return f[0][byte(lo)] + f[1][byte(lo>>8)] + f[2][byte(lo>>16)] + f[3][byte(lo>>24)] +
		f[4][byte(lo>>32)] + f[5][byte(lo>>40)] + f[6][byte(lo>>48)] + f[7][byte(lo>>56)] +
		f[8][byte(hi)] + f[9][byte(hi>>8)] + f[10][byte(hi>>16)] + f[11][byte(hi>>24)] +
		f[12][byte(hi>>32)] + f[13][byte(hi>>40)] + f[14][byte(hi>>48)] + f[15][byte(hi>>56)]
}
