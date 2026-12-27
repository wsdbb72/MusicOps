// Package songversion recognizes recording-version qualifiers in song titles
// (live, remix, acoustic, instrumental, cover, demo, sped up, TV size, 0.8x,
// 伴奏, 翻唱, 现场, etc.) and compares them strictly.
//
// Substring matching is deliberately avoided for ASCII tokens so titles such as
// "Alive", "Demons" or "Discover" never look like "(Live)", "(Demo)" or
// "(Cover)". Two titles are the same version only when their normalized token
// sets are identical.
package songversion

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/textnorm"
)

type tokenPattern struct {
	token string
	expr  *regexp.Regexp
}

var patterns = []tokenPattern{
	{"live", regexp.MustCompile(`(?i)\blive\b|现场|現場|演唱会|演唱會`)},
	{"remix", regexp.MustCompile(`(?i)\bremix(?:ed|es)?\b|\bmix\b|混音|dj版|\bdj\s*(?:mix|remix|version)\b`)},
	{"instrumental", regexp.MustCompile(`(?i)\binstrumental\b|\boff[- ]?vocal\b|伴奏|纯音乐版?|純音樂版?|无人声|無人聲|器乐|器樂|演奏版|乐器版|樂器版`)},
	{"karaoke", regexp.MustCompile(`(?i)\bkaraoke\b|卡拉\s*ok|卡拉\s*OK|卡拉OK`)},
	{"acoustic", regexp.MustCompile(`(?i)\bacoustic\b|\bunplugged\b|不插电|不插電`)},
	{"cover", regexp.MustCompile(`(?i)\bcover(?:ed|ing)?\b|\bcover(?:ed)?\s+by\b|翻唱|翻自`)},
	{"tribute", regexp.MustCompile(`(?i)\btribute(?:d|s|ing)?\b|致敬`)},
	{"reverb", regexp.MustCompile(`(?i)\bslowed(?:\s*\+|\s*&|\s+)?\s*reverb\b|\breverb\b`)},
	{"demo", regexp.MustCompile(`(?i)\bdemo\b|小样|小樣`)},
	{"spedup", regexp.MustCompile(`(?i)\bsped[- ]?up\b|\bspeed[- ]?up\b|加速`)},
	{"slowed", regexp.MustCompile(`(?i)\bslowed\b|降速|慢速|减速|減速`)},
	{"pitch", regexp.MustCompile(`(?i)\bdown\s*pitch\b|\bup\s*pitch\b|降调|降調|升调|升調`)},
	{"nightcore", regexp.MustCompile(`(?i)\bnightcore\b`)},
	{"extended", regexp.MustCompile(`(?i)\bextended\b`)},
	{"radioedit", regexp.MustCompile(`(?i)\bradio\s*(?:edit|version|mix)\b|电台版|電台版`)},
	{"edit", regexp.MustCompile(`(?i)\bedit\b`)},
	{"remaster", regexp.MustCompile(`(?i)\bremaster(?:ed)?\b|重制|重製`)},
	{"tv", regexp.MustCompile(`(?i)\btv\b|\btvsize\b|电视版|電視版`)},
	{"anime", regexp.MustCompile(`(?i)\banime\b|动画版|動畫版|动漫版|動漫版`)},
	{"game", regexp.MustCompile(`(?i)\bgame\b|游戏版|遊戲版`)},
	{"piano", regexp.MustCompile(`(?i)\bpiano\b|钢琴版|鋼琴版|钢琴曲|鋼琴曲`)},
	{"guitar", regexp.MustCompile(`(?i)\bguitar\b|吉他版`)},
	{"short", regexp.MustCompile(`(?i)\bshort\b|短版|片段`)},
	{"ringtone", regexp.MustCompile(`(?i)\bringtone\b|铃声|鈴聲`)},
	{"lang-en", regexp.MustCompile(`(?i)\benglish\b|\beng\s*(?:version|ver)\b|英文版?|英语版?|英語版?`)},
	{"lang-zh", regexp.MustCompile(`(?i)\bmandarin\b|\bchinese\b|中文版?|国语版?|國語版?|普通话版?|普通話版?|汉语版?|漢語版?|华语版?|華語版?`)},
	{"lang-yue", regexp.MustCompile(`(?i)\bcantonese\b|粤语版?|粵語版?|广东话版?|廣東話版?`)},
	{"lang-ja", regexp.MustCompile(`(?i)\bjapanese\b|日语版?|日語版?|日文版?|日本語`)},
	{"lang-ko", regexp.MustCompile(`(?i)\bkorean\b|韩语版?|韓語版?|韩文版?|韓文版?`)},
	{"lang-minnan", regexp.MustCompile(`(?i)闽南语版?|閩南語版?|台语版?|臺語版?|台湾话|台灣話|客家话版?|客家話版?`)},
}

var speedMultiplier = regexp.MustCompile(`(?i)\b(\d+(?:\.\d+)?)\s*x\b`)

// Normalize returns the comparison form used for token detection.
func Normalize(value string) string {
	return textnorm.Fold(value)
}

// Tokens returns the sorted canonical version tokens in text, preserving
// multiplicity. A title whose body already contains "Live" or "Remix" must not
// collapse to the same token multiset as the studio version when a parenthesized
// qualifier adds the same word again ("Live Forever" vs "Live Forever (Live)").
// "完整版" is intentionally treated as filler so the historical
// "触电 (完整版)" == "觸電" behaviour stays intact.
func Tokens(text string) []string {
	folded := Normalize(text)
	if folded == "" {
		return nil
	}
	out := []string{}
	for _, item := range patterns {
		for range item.expr.FindAllStringIndex(folded, -1) {
			out = append(out, item.token)
		}
	}
	for _, match := range speedMultiplier.FindAllStringSubmatch(folded, -1) {
		if len(match) < 2 || match[1] == "" {
			continue
		}
		value, err := strconv.ParseFloat(match[1], 64)
		if err != nil {
			continue
		}
		out = append(out, "speed:"+strconv.FormatFloat(value, 'f', -1, 64)+"x")
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// Equal reports whether both titles carry exactly the same version qualifiers.
func Equal(left, right string) bool {
	a, b := Tokens(left), Tokens(right)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Conflict reports whether two titles disagree on version qualifiers in either
// direction (the candidate has a qualifier the request lacks, or vice versa).
func Conflict(expected, candidate string) bool {
	return !Equal(expected, candidate)
}

var (
	promoKeywordExpr = regexp.MustCompile(`(?i)主题曲|片头曲|片尾曲|插曲|推广曲|宣传曲|印象曲|概念曲|先导曲|广告曲|应援曲|原声带|影视原声|完整版|官方版|正式版|高清版|无损版|\bost\b|电视剧|电影|网剧|动画|动漫|综艺|游戏`)
	// extraRealVersionInBracketExpr 补充 patterns 未单独收录但可能出现在括号内的版本词（如单独的 DJ）。
	extraRealVersionInBracketExpr = regexp.MustCompile(`(?i)\bdj\b`)
	// explicitLangZhInBracketExpr 区分“中文版/国语版”等真实语言版本与“中文主题曲/中文原声带”等宣发修饰。
	explicitLangZhInBracketExpr = regexp.MustCompile(`(?i)\bmandarin\b|\bchinese\b|中文版|国语版|普通话版|汉语版|华语版`)
	// explicitTVVersionInBracketExpr 区分“TV Size/TV Ver./电视版”等真实版本与“TV动画《xxx》主题曲”等宣发前缀。
	explicitTVVersionInBracketExpr = regexp.MustCompile(`(?i)\btv\s*(?:size|ver\.?|version|edit|mix|cut)\b|\btvsize\b|电视版`)
)

func hasRealVersionInBracket(inner string) bool {
	foldedInner := Normalize(inner)
	if foldedInner == "" {
		return false
	}
	for _, tok := range Tokens(inner) {
		switch tok {
		case "remaster":
			continue
		case "lang-zh":
			if explicitLangZhInBracketExpr.MatchString(foldedInner) {
				return true
			}
		case "tv":
			if explicitTVVersionInBracketExpr.MatchString(foldedInner) {
				return true
			}
		default:
			return true
		}
	}
	return extraRealVersionInBracketExpr.MatchString(foldedInner)
}

func promoBracketKind(r rune) (kind int, isOpen bool, ok bool) {
	switch r {
	case '(', '（':
		return 1, true, true
	case ')', '）':
		return 1, false, true
	case '[', '【':
		return 2, true, true
	case ']', '】':
		return 2, false, true
	case '《':
		return 3, true, true
	case '》':
		return 3, false, true
	default:
		return 0, false, false
	}
}

func findBalancedPromoBracketEnd(runes []rune, start int) (int, bool) {
	openKind, isOpen, ok := promoBracketKind(runes[start])
	// 仅 ()/（）/[]/【】 可作为外层宣发括号剥离；《》仅作为内部嵌套配对追踪。
	if !ok || !isOpen || openKind == 3 {
		return -1, false
	}
	stack := []int{openKind}
	for i := start + 1; i < len(runes); i++ {
		kind, open, matched := promoBracketKind(runes[i])
		if !matched {
			continue
		}
		if open {
			stack = append(stack, kind)
			continue
		}
		for pos := len(stack) - 1; pos >= 0; pos-- {
			if stack[pos] == kind {
				stack = stack[:pos]
				break
			}
		}
		if len(stack) == 0 {
			return i, true
		}
	}
	return -1, false
}

func isASCIIAlphaNum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// StripPromoAnnotations 仅剥离网易云等流媒体标题中明确为影视/动漫/游戏/综艺/宣传
// 说明的括号（支持平衡嵌套括号，例如「孤勇者 (《英雄联盟：双城之战》动画剧集中文主题曲)」、
// 「某曲 (《剧名 (第一季)》主题曲)」），若括号内含任何真实录制版本词（Live/伴奏/器乐/
// 演奏版/Extended/Radio Edit/0.8x/翻唱/Remix/粤语版/TV Size 等）则严格保留，绝不放松防错版护栏。
func StripPromoAnnotations(title string) string {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	var out strings.Builder
	out.Grow(len(trimmed))
	var lastWritten rune
	hasWritten := false
	for i := 0; i < len(runes); {
		end, balanced := findBalancedPromoBracketEnd(runes, i)
		if balanced {
			inner := string(runes[i+1 : end])
			foldedInner := textnorm.Fold(inner)
			if promoKeywordExpr.MatchString(foldedInner) && !hasRealVersionInBracket(inner) {
				if hasWritten && end+1 < len(runes) && isASCIIAlphaNum(lastWritten) && isASCIIAlphaNum(runes[end+1]) {
					out.WriteByte(' ')
					lastWritten = ' '
				}
				i = end + 1
				continue
			}
			for j := i; j <= end; j++ {
				out.WriteRune(runes[j])
				lastWritten = runes[j]
				hasWritten = true
			}
			i = end + 1
			continue
		}
		out.WriteRune(runes[i])
		lastWritten = runes[i]
		hasWritten = true
		i++
	}
	cleaned := strings.Join(strings.Fields(out.String()), " ")
	if cleaned == "" {
		return trimmed
	}
	return cleaned
}

// TokensForStreaming 在提取版本 token 前先剥离明确的非版本宣传括号并忽略 remaster
// （与 PT 链路的 editionKey/versionTokenSet 保持一致），避免把正规 Remaster 发行版或
// 网易云影视剧主题曲括注误判为版本冲突。
func TokensForStreaming(text string) []string {
	raw := Tokens(StripPromoAnnotations(text))
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, tok := range raw {
		if tok == "remaster" {
			continue
		}
		out = append(out, tok)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ConflictForStreaming reports whether two streaming titles disagree on real
// recording-version qualifiers after stripping non-version promo annotations
// and ignoring remaster tags.
func ConflictForStreaming(expected, candidate string) bool {
	a, b := TokensForStreaming(expected), TokensForStreaming(candidate)
	if len(a) != len(b) {
		return true
	}
	for i := range a {
		if a[i] != b[i] {
			return true
		}
	}
	return false
}

// albumQualifierTokens are the non-language version qualifiers that matter when
// they appear on an album or release name. Broad soundtrack tokens such as "tv",
// "anime", "game" and "piano" are deliberately excluded: TV animation
// soundtracks are ordinary albums, not a different recording of every track on them.
var albumQualifierTokens = map[string]struct{}{
	"live": {}, "remix": {}, "instrumental": {}, "karaoke": {}, "acoustic": {},
	"cover": {}, "demo": {}, "spedup": {}, "slowed": {}, "pitch": {},
	"nightcore": {}, "ringtone": {}, "tribute": {}, "reverb": {},
}

// albumExplicitLangPatterns 仅匹配专辑名中显式的语言版本后缀（如“中文版”“国语版”
// “粤语版”“English Ver.”“Cantonese Version”），避免把“中文原声带”“国语专辑”
// 等普通专辑名误判为翻译/翻唱版本冲突。
var albumExplicitLangPatterns = []tokenPattern{
	{"lang-en", regexp.MustCompile(`(?i)\b(?:english|eng)\s*(?:version|ver\.?|edition|mix|edit)\b|英文版|英语版`)},
	{"lang-zh", regexp.MustCompile(`(?i)\b(?:mandarin|chinese)\s*(?:version|ver\.?|edition|mix|edit)\b|中文版|国语版|普通话版|汉语版|华语版`)},
	{"lang-yue", regexp.MustCompile(`(?i)\bcantonese\s*(?:version|ver\.?|edition|mix|edit)\b|粤语版|广东话版`)},
	{"lang-ja", regexp.MustCompile(`(?i)\bjapanese\s*(?:version|ver\.?|edition|mix|edit)\b|日语版|日文版`)},
	{"lang-ko", regexp.MustCompile(`(?i)\bkorean\s*(?:version|ver\.?|edition|mix|edit)\b|韩语版|韩文版`)},
	{"lang-minnan", regexp.MustCompile(`(?i)闽南语版|台语版|客家话版`)},
}

var albumLangTokenSet = map[string]struct{}{
	"lang-en": {}, "lang-zh": {}, "lang-yue": {}, "lang-ja": {}, "lang-ko": {}, "lang-minnan": {},
}

func candidateAlbumQualifierTokens(candidateAlbum string) []string {
	stripped := StripPromoAnnotations(candidateAlbum)
	folded := Normalize(stripped)
	if folded == "" {
		return nil
	}
	seen := map[string]struct{}{}
	out := []string{}
	add := func(tok string) {
		if _, ok := seen[tok]; !ok {
			seen[tok] = struct{}{}
			out = append(out, tok)
		}
	}
	for _, token := range Tokens(stripped) {
		if _, ok := albumQualifierTokens[token]; ok {
			add(token)
		}
	}
	for _, item := range albumExplicitLangPatterns {
		if item.expr.MatchString(folded) {
			add(item.token)
		}
	}
	return out
}

// AlbumConflict reports whether a candidate album carries a recording-version
// or explicit language-version qualifier (for example "NIGHT DANCER(粤语版)" or
// "The Remixes") that the expected title/album does not. Track-name checks
// alone miss covers whose track title is unchanged while the release name
// declares the version; ordinary album labels such as "中文原声带" or "国语专辑"
// do not trigger a false conflict.
func AlbumConflict(expected, candidateAlbum string) bool {
	if strings.TrimSpace(candidateAlbum) == "" {
		return false
	}
	want := map[string]struct{}{}
	strippedExpected := StripPromoAnnotations(expected)
	for _, token := range Tokens(strippedExpected) {
		if _, ok := albumQualifierTokens[token]; ok {
			want[token] = struct{}{}
		}
		if _, ok := albumLangTokenSet[token]; ok {
			want[token] = struct{}{}
		}
	}
	foldedExpected := Normalize(strippedExpected)
	for _, item := range albumExplicitLangPatterns {
		if item.expr.MatchString(foldedExpected) {
			want[item.token] = struct{}{}
		}
	}
	for _, token := range candidateAlbumQualifierTokens(candidateAlbum) {
		if _, ok := want[token]; !ok {
			return true
		}
	}
	return false
}
