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
	{"instrumental", regexp.MustCompile(`(?i)\binstrumental\b|\boff[- ]?vocal\b|伴奏|纯音乐|純音樂|无人声|無人聲`)},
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
	promoBracketExpr = regexp.MustCompile(`\s*[\(\[（【]([^\(\)\[\]（）【】]+)[\)\]）】]`)
	promoKeywordExpr = regexp.MustCompile(`(?i)主题曲|片头曲|片尾曲|插曲|推广曲|宣传曲|印象曲|概念曲|先导曲|广告曲|应援曲|原声带|影视原声|完整版|官方版|正式版|高清版|无损版|\bost\b|电视剧|电影|网剧|动画|动漫|综艺|游戏`)
	realVersionInBracketExpr = regexp.MustCompile(`(?i)\blive\b|现场|演唱会|\bremix(?:ed|es)?\b|\bmix\b|混音|\bdj\b|\binstrumental\b|\boff[- ]?vocal\b|伴奏|纯音乐|无人声|\bkaraoke\b|卡拉\s*ok|\bacoustic\b|\bunplugged\b|不插电|\bcover(?:ed|ing)?\b|翻唱|翻自|\btribute\b|致敬|\bdemo\b|小样|\bsped[- ]?up\b|\bspeed[- ]?up\b|加速|\bslowed\b|降速|慢速|减速|\bnightcore\b|\breverb\b|降调|升调|\btv\s*size\b|\btvsize\b|\bshort\b|短版|片段|钢琴版|吉他版|粤语版?|日语版?|日文版?|韩语版?|韩文版?|英文版?|英语版?|国语版|普通话版|闽南语版?|台语版?|\benglish\b|\bcantonese\b|\bjapanese\b|\bkorean\b`)
)

// StripPromoAnnotations 仅剥离网易云等流媒体标题中明确为影视/动漫/游戏/综艺/宣传
// 说明的括号（例如「孤勇者 (《英雄联盟：双城之战》动画剧集中文主题曲)」、「大鱼 (动画电影《大鱼海棠》印象曲)」），
// 若括号内含任何真实录制版本词（Live/伴奏/翻唱/Remix/粤语版/TV Size 等）则严格保留，绝不放松防错版护栏。
func StripPromoAnnotations(title string) string {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return ""
	}
	cleaned := promoBracketExpr.ReplaceAllStringFunc(trimmed, func(segment string) string {
		inner := promoBracketExpr.FindStringSubmatch(segment)
		if len(inner) < 2 {
			return segment
		}
		foldedInner := textnorm.Fold(inner[1])
		if !promoKeywordExpr.MatchString(foldedInner) {
			return segment
		}
		if realVersionInBracketExpr.MatchString(foldedInner) {
			return segment
		}
		return ""
	})
	cleaned = strings.Join(strings.Fields(cleaned), " ")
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

// albumQualifierTokens are the version qualifiers that matter when they appear
// on an album or release name. Broad soundtrack tokens such as "tv", "anime",
// "game" and "piano" are deliberately excluded: TV animation soundtracks are
// ordinary albums, not a different recording of every track on them.
var albumQualifierTokens = map[string]struct{}{
	"live": {}, "remix": {}, "instrumental": {}, "karaoke": {}, "acoustic": {},
	"cover": {}, "demo": {}, "spedup": {}, "slowed": {}, "pitch": {},
	"nightcore": {}, "ringtone": {}, "tribute": {}, "reverb": {},
	"lang-en": {}, "lang-zh": {},
	"lang-yue": {}, "lang-ja": {}, "lang-ko": {}, "lang-minnan": {},
}

// AlbumConflict reports whether a candidate album carries a recording-version
// or language qualifier (for example "NIGHT DANCER(粤语版)" or "The Remixes")
// that the expected title/album does not. Track-name checks alone miss covers
// whose track title is unchanged while the release name declares the version.
func AlbumConflict(expected, candidateAlbum string) bool {
	if candidateAlbum == "" {
		return false
	}
	want := map[string]struct{}{}
	for _, token := range Tokens(expected) {
		if _, ok := albumQualifierTokens[token]; ok {
			want[token] = struct{}{}
		}
	}
	for _, token := range Tokens(candidateAlbum) {
		if _, ok := albumQualifierTokens[token]; !ok {
			continue
		}
		if _, ok := want[token]; !ok {
			return true
		}
	}
	return false
}
