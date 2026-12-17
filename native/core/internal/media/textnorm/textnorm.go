// Package textnorm 提供仅用于搜索与身份匹配的版本化文本键，不改写显示原文。
package textnorm

import (
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Version 是规范化规则与内置字表的共同版本；修改任一规则均需升级并重建投影。
const Version = 2

// Text 在通用规范化后压缩标点旁的空格，生成名字比对键。
// 调用方负责 UTF-8、长度和控制字符校验；本函数不截断、不音译、不修改显示原文。
// 前置条件：本进程必须已成功调用 LoadEmbedded；违反此前置条件会 panic。
// 字表加载失败应由调用方阻止新投影构建/发布并保留旧搜索，不得调用本函数降级。
func Text(raw string) string {
	return CompactPunctuationSpaces(LegacyArtistKey(raw))
}

// LegacyArtistKey 计算第一版名字键，供既有人工路由定位原写法。
func LegacyArtistKey(raw string) string {
	return normalizeText(raw, embeddedTables.require())
}

// SearchText 生成普通搜索键，保留标点两侧的词间空格。
func SearchText(raw string) string {
	return normalizeText(raw, embeddedTables.require())
}

// CompactPunctuationSpaces 在已经折叠空白的键中，移除紧邻 Unicode 标点的空格。
func CompactPunctuationSpaces(key string) string {
	if !strings.ContainsRune(key, ' ') {
		return key
	}
	var out strings.Builder
	out.Grow(len(key))
	var previous rune
	space := false
	for _, r := range key {
		if r == ' ' {
			space = true
			continue
		}
		if space && !unicode.IsPunct(previous) && !unicode.IsPunct(r) {
			out.WriteByte(' ')
		}
		out.WriteRune(r)
		previous, space = r, false
	}
	return out.String()
}

// CatalogNumber 在 Text 规则上额外删除 Unicode 空白、Pd 连字符与 U+2212 减号。
// 其他标点保留；仅用于唱片编号，不能作为姓名/标题的键。
// 与 Text 相同，必须先成功调用 LoadEmbedded，否则 panic。
func CatalogNumber(raw string) string {
	table := embeddedTables.require()
	text := normalizeText(raw, table)
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.Is(unicode.Pd, r) || r == '\u2212' {
			return -1
		}
		return r
	}, text)
	if compact == text {
		return text
	}
	// 删除分隔符可能使原本分离的字母/组合标记或韩文字母相邻；收敛到相同规范形式，
	// 避免 a-◌́ 首次得到 a◌́、第二次才得到 a，保证编号键同样幂等。
	return normalizeText(compact, table)
}

// Loose 删除规范键中的 Unicode 标点与符号，再折叠空白并去除首尾空白。
// 输入须为 Text 或 CatalogNumber 的输出；不读取字表，不改变身份规范化规则。
// 规则变化需升级搜索与艺人投影版本，不升级 Version。
func Loose(key string) string {
	// U+02BC 是修饰字母。在去标点键里先按撇号处理，使标点两侧空白也一致。
	if strings.ContainsRune(key, '\u02bc') {
		key = CompactPunctuationSpaces(strings.ReplaceAll(key, "ʼ", "'"))
	}
	return SearchCompact(key)
}

// SearchCompact 沿用第一版搜索规则，在保留词间空格的搜索键上直接删除标点和符号。
func SearchCompact(key string) string {
	compact := strings.Map(func(r rune) rune {
		if unicode.IsPunct(r) || unicode.IsSymbol(r) || r == '\u02bc' {
			return -1
		}
		return r
	}, key)
	return strings.Join(strings.Fields(compact), " ")
}

// SearchLoose 用标点和符号分隔普通搜索词。斜杠和句点沿用紧写简称（AC/DC、S.H.E）的检索规则。
func SearchLoose(key string) string {
	words := strings.Map(func(r rune) rune {
		switch {
		case r == '/' || r == '.':
			return -1
		case unicode.IsPunct(r) || unicode.IsSymbol(r) || r == '\u02bc':
			return ' '
		default:
			return r
		}
	}, key)
	return strings.Join(strings.Fields(words), " ")
}

func normalizeText(raw string, table characterTable) string {
	text := cases.Fold().String(norm.NFKC.String(raw))
	text = stripLatinDiacritics(text)
	text = hiragana(text)
	text = strings.Map(func(r rune) rune {
		if replacement, ok := table[r]; ok {
			return replacement
		}
		return r
	}, text)
	return strings.Join(strings.Fields(text), " ")
}

func stripLatinDiacritics(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	latin := false
	for _, r := range norm.NFD.String(text) {
		if unicode.IsMark(r) {
			// 只去真正的组合变音符，不顺带删除变体选择符/组合字符连接符。
			if latin && unicode.Is(unicode.Diacritic, r) {
				continue
			}
		} else {
			latin = unicode.IsLetter(r) && unicode.Is(unicode.Latin, r)
		}
		out.WriteRune(r)
	}
	return norm.NFC.String(out.String())
}

func hiragana(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	for _, r := range text {
		switch {
		case r >= '\u30a1' && r <= '\u30f6', r == '\u30fd', r == '\u30fe':
			out.WriteRune(r - 0x60)
		case r >= '\u30f7' && r <= '\u30fa':
			// ヷ/ヸ/ヹ/ヺ 没有单字符平假名：先分解，再保留浊点。
			for _, decomposed := range norm.NFD.String(string(r)) {
				if decomposed >= '\u30a1' && decomposed <= '\u30f6' {
					decomposed -= 0x60
				}
				out.WriteRune(decomposed)
			}
		default:
			out.WriteRune(r)
		}
	}
	return norm.NFC.String(out.String())
}
