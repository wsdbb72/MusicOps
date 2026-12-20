// Package fillverify 提供旧编码乱码还原与标签修复提案的原文引文校验。
package fillverify

import (
	"bytes"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

// Candidate 是一条旧编码解码候选及其置信度。
type Candidate struct {
	Encoding    string  `json:"encoding"`
	Value       string  `json:"value"`
	Confidence  float64 `json:"confidence"`
	NeedsReview bool    `json:"needs_review,omitempty"`
}

// 兼容常见调用方对候选类型的不同命名。
type LegacyCandidate = Candidate
type EncodingCandidate = Candidate

// LegacyEncoding 检测 Latin-1/Windows-1252 误解码的 GBK、Big5、Shift-JIS 乱码，
// 返回可无损往返的解码候选及启发式置信度，按置信度从高到低排序。
func LegacyEncoding[T ~string | ~[]byte](input T) []Candidate {
	raw := []byte(input)
	type collected struct {
		encoding    string
		value       string
		needsReview bool
	}
	var rawCandidates []collected
	seen := map[string]int{}
	collect := func(bytes []byte, needsReview bool) {
		for _, reading := range metadata.LegacyReadings(bytes) {
			key := reading.Encoding + "\x00" + reading.Value
			if index, ok := seen[key]; ok {
				if needsReview {
					rawCandidates[index].needsReview = true
				}
				continue
			}
			seen[key] = len(rawCandidates)
			rawCandidates = append(rawCandidates, collected{encoding: reading.Encoding, value: reading.Value, needsReview: needsReview})
		}
	}
	// 未解码的旧编码字节本身就是非法 UTF-8；若输入已是 UTF-8 文本，只把它按
	// Latin-1/Windows-1252 重新编码回单字节再检测，避免把正常 UTF-8 西文/中文
	// 的字节序列误当作乱码。短全重音西文词（如 éà、ÅÄ）重新编码后可能只有
	// 2~3 字节并能凑成一个 CJK 双字节序列，必须标为低置信度待复核，不能自动改写。
	validUTF8 := utf8.Valid(raw)
	westernWord := validUTF8 && isPlausibleWesternText(raw)
	if validUTF8 {
		for _, enc := range []encoding.Encoding{charmap.Windows1252, charmap.ISO8859_1} {
			encoded, err := enc.NewEncoder().Bytes(raw)
			if err != nil || bytes.Equal(encoded, raw) || !hasHighByte(encoded) {
				continue
			}
			collect(encoded, westernWord && len(encoded) < 4)
		}
	} else {
		collect(raw, false)
	}
	if len(rawCandidates) == 0 {
		return nil
	}
	candidates := make([]Candidate, 0, len(rawCandidates))
	for _, item := range rawCandidates {
		confidence := legacyConfidence(item.encoding, item.value)
		if item.needsReview {
			confidence *= 0.25
			if confidence > 0.3 {
				confidence = 0.3
			}
		}
		candidates = append(candidates, Candidate{
			Encoding: item.encoding, Value: item.value, Confidence: confidence, NeedsReview: item.needsReview,
		})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Confidence != candidates[j].Confidence {
			return candidates[i].Confidence > candidates[j].Confidence
		}
		if candidates[i].Encoding != candidates[j].Encoding {
			return candidates[i].Encoding < candidates[j].Encoding
		}
		return candidates[i].Value < candidates[j].Value
	})
	return candidates
}

func legacyConfidence(encoding, value string) float64 {
	runes := []rune(value)
	if len(runes) == 0 {
		return 0
	}
	cjk := 0
	kana := 0
	printable := 0
	for _, r := range runes {
		if r >= 0x4e00 && r <= 0x9fff {
			cjk++
			printable++
			continue
		}
		if (r >= 0x3040 && r <= 0x30ff) || (r >= 0x31f0 && r <= 0x31ff) {
			kana++
			printable++
			continue
		}
		if r >= 0x3000 && r <= 0x303f || r >= 0xff00 && r <= 0xffef {
			printable++
			continue
		}
		if r >= 0x20 && r != 0x7f {
			printable++
		}
	}
	base := 0.55 + 0.25*float64(printable)/float64(len(runes)) + 0.15*float64(cjk)/float64(len(runes))
	if kana > 0 {
		base += 0.03
	}
	if encoding == "GBK" || encoding == "Big5" {
		base += 0.02
	}
	if encoding == "Shift-JIS" && kana == 0 {
		base -= 0.04
	}
	if base > 0.99 {
		base = 0.99
	}
	if base < 0.05 {
		base = 0.05
	}
	return base
}

// DecodeLegacy 是 LegacyEncoding 的别名，返回首个可信的候选值与编码。
// 被标记为 NeedsReview 的候选不会用于自动改写。
func DecodeLegacy[T ~string | ~[]byte](input T) (string, string, bool) {
	for _, candidate := range LegacyEncoding(input) {
		if candidate.NeedsReview {
			continue
		}
		return candidate.Value, candidate.Encoding, true
	}
	return "", "", false
}

func isPlausibleWesternText(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	hasLetter := false
	for _, r := range string(raw) {
		if r > unicode.MaxASCII {
			if !unicode.Is(unicode.Latin, r) && !unicode.IsPunct(r) {
				return false
			}
			if unicode.IsLetter(r) {
				hasLetter = true
			}
			continue
		}
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			return false
		}
		if unicode.IsLetter(r) {
			hasLetter = true
			continue
		}
		if !unicode.IsPunct(r) && !unicode.IsSpace(r) && !unicode.IsDigit(r) && !unicode.IsSymbol(r) {
			return false
		}
	}
	return hasLetter
}

func hasHighByte(raw []byte) bool {
	for _, b := range raw {
		if b >= 0x80 {
			return true
		}
	}
	return false
}

func containsFold(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(strings.TrimSpace(needle)))
}
