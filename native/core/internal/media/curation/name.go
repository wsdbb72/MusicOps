// Package curation 提供不依赖数据库的元数据核对辅助规则：名称近似判断与错字修正。
package curation

import (
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/textnorm"
)

var (
	loadOnce sync.Once
	loadErr  error
)

// EnsureReady 加载内置简繁字表；可重复调用。
func EnsureReady() error {
	loadOnce.Do(func() { loadErr = textnorm.LoadEmbedded() })
	return loadErr
}

func normalizedName(name string) string { return textnorm.Loose(textnorm.Text(name)) }

var nameSuffix = regexp.MustCompile(`(?i)[\s(\[（【-]+(?:(?:[0-9]{4}\s+)?remaster(?:ed)?(?:\s+[0-9]{4})?|live(?:\s+at\s+[^)\]]+)?|(?:feat\.?|featuring)\s+[^)\]]+)[)\]）】 ]*$`)

// NearbyName 判断两个名称是否只差一两个编辑且不是等价写法、版本后缀或跨文字，
// 用于决定是否把名称差异交给模型或人工核对。
func NearbyName(a, b string) bool {
	key := func(s string) string { return strings.ReplaceAll(normalizedName(s), " ", "") }
	x, y := []rune(key(a)), []rune(key(b))
	if len(x) == 0 || len(y) == 0 || string(x) == string(y) || key(nameSuffix.ReplaceAllString(a, "")) == key(b) || key(nameSuffix.ReplaceAllString(b, "")) == key(a) {
		return false
	}
	for len(x) > 0 && len(y) > 0 && x[0] == y[0] {
		x = x[1:]
		y = y[1:]
	}
	for len(x) > 0 && len(y) > 0 && x[len(x)-1] == y[len(y)-1] {
		x = x[:len(x)-1]
		y = y[:len(y)-1]
	}
	scripts := func(rs []rune) int {
		mask := 0
		for _, r := range rs {
			switch {
			case unicode.Is(unicode.Latin, r):
				mask |= 1
			case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
				mask |= 2
			}
		}
		return mask
	}
	l, r := scripts(x), scripts(y)
	if l != 0 && r != 0 && l&r == 0 {
		return false
	}
	if len(x) > len(y)+2 || len(y) > len(x)+2 {
		return false
	}
	prev := make([]int, len(y)+1)
	curr := make([]int, len(prev))
	for j := range prev {
		prev[j] = j
	}
	for i, c := range x {
		curr[0] = i + 1
		best := curr[0]
		for j, d := range y {
			cost := 1
			if c == d {
				cost = 0
			}
			curr[j+1] = min(prev[j+1]+1, curr[j]+1, prev[j]+cost)
			best = min(best, curr[j+1])
		}
		if best > 2 {
			return false
		}
		prev, curr = curr, prev
	}
	return prev[len(y)] <= 2
}

// NamePair 返回两个名称规范化后的有序对。
func NamePair(a, b string) (string, string) {
	a, b = normalizedName(a), normalizedName(b)
	if a <= b {
		return a, b
	}
	return b, a
}

type nameLetter struct {
	raw       rune
	key       string
	separator string
}

func splitNameLetters(name string) ([]nameLetter, string) {
	var letters []nameLetter
	start := 0
	for end := 0; end < len(name); {
		i := end
		r, size := utf8.DecodeRuneInString(name[i:])
		end += size
		if unicode.IsPunct(r) || unicode.IsSymbol(r) || unicode.IsSpace(r) || r == '\u02bc' {
			continue
		}
		letters = append(letters, nameLetter{raw: r, key: textnorm.Text(string(r)), separator: name[start:i]})
		start = end
	}
	return letters, name[start:]
}

// alignNameLetters 为每个外部字找到对应的本地下标，插入的字记为 -1。
func alignNameLetters(local, external []nameLetter) []int {
	match := make([]int, len(external))
	start := 0
	for start < min(len(local), len(external)) && local[start].key == external[start].key {
		match[start] = start
		start++
	}
	n, m := len(local), len(external)
	for n > start && m > start && local[n-1].key == external[m-1].key {
		n--
		m--
		match[m] = n
	}
	local, external = local[start:n], external[start:m]
	n, m = len(local), len(external)
	steps := make([]byte, n*m)
	previous, next := make([]int, m+1), make([]int, m+1)
	for j := range previous {
		previous[j] = j
	}
	for i, l := range local {
		next[0] = i + 1
		for j, e := range external {
			cost := 1
			if l.key == e.key {
				cost = 0
			}
			diagonal, deletion, insertion := previous[j]+cost, previous[j+1]+1, next[j]+1
			next[j+1] = min(diagonal, deletion, insertion)
			switch next[j+1] {
			case diagonal:
				steps[i*m+j] = '='
			case deletion:
				steps[i*m+j] = '-'
			default:
				steps[i*m+j] = '+'
			}
		}
		previous, next = next, previous
	}
	for i, j := n, m; j > 0; {
		step := byte('+')
		if i > 0 {
			step = steps[(i-1)*m+j-1]
		}
		switch step {
		case '=':
			i--
			j--
			match[start+j] = start + i
		case '-':
			i--
		default:
			j--
			match[start+j] = -1
		}
	}
	return match
}

// PatchNameTypo 把外部名称拼写中的错字替换成本地写法（保留本地分隔符），
// 若修正后与外部规范键不一致则退回外部原名。
func PatchNameTypo(local, external string) string {
	if local == external {
		return local
	}
	left, localEnd := splitNameLetters(local)
	right, externalEnd := splitNameLetters(external)
	match := alignNameLetters(left, right)
	var out strings.Builder
	for i, e := range right {
		j := match[i]
		separator, letter := e.separator, e.raw
		if j >= 0 {
			if i == 0 && j == 0 || i > 0 && j > 0 && match[i-1] == j-1 {
				separator = left[j].separator
			}
			if left[j].key == e.key {
				letter = left[j].raw
			}
		}
		out.WriteString(separator)
		out.WriteRune(letter)
	}
	end := externalEnd
	if len(match) == 0 && len(left) == 0 || len(match) > 0 && len(left) > 0 && match[len(match)-1] == len(left)-1 {
		end = localEnd
	}
	out.WriteString(end)
	patched := out.String()
	if normalizedName(patched) != normalizedName(external) {
		return external
	}
	return patched
}
