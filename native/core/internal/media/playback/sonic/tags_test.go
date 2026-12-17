package sonic

import (
	"encoding/binary"
	"math"
	"os"
	"strings"
	"testing"
)

func TestTagKeysVersion1(t *testing.T) {
	// 夹具按 Essentia 的 Discogs、Jamendo 类别 JSON 及二分类正类顺序提取。
	data, err := os.ReadFile("testdata/tag-keys-v1.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	got := TagKeys()
	if TagsVersion != 1 {
		t.Fatalf("标签版本 = %d，期望版本 1", TagsVersion)
	}
	if len(got) != len(want) {
		t.Fatalf("标签版本 = %d，键数 = %d，样本数 = %d，期望键数与样本一致", TagsVersion, len(got), len(want))
	}
	if len(want) != 505 {
		t.Fatalf("标签版本 = %d，样本数 = %d，期望 505 个键", TagsVersion, len(want))
	}
	seen := make(map[string]bool, len(got))
	for i, key := range got {
		if key != want[i] || seen[key] {
			t.Errorf("第 %d 个标签 = %q（重复 = %t），期望 %q", i, key, seen[key], want[i])
		}
		seen[key] = true
	}
}

func TestTagFloat16RoundTrip(t *testing.T) {
	var input Tags
	for i := range input {
		input[i] = float32(i) / float32(len(input)-1)
	}
	input[1] = 0x1p-24
	encoded, err := EncodeTags(input)
	if err != nil || len(encoded) != 1010 {
		t.Fatalf("编码长度 = %d，错误 = %v，期望 1010 字节", len(encoded), err)
	}
	for index, want := range map[int]uint16{0: 0x0000, 1: 0x0001, 252: 0x3800, 504: 0x3c00} {
		if got := binary.LittleEndian.Uint16(encoded[2*index:]); got != want {
			t.Errorf("第 %d 个标签编码 = %#04x，期望 %#04x", index, got, want)
		}
	}
	decoded, err := DecodeTags(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for i, value := range decoded {
		if math.Abs(float64(value-input[i])) > 0x1p-12 {
			t.Errorf("第 %d 个标签往返 = %g，原值 = %g", i, value, input[i])
		}
	}
	for _, length := range []int{1009, 1011} {
		if _, err := DecodeTags(make([]byte, length)); err == nil {
			t.Errorf("错误标签长度 %d 可解码", length)
		}
	}
}
