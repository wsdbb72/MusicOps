package metadata

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const titleFeatureMarker = `(?i:feat\.|ft\.|featuring)[\p{Zs}\t]+`

var (
	bracketFeature = regexp.MustCompile(`^[\p{Zs}\t]*` + titleFeatureMarker)
	inlineFeature  = regexp.MustCompile(`[\p{Zs}\t]+` + titleFeatureMarker)
)

// TitleFeaturedArtists 按出现次序取曲名明示的嘉宾，括注与正文分别识别。
func TitleFeaturedArtists(title string) []string {
	var names []string
	add := func(raw string) {
		for _, name := range CanonicalArtistNames(raw) {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	inline := func(raw string) {
		start := -1
		for _, marker := range inlineFeature.FindAllStringIndex(raw, -1) {
			if start >= 0 {
				add(raw[start:marker[0]])
			}
			start = marker[1]
		}
		if start >= 0 {
			add(raw[start:])
		}
	}

	start := 0
	var closing []rune
	for i, r := range title {
		var close rune
		switch r {
		case '(':
			close = ')'
		case '[':
			close = ']'
		case '（':
			close = '）'
		}
		if close != 0 {
			if len(closing) == 0 {
				inline(title[start:i])
				start = i + utf8.RuneLen(r)
			}
			closing = append(closing, close)
		} else if len(closing) > 0 && r == closing[len(closing)-1] {
			closing = closing[:len(closing)-1]
			if len(closing) == 0 {
				group := title[start:i]
				if marker := bracketFeature.FindStringIndex(group); marker != nil {
					add(group[marker[1]:])
				}
				start = i + utf8.RuneLen(r)
			}
		}
	}
	if len(closing) == 0 {
		inline(title[start:])
	}
	return names
}

// WithTitleFeaturedArtist 单独保存从曲名补出的展示署名，避免改变原始标签、发行投票及分组。
// CUE 可继承父文件的 ScanTags；仅复制需要更换署名的那一份。
func (tags *ScanTags) WithTitleFeaturedArtist(title, artist string, evidence []ArtistTagEvidence) *ScanTags {
	credit := titleFeaturedCredit(title, artist, evidence)
	var result ScanTags
	if tags != nil {
		if credit == tags.TitleFeaturedArtist {
			return tags
		}
		result = *tags
	} else if credit == "" {
		return nil
	}
	result.TitleFeaturedArtist = credit
	return &result
}

func titleFeaturedCredit(title, artist string, evidence []ArtistTagEvidence) string {
	if title == "" || artist == "" {
		return ""
	}
	guests := TitleFeaturedArtists(title)
	if len(guests) == 0 {
		return ""
	}
	var tags []ArtistTagEvidence
	for _, e := range evidence {
		if e.Role == "track_artist" {
			tags = append(tags, e)
		}
	}
	if len(tags) == 0 {
		return ""
	}
	// 与曲目展示读取标签的次序一致，保留原有主艺人的位置和连接词。
	slices.SortStableFunc(tags, func(a, b ArtistTagEvidence) int {
		return cmp.Or(cmp.Compare(a.OccurrenceIndex, b.OccurrenceIndex), strings.Compare(a.TagKey, b.TagKey))
	})
	var raw []string
	for _, tag := range tags {
		if !slices.Contains(raw, tag.RawValue) {
			raw = append(raw, tag.RawValue)
		}
	}
	base := strings.TrimSpace(strings.Join(raw, " / "))
	if added := MissingFeaturedArtists(base, guests); len(added) > 0 {
		return base + " feat. " + strings.Join(added, " / ")
	}
	return ""
}

// MissingFeaturedArtists 按扫描口径排除署名中已有的嘉宾，保留曲名给出的顺序。
func MissingFeaturedArtists(artist string, guests []string) []string {
	existing := map[string]bool{}
	for _, name := range CanonicalArtistNames(artist) {
		existing[name] = true
		// 逗号署名内已有的嘉宾不再追加；整个署名仍沿用原有链接。
		for part := range strings.SplitSeq(name, ",") {
			existing[strings.TrimSpace(part)] = true
		}
	}
	var missing []string
	for _, guest := range guests {
		if !existing[guest] {
			missing = append(missing, guest)
		}
	}
	return missing
}
