package dsttest

import (
	"fmt"
	"math/bits"
)

type Coding int

const (
	Direct Coding = iota
	Rice0
	Rice1
	Rice2
)

// Table 的 Values 是实际滤波系数或概率。RiceBits 为预测残差的低位数（0–7）。
type Table struct {
	Values   []int
	Coding   Coding
	RiceBits int
}

type tableFormat struct {
	lengthBits int
	valueBits  int
	offset     int
	predictors [3][3]int
}

var filterFormat = tableFormat{7, 9, 0, [3][3]int{{-8}, {-16, 8}, {-9, -5, 6}}}
var probabilityFormat = tableFormat{6, 7, 1, [3][3]int{{-8}, {-16, 8}, {-24, 24, -8}}}

func (t Table) write(w *bitWriter, f tableFormat) error {
	n := len(t.Values)
	if n < 1 || n > 1<<f.lengthBits {
		return fmt.Errorf("表长度 %d 越界", n)
	}
	// 滤波系数限于 9 位有符号数，任意八项带符号和的绝对值至多 2048。
	minValue := f.offset
	if f.offset == 0 {
		minValue = -(1 << (f.valueBits - 1))
	}
	for _, v := range t.Values {
		if v < minValue || v >= minValue+(1<<f.valueBits) {
			return fmt.Errorf("表值 %d 越界", v)
		}
	}
	w.write(n-1, f.lengthBits)
	if t.Coding == Direct {
		w.write(0, 1)
		for _, v := range t.Values {
			w.write(v-f.offset, f.valueBits)
		}
		return nil
	}
	order := int(t.Coding)
	if order < 1 || order > 3 || order > n || t.RiceBits < 0 || t.RiceBits > 7 {
		return fmt.Errorf("无效的 Rice 方法、阶数或低位数")
	}
	w.write(1, 1)
	w.write(order-1, 2)
	for _, v := range t.Values[:order] {
		w.write(v-f.offset, f.valueBits)
	}
	w.write(t.RiceBits, 3)
	for i := order; i < n; i++ {
		sum := 0
		for j := range order {
			sum += f.predictors[order-1][j] * t.Values[i-j-1]
		}
		// 算术右移使负数也向下取整，与 DST 的非对称舍入一致。
		residual := t.Values[i] + ((sum + 4) >> 3)
		magnitude := max(residual, -residual)
		w.write(0, magnitude>>t.RiceBits)
		w.write(1, 1)
		w.write(magnitude, t.RiceBits)
		if residual != 0 {
			w.write(int(uint(residual)>>(bits.UintSize-1)), 1)
		}
	}
	return nil
}

// 映射按声道首次出现的顺序给元素编号；全零映射有单独的短编码。
func writeMap(w *bitWriter, mapping []int, tables int) error {
	elements := 1
	if mapping[0] != 0 {
		return fmt.Errorf("首个声道的映射必须为 0")
	}
	if tables == 1 {
		w.write(1, 1)
	} else {
		w.write(0, 1)
	}
	for _, element := range mapping[1:] {
		if element < 0 || element > elements || element >= tables {
			return fmt.Errorf("映射元素 %d 越界", element)
		}
		if tables > 1 {
			w.write(element, bits.Len(uint(elements)))
		}
		if element == elements {
			elements++
		}
	}
	if elements != tables {
		return fmt.Errorf("映射使用 %d 个元素，提供了 %d 个表", elements, tables)
	}
	return nil
}
