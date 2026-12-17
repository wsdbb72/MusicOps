package metadata

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 中日文同英文相邻时也可以分词，例如「アニメver.」。版和バージョン只取词尾。
const albumWordBoundary = `(?:[^\pL\pM\pN_]|[\p{Han}\p{Hiragana}\p{Katakana}ー])`

var albumEditionWord = regexp.MustCompile(`(?i)(?:^|` + albumWordBoundary +
	`)(?:edition|version|ver\.|remaster(?:ed)?|deluxe|anniversary|expanded|instrumental|acoustic|live|remix(?:es)?|clean|explicit|bonus tracks?|unplugged)(?:$|` +
	albumWordBoundary + `)|(?:版|バージョン)(?:$|[^\pL\pM\pN_])`)

// AlbumDisplay 由当前有效字段计算发行摘要的显示名、版本说明和类型。可兜底时，先补各自缺少的显示字段。
func AlbumDisplay(title string, edition *string, albumTypes []string, allowFallback bool) (string, *string, []string) {
	name := title
	if base, suffix := albumTypeSuffix(name); suffix != "" {
		if allowFallback && len(albumTypes) == 0 {
			albumTypes = []string{suffix}
		}
		if slices.ContainsFunc(albumTypes, func(value string) bool { return strings.EqualFold(strings.TrimSpace(value), suffix) }) {
			name = base
		}
	}
	if base, note := albumEditionSuffix(name); note != "" {
		normalized := NormalizeValue(note)
		if allowFallback && (edition == nil || strings.TrimSpace(*edition) == "") && albumEditionWord.MatchString(normalized) {
			edition = &note
		}
		if edition != nil && strings.EqualFold(normalized, NormalizeValue(*edition)) {
			name = base
		}
	}
	if strings.TrimFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) }) == "" {
		name = title
	}
	return name, edition, albumTypes
}

func albumTypeSuffix(title string) (string, string) {
	i := strings.LastIndexAny(title, "-–—")
	if i <= 0 {
		return title, ""
	}
	before, _ := utf8.DecodeLastRuneInString(title[:i])
	if !unicode.IsSpace(before) {
		return title, ""
	}
	_, size := utf8.DecodeRuneInString(title[i:])
	value := strings.TrimSpace(title[i+size:])
	for _, suffix := range []string{"Single", "EP"} {
		if strings.EqualFold(value, suffix) {
			return strings.TrimSpace(title[:i]), suffix
		}
	}
	return title, ""
}

var albumBracketPairs = map[rune]rune{')': '(', '）': '（', ']': '[', '］': '［'}

// 从末尾配对，内层括号归入同一段版本说明，相邻两段只取最后一段。
func albumEditionSuffix(title string) (string, string) {
	end := strings.TrimRightFunc(title, unicode.IsSpace)
	close, size := utf8.DecodeLastRuneInString(end)
	open, ok := albumBracketPairs[close]
	if !ok {
		return title, ""
	}
	contentEnd := len(end) - size
	stack := []rune{open}
	for i := contentEnd; i > 0; {
		r, width := utf8.DecodeLastRuneInString(end[:i])
		i -= width
		if want, ok := albumBracketPairs[r]; ok {
			stack = append(stack, want)
		} else if strings.ContainsRune("(（[［", r) {
			if r != stack[len(stack)-1] {
				break
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return strings.TrimSpace(end[:i]), strings.TrimSpace(end[i+width : contentEnd])
			}
		}
	}
	return title, ""
}
