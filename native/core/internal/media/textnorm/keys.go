package textnorm

import (
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// MergeKey 比较专辑与艺人的原名，保留括号内的文字。
func MergeKey(raw string) string {
	folded := norm.NFD.String(cases.Fold().String(raw))
	return norm.NFC.String(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) || unicode.IsMark(r) && unicode.Is(unicode.Diacritic, r) {
			return -1
		}
		return r
	}, folded))
}

// MatchText 供识别核对标题和名字，沿用 Text，再移除紧邻汉字或假名的空格。
func MatchText(raw string) string {
	key := Text(raw)
	if !strings.ContainsRune(key, ' ') {
		return key
	}
	var out strings.Builder
	out.Grow(len(key))
	eastAsian := func(r rune) bool { return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) }
	var previous rune
	space := false
	for _, r := range key {
		if r == ' ' {
			space = true
			continue
		}
		if space && !eastAsian(previous) && !eastAsian(r) {
			out.WriteByte(' ')
		}
		out.WriteRune(r)
		previous, space = r, false
	}
	return out.String()
}
