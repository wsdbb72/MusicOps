package fillverify

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"golang.org/x/text/width"
)

// Source 描述一条可供校验的原文来源。
type Source struct {
	Kind     string `json:"kind,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Encoding string `json:"encoding,omitempty"`
	Text     string `json:"text,omitempty"`
	Quote    string `json:"quote,omitempty"`
}

// Proposal 是一条元数据修复提案。
type Proposal struct {
	Field            string              `json:"field"`
	Value            string              `json:"value"`
	Before           string              `json:"before,omitempty"`
	Path             string              `json:"path,omitempty"`
	Quote            string              `json:"quote,omitempty"`
	Source           string              `json:"source,omitempty"`
	Encoding         string              `json:"encoding,omitempty"`
	OriginalTags     map[string][]string `json:"original_tags,omitempty"`
	Sources          []Source            `json:"sources,omitempty"`
	LegacyCandidates []Candidate         `json:"legacy_candidates,omitempty"`
}

// Result 是提案校验结果。
type Result struct {
	OK              bool   `json:"ok"`
	Accepted        bool   `json:"accepted"`
	Verified        bool   `json:"verified"`
	NeedsReview     bool   `json:"needs_review"`
	Reason          string `json:"reason,omitempty"`
	Source          string `json:"source,omitempty"`
	Quote           string `json:"quote,omitempty"`
	Encoding        string `json:"encoding,omitempty"`
	VersionConflict bool   `json:"version_conflict,omitempty"`
}

type VerifyProposalInput = Proposal
type Verification = Result

var (
	fieldAliases = map[string]string{
		"albumartist": "album_artist", "album_artist": "album_artist",
		"tracknumber": "track_number", "track": "track_number", "track_number": "track_number",
		"discnumber": "disc_number", "disc": "disc_number", "disc_number": "disc_number",
		"date": "year", "year": "year", "release_date": "year",
	}
	versionPatterns = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"live", regexp.MustCompile(`(?i)(^|[^a-z0-9])live([^a-z0-9]|$)`)},
		{"remix", regexp.MustCompile(`(?i)(^|[^a-z0-9])(remix|rmx)([^a-z0-9]|$)`)},
		{"acoustic", regexp.MustCompile(`(?i)(^|[^a-z0-9])acoustic([^a-z0-9]|$)`)},
		{"instrumental", regexp.MustCompile(`(?i)(^|[^a-z0-9])instrumental([^a-z0-9]|$)`)},
		{"cover", regexp.MustCompile(`(?i)(^|[^a-z0-9])cover([^a-z0-9]|$)`)},
		{"dj", regexp.MustCompile(`(?i)(^|[^a-z0-9])dj([^a-z0-9]|$)`)},
		{"demo", regexp.MustCompile(`(?i)(^|[^a-z0-9])demo([^a-z0-9]|$)`)},
		{"remaster", regexp.MustCompile(`(?i)(^|[^a-z0-9])remaster(ed)?([^a-z0-9]|$)`)},
		{"karaoke", regexp.MustCompile(`(?i)(^|[^a-z0-9])(karaoke|ktv)([^a-z0-9]|$)`)},
		{"unplugged", regexp.MustCompile(`(?i)(^|[^a-z0-9])unplugged([^a-z0-9]|$)`)},
		{"edit", regexp.MustCompile(`(?i)(^|[^a-z0-9])(radio edit|edit)([^a-z0-9]|$)`)},
		{"mix", regexp.MustCompile(`(?i)(^|[^a-z0-9])(extended mix|original mix|club mix|dub mix|mix)([^a-z0-9]|$)`)},
		{"instrumental", regexp.MustCompile(`伴奏|纯音乐|純音樂|演奏版|インスト|インストゥルメンタル|オフヴォーカル`)},
		{"live", regexp.MustCompile(`现场|現場|演唱会|演唱會|ライブ|ライヴ`)},
		{"cover", regexp.MustCompile(`翻唱|カバー`)},
		{"remix", regexp.MustCompile(`混音|リミックス`)},
		{"remaster", regexp.MustCompile(`重制|重製|母带|母帶|リマスター|リマスタリング`)},
		{"karaoke", regexp.MustCompile(`(?i)卡拉ok|伴唱|カラオケ`)},
		{"unplugged", regexp.MustCompile(`不插电|不插電|アンプラグド`)},
		{"demo", regexp.MustCompile(`小样|小樣|デモ`)},
		{"acoustic", regexp.MustCompile(`アコースティック`)},
	}
	trackNumberPattern = regexp.MustCompile(`(?i)^\s*0*(\d{1,3})\s*(?:[/／-]|$)`)
)

// VersionTags 提取文本中的标准化版本属性集合。全角字母、半角假名先经
// width.Fold 归一化，繁体/日文等价版本词映射到与简体/英文相同的规范 token。
func VersionTags(text string) []string {
	set := map[string]bool{}
	folded := width.Fold.String(text)
	for _, item := range versionPatterns {
		if item.re.MatchString(folded) {
			set[item.name] = true
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func normalizeField(field string) string {
	key := strings.ToLower(strings.TrimSpace(field))
	key = strings.ReplaceAll(key, "-", "_")
	key = strings.ReplaceAll(key, " ", "_")
	if alias, ok := fieldAliases[key]; ok {
		return alias
	}
	return key
}

func tagKeysForField(field string) []string {
	switch normalizeField(field) {
	case "title":
		return []string{"TITLE", "title"}
	case "artist":
		return []string{"ARTIST", "ARTISTS", "artist"}
	case "album_artist", "albumartist":
		return []string{"ALBUMARTIST", "ALBUMARTISTS", "album_artist", "albumartist"}
	case "album":
		return []string{"ALBUM", "album"}
	case "year":
		return []string{"DATE", "YEAR", "date", "year"}
	case "track_number":
		return []string{"TRACKNUMBER", "tracknumber"}
	case "disc_number":
		return []string{"DISCNUMBER", "discnumber"}
	case "genre":
		return []string{"GENRE", "genre"}
	case "composer":
		return []string{"COMPOSER", "composer"}
	case "lyrics":
		return []string{"LYRICS", "lyrics"}
	}
	return []string{strings.ToUpper(strings.TrimSpace(field)), field}
}

func normalizeText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

func valueInText(text, value, field string) bool {
	value = strings.TrimSpace(value)
	if value == "" || strings.TrimSpace(text) == "" {
		return false
	}
	// MusicOps 给每份歌词末尾追加统一署名。署名不是刮削内容，逐字校验时
	// 先剥掉再比较，避免合法的署名歌词被判成“候选值不在原文中”。
	if normalizeField(field) == "lyrics" {
		value = strings.TrimSpace(lrc.TrimAttribution(value))
		text = strings.TrimSpace(lrc.TrimAttribution(text))
		if value == "" {
			return false
		}
	}
	if strings.Contains(normalizeText(text), normalizeText(value)) {
		return true
	}
	if normalizeField(field) == "track_number" {
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err == nil && n > 0 {
			matches := trackNumberPattern.FindStringSubmatch(strings.TrimSpace(text))
			if len(matches) == 2 {
				got, convErr := strconv.Atoi(matches[1])
				if convErr == nil && got == n {
					return true
				}
			}
		}
	}
	return false
}

func fieldCarriesVersion(field string) bool {
	switch normalizeField(field) {
	case "title", "album":
		return true
	default:
		return false
	}
}

func baselineTexts(p Proposal, field string) []string {
	if !fieldCarriesVersion(field) {
		return nil
	}
	field = normalizeField(field)
	var texts []string
	hasFieldText := false
	if strings.TrimSpace(p.Before) != "" {
		texts = append(texts, p.Before)
		hasFieldText = true
	}
	keys := map[string]bool{}
	for _, key := range tagKeysForField(field) {
		keys[key] = true
	}
	for key, values := range p.OriginalTags {
		if !keys[key] && !keys[strings.ToUpper(key)] {
			continue
		}
		for _, value := range values {
			texts = append(texts, value)
			if strings.TrimSpace(value) != "" {
				hasFieldText = true
			}
		}
	}
	// 标题字段仅在缺少明确的标签/Before 基线时才用文件名兜底；非版本字段
	// 绝不把路径中的 Live/Cover 等词并入版本守卫基线。
	if field == "title" && !hasFieldText && strings.TrimSpace(p.Path) != "" {
		base := filepath.Base(p.Path)
		texts = append(texts, base, strings.TrimSuffix(base, filepath.Ext(base)))
	}
	return texts
}

// VerifyProposal 校验修复提案是否有可验证的原文来源，并守卫版本关键词不被增删篡改。
func VerifyProposal(p Proposal) Result {
	field := normalizeField(p.Field)
	value := strings.TrimSpace(p.Value)
	result := Result{}
	if value == "" {
		result.Reason = "empty_value"
		result.NeedsReview = true
		return result
	}
	if field == "" {
		result.Reason = "missing_field"
		result.NeedsReview = true
		return result
	}

	if fieldCarriesVersion(field) {
		originalVersions := map[string]bool{}
		for _, text := range baselineTexts(p, field) {
			for _, tag := range VersionTags(text) {
				originalVersions[tag] = true
			}
		}
		proposedVersions := VersionTags(value)
		for _, version := range proposedVersions {
			if !originalVersions[version] {
				result.VersionConflict = true
				result.NeedsReview = true
				result.Reason = fmt.Sprintf("version_conflict: 提案新增或篡改了版本属性 %s", version)
				return result
			}
		}
		for version := range originalVersions {
			found := false
			for _, proposed := range proposedVersions {
				if proposed == version {
					found = true
					break
				}
			}
			if !found {
				result.VersionConflict = true
				result.NeedsReview = true
				result.Reason = fmt.Sprintf("version_conflict: 提案删除了版本属性 %s", version)
				return result
			}
		}
	}

	type sourceEntry struct {
		kind     string
		encoding string
		text     string
	}
	var sources []sourceEntry
	addSource := func(kind, encoding, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		sources = append(sources, sourceEntry{kind: kind, encoding: encoding, text: text})
	}
	seenTags := map[string]bool{}
	for _, key := range tagKeysForField(field) {
		values, ok := p.OriginalTags[key]
		if !ok {
			for candidateKey, candidateValues := range p.OriginalTags {
				if strings.EqualFold(candidateKey, key) {
					values, ok = candidateValues, true
					break
				}
			}
		}
		if !ok {
			continue
		}
		for _, v := range values {
			if seenTags[key+"\x00"+v] {
				continue
			}
			seenTags[key+"\x00"+v] = true
			addSource("tag", "", v)
			for _, candidate := range LegacyEncoding(v) {
				if candidate.NeedsReview {
					continue
				}
				addSource("legacy_encoding", candidate.Encoding, candidate.Value)
			}
		}
		if len(values) > 1 {
			addSource("tag", "", strings.Join(values, " / "))
			addSource("tag", "", strings.Join(values, ", "))
		}
	}
	for _, source := range p.Sources {
		addSource(source.Kind, source.Encoding, source.Text)
		if source.Quote != "" {
			addSource(source.Kind, source.Encoding, source.Quote)
		}
	}
	if strings.TrimSpace(p.Source) != "" {
		// Source 只作为来源类型提示，不能把调用方自报字符串当作原文来源；
		// 原文必须来自标签、文件路径、显式 Sources 或乱码解码候选。
		sourceKind := strings.ToLower(strings.TrimSpace(p.Source))
		switch sourceKind {
		case "path", "file", "filename", "tag", "legacy", "legacy_encoding":
		default:
			// 未知来源类型不产生证据，仅继续检查真实来源。
		}
	}
	if strings.TrimSpace(p.Path) != "" {
		base := filepath.Base(p.Path)
		addSource("path", "", p.Path)
		addSource("path", "", base)
		addSource("path", "", strings.TrimSuffix(base, filepath.Ext(base)))
		for _, part := range strings.FieldsFunc(p.Path, func(r rune) bool { return r == '/' || r == '\\' }) {
			addSource("path", "", part)
		}
	}
	for _, candidate := range p.LegacyCandidates {
		if candidate.NeedsReview {
			continue
		}
		if p.Encoding != "" && !strings.EqualFold(p.Encoding, candidate.Encoding) {
			continue
		}
		addSource("legacy_encoding", candidate.Encoding, candidate.Value)
	}
	// 对原始引文也尝试解码旧编码，允许用还原后的文本校验。
	for _, text := range []string{p.Quote, p.Before} {
		for _, candidate := range LegacyEncoding(text) {
			if candidate.NeedsReview {
				continue
			}
			addSource("legacy_encoding", candidate.Encoding, candidate.Value)
		}
	}

	quote := strings.TrimSpace(p.Quote)
	if len(sources) == 0 {
		result.NeedsReview = true
		result.Reason = "missing_source: 缺少可验证的原文来源（原始标签、文件路径或乱码解码候选）"
		return result
	}
	if quote != "" {
		quoteFound := false
		var quoteSource sourceEntry
		for _, source := range sources {
			if containsFold(source.text, quote) || normalizeText(source.text) == normalizeText(quote) {
				quoteFound = true
				quoteSource = source
				break
			}
		}
		if !quoteFound {
			result.NeedsReview = true
			result.Reason = "quote_not_found: 引文不在原始标签、路径或乱码解码候选中"
			return result
		}
		if !valueInText(quote, value, field) {
			result.NeedsReview = true
			result.Reason = "value_not_in_quote: 候选值不在引文中"
			return result
		}
		result.Accepted, result.OK, result.Verified = true, true, true
		result.Quote = quote
		result.Source = quoteSource.kind
		result.Encoding = quoteSource.encoding
		return result
	}

	for _, source := range sources {
		if source.kind == "legacy_encoding" && p.Encoding != "" && !strings.EqualFold(p.Encoding, source.encoding) {
			continue
		}
		if valueInText(source.text, value, field) {
			result.Accepted, result.OK, result.Verified = true, true, true
			result.Source = source.kind
			result.Encoding = source.encoding
			result.Quote = source.text
			return result
		}
	}
	result.NeedsReview = true
	result.Reason = "value_not_found: 候选值未在原始标签、路径或乱码解码候选中找到"
	return result
}

// Verify 是 VerifyProposal 的简写别名。
func Verify(p Proposal) Result { return VerifyProposal(p) }
