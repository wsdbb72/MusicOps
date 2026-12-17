package parser

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/transform"
)

type decodedText struct {
	content, encoding string
	score             int
}

// 最优候选和其余候选均按评分排列，供 FILE 引用裁决。
func decodeCueText(data []byte) (decodedText, []decodedText, error) {
	return decodeText(data, "CUE")
}

// DecodeText 返回受支持的文本编码及其解码结果，拒绝无效编码和不支持的控制字符。
func DecodeText(data []byte) (string, string, error) {
	best, _, err := decodeText(data, "text")
	return best.content, best.encoding, err
}

func decodeText(data []byte, kind string) (decodedText, []decodedText, error) {
	if bytes.HasPrefix(data, []byte{0x00, 0x00, 0xfe, 0xff}) || bytes.HasPrefix(data, []byte{0xff, 0xfe, 0x00, 0x00}) {
		return decodedText{}, nil, fmt.Errorf("unsupported UTF-32 %s encoding", kind)
	}
	if bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) {
		if !utf8.Valid(data[3:]) {
			return decodedText{}, nil, fmt.Errorf("unsupported %s encoding", kind)
		}
		return validatedText(string(data[3:]), "utf-8-bom", kind)
	}
	if bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
		if len(data[2:])%2 != 0 {
			return decodedText{}, nil, fmt.Errorf("invalid UTF-16 %s encoding", kind)
		}
		littleEndian := data[0] == 0xff
		units := make([]uint16, (len(data)-2)/2)
		for index := range units {
			if littleEndian {
				units[index] = binary.LittleEndian.Uint16(data[2+index*2:])
			} else {
				units[index] = binary.BigEndian.Uint16(data[2+index*2:])
			}
		}
		if !validUTF16Units(units) {
			return decodedText{}, nil, fmt.Errorf("invalid UTF-16 %s encoding", kind)
		}
		return validatedText(string(utf16.Decode(units)), "utf-16", kind)
	}
	if utf8.Valid(data) {
		return validatedText(string(data), "utf-8", kind)
	}
	type decoder struct {
		name string
		enc  transform.Transformer
	}
	decoders := []decoder{
		{"gbk", simplifiedchinese.GBK.NewDecoder()},
		{"shift-jis", japanese.ShiftJIS.NewDecoder()},
		{"big5", traditionalchinese.Big5.NewDecoder()},
	}
	if kind == "CUE" {
		decoders = append(decoders, decoder{"windows-1252", charmap.Windows1252.NewDecoder()})
	}
	var candidates []decodedText
	for candidateIndex, candidate := range decoders {
		decoded, _, decodeErr := transform.Bytes(candidate.enc, data)
		if decodeErr != nil || !utf8.Valid(decoded) || strings.ContainsRune(string(decoded), utf8.RuneError) || !validText(string(decoded)) {
			continue
		}
		content := string(decoded)
		score := decodedTextScore(content, candidate.name)*10 - candidateIndex
		if score > -1000 {
			// 单字节西文能解出许多东亚编码的原文，只有文件名佐证时才优先。
			if candidate.name == "windows-1252" {
				score = math.MinInt
			}
			candidates = append(candidates, decodedText{content, candidate.name, score})
		}
	}
	if len(candidates) > 0 {
		sort.SliceStable(candidates, func(i, j int) bool {
			return candidates[i].score > candidates[j].score
		})
		return candidates[0], candidates[1:], nil
	}
	return decodedText{}, nil, fmt.Errorf("unsupported %s encoding", kind)
}

func validatedText(value, encoding, kind string) (decodedText, []decodedText, error) {
	if !validText(value) {
		return decodedText{}, nil, fmt.Errorf("%s contains unsupported control characters", kind)
	}
	return decodedText{content: value, encoding: encoding}, nil, nil
}

func validText(value string) bool {
	for _, character := range value {
		if unicode.IsControl(character) && character != '\n' && character != '\r' && character != '\t' {
			return false
		}
	}
	return true
}

func validUTF16Units(units []uint16) bool {
	for index := 0; index < len(units); index++ {
		unit := units[index]
		switch {
		case unit >= 0xd800 && unit <= 0xdbff:
			if index+1 >= len(units) || units[index+1] < 0xdc00 || units[index+1] > 0xdfff {
				return false
			}
			index++
		case unit >= 0xdc00 && unit <= 0xdfff:
			return false
		}
	}
	return true
}

func decodedTextScore(value, encoding string) int {
	score := 0
	for _, character := range value {
		switch {
		case encoding == "windows-1252" && character >= utf8.RuneSelf:
			continue
		case character == utf8.RuneError:
			score -= 200
		case unicode.IsControl(character) && character != '\n' && character != '\r' && character != '\t':
			score -= 100
		case character >= 0xff61 && character <= 0xff9f:
			// 普通 CUE 中的半角片假名常见于把 GBK 或 Big5 误解成 Shift-JIS。
			score -= 20
		case unicode.In(character, unicode.Hiragana, unicode.Katakana):
			// GBK 汉字也可能按 Big5 解出假名，Big5 候选中的假名不加分。
			if encoding != "big5" {
				score += 24
			}
		case unicode.In(character, unicode.Han):
			score += 8
			if strings.ContainsRune("專輯藝術樂體國語錄聲華萬與為來時對門風龍學會", character) {
				score += 6
			}
			if strings.ContainsRune("专辑艺术乐体国语录声华万与为来时对门风龙学会", character) {
				score += 6
			}
		case unicode.IsLetter(character) || unicode.IsDigit(character):
			score += 3
		case unicode.IsSpace(character) || unicode.IsPunct(character) || unicode.IsSymbol(character):
			score++
		}
	}
	return score
}

func safeRuneLimit(value string, maxBytes int) int {
	bytesUsed := 0
	runesUsed := 0
	for _, character := range value {
		runeBytes := utf8.RuneLen(character)
		if runeBytes < 0 || bytesUsed+runeBytes > maxBytes {
			break
		}
		bytesUsed += runeBytes
		runesUsed++
	}
	return runesUsed
}

func truncateUTF8Bytes(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	return string([]rune(value)[:safeRuneLimit(value, maxBytes)])
}
