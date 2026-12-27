// Package reviewmatch compares one expected release with search hits.
// Normalization does not remove edition, compilation, or artist differences.
package reviewmatch

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/songversion"
	"github.com/wsdbb72/MusicOps/native/core/internal/textnorm"
)

// Hit is evidence already present on a candidate. Aliases must come from that record.
// GroupID, Format and Year are the release-identity evidence the record carries:
// the tracker group, the media format (for example FLAC), and the release year.
// A zero value means the record carries no such evidence. GroupID is site-local
// (the same album has different groups on different trackers) and Format is a
// per-torrent property, so neither is compared across sites; they are carried so
// the model cache key and later checks cover them. Year is a property of the
// release itself, so conflicting years veto a merge.
type Hit struct {
	ID      string
	Title   string
	Artists []string
	Aliases []string
	Edition string
	GroupID string
	Format  string
	Year    int
}

// Result is one comparison. Pass is false whenever the evidence is short or conflicting.
type Result struct {
	Pass   bool
	Reason string
}

var (
	editionPatterns = []struct {
		name string
		expr *regexp.Regexp
	}{
		{"live", regexp.MustCompile(`(?i)\blive\b|现场|現場|演唱会|演唱會`)},
		{"remix", regexp.MustCompile(`(?i)\bremix(?:ed)?\b|混音`)},
		{"instrumental", regexp.MustCompile(`(?i)\binstrumental\b|伴奏`)},
		{"karaoke", regexp.MustCompile(`(?i)\bkaraoke\b|卡拉`)},
		{"rerecord", regexp.MustCompile(`(?i)\bre[- ]?record(?:ed|ing)\b|重录|重錄`)},
	}
	compilation     = regexp.MustCompile(`(?i)(?:\bcompilation\b|\bvarious artists\b|^va$)|合辑|精选|群星`)
	specialEdition  = regexp.MustCompile(`(?i)deluxe|expanded|anniversary|remaster(?:ed)?|bonus|special edition|japan(?:ese)? edition|豪华|周年|重制|加曲|日本版|限定版`)
	bracketed       = regexp.MustCompile(`\([^)]*\)|\[[^]]*\]|（[^）]*）`)
	trailingSpecial = regexp.MustCompile(`(?i)(?:\s*[-–:]?\s*(?:\d{4}\s*)?(?:deluxe|expanded|anniversary|remaster(?:ed)?|bonus|special edition|japan(?:ese)? edition|豪华|周年|重制|加曲|日本版|限定版)(?:\s+(?:edition|version|\d{4}))*)+\s*$`)
	openCDTail      = regexp.MustCompile(`(?i)^(?:\(?\d{4}\)?|\[?(?:flac|alac|mp3|wav|24\s*bit|16\s*bit)\b)`)
)

// Compare decides whether the hit is the expected release.
// Deluxe, remaster and anniversary wording is removed before the title
// comparison, matching the 0.4.31 edition base. Live, remix, instrumental,
// karaoke and re-recordings still have to be the same on both sides.
func Compare(expectedTitle, expectedArtist string, hit Hit) Result {
	return CompareSource("", expectedTitle, expectedArtist, hit)
}

// CompareSource is Compare plus the open.cd title form "艺人 - 专辑",
// optionally followed by a year or a format mark. That cover applies only
// when source is open.cd and there is one expected artist.
func CompareSource(source, expectedTitle, expectedArtist string, hit Hit) Result {
	expectedFold := fold(expectedTitle)
	hitFold := fold(hit.Title)
	if strings.TrimSpace(expectedTitle) == "" || strings.TrimSpace(hit.Title) == "" || expectedFold == "" || hitFold == "" {
		return Result{Reason: "missing_title"}
	}
	// 仅拒绝候选种子本身为合辑/群星/精选的条目；网易云等来源常将单曲错归到合辑或精选集，
	// 不应因 expectedFold 含合辑字样就误杀 PT 站上的正规原专辑。
	if compilation.MatchString(hitFold + " " + fold(hit.Edition) + " " + fold(strings.Join(hit.Artists, " "))) {
		return Result{Reason: "compilation"}
	}
	if editionKey(expectedTitle, "") != editionKey(hit.Title, hit.Edition) {
		return Result{Reason: "edition"}
	}
	prefix := source == "open.cd" && openCDTitle(expectedArtist, expectedTitle, hit.Title)
	expectedBase := albumBase(expectedTitle)
	sameBase := expectedBase != "" && albumBase(hit.Title) == expectedBase
	titleOK := prefix || hitFold == expectedFold || sameBase || creditAliasMatches(expectedFold, hitFold)
	if !titleOK {
		for _, alias := range hit.Aliases {
			aliasFold := fold(alias)
			if aliasFold == "" {
				continue
			}
			if aliasFold == expectedFold || (expectedBase != "" && albumBase(alias) == expectedBase) {
				titleOK = true
				break
			}
		}
	}
	if !titleOK {
		return Result{Reason: "title"}
	}
	if !prefix && !artistsAgree(expectedArtist, hit.Artists) {
		return Result{Reason: "artist"}
	}
	if titleOK && hitFold != expectedFold {
		if prefix {
			return Result{Pass: true, Reason: "open_cd_prefix"}
		}
		if expectedBase != "" && albumBase(hit.Title) == expectedBase {
			return Result{Pass: true, Reason: "edition_base"}
		}
		return Result{Pass: true, Reason: "alias"}
	}
	return Result{Pass: true, Reason: "title"}
}

// Same reports whether two hits that already matched the expectation are one release.
// Title, edition and artist must agree, and release-year evidence must not
// conflict: different release years veto the merge. GroupID is site-local and
// Format is a per-torrent property, so neither vetoes a cross-site merge; they
// are carried on the hit so the model cache key covers them.
func Same(left, right Hit) bool {
	leftFold := fold(left.Title)
	rightFold := fold(right.Title)
	if leftFold == "" || rightFold == "" || leftFold != rightFold || editionKey(left.Title, left.Edition) != editionKey(right.Title, right.Edition) {
		return false
	}
	if left.Year != 0 && right.Year != 0 && left.Year != right.Year {
		return false
	}
	return artistKey(left.Artists) == artistKey(right.Artists)
}

func artistsAgree(expected string, observed []string) bool {
	wanted := artistKey([]string{expected})
	// A caller who did not name an artist is not asking for an artist check.
	// A named artist with no artist on the hit is missing evidence, not a match.
	if wanted == "" {
		return true
	}
	if len(observed) == 0 {
		return false
	}
	for _, name := range observed {
		if fold(name) == wanted || creditAliasMatches(wanted, fold(name)) || artistnorm.Same(expected, name) {
			return true
		}
	}
	// Structured tracker credits can list each collaborator separately.
	// Split only spaced separators so a name such as AC/DC stays intact.
	parts := strings.Split(strings.ReplaceAll(wanted, " & ", " / "), " / ")
	if len(parts) < 2 || len(observed) < len(parts) {
		return false
	}
	used := make(map[int]bool, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return false
		}
		matched := false
		for i, name := range observed {
			actual := fold(name)
			if !used[i] && (actual == part || creditAliasMatches(part, actual) || artistnorm.Same(part, name)) {
				used[i], matched = true, true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// A bilingual credit sometimes spells one artist or title as "中文 (Latin)"
// or "Latin (中文)". Accept an exact half of that two-script credit in either direction.
func creditAliasMatches(expected, observed string) bool {
	return singleCreditAliasMatches(expected, observed) || singleCreditAliasMatches(observed, expected)
}

func singleCreditAliasMatches(single, bilingual string) bool {
	main, alias, found := strings.Cut(bilingual, "(")
	if !found || !strings.HasSuffix(alias, ")") || strings.ContainsAny(alias[:len(alias)-1], "()") {
		return false
	}
	main = strings.TrimSpace(main)
	alias = strings.TrimSpace(strings.TrimSuffix(alias, ")"))
	if main == "" || alias == "" {
		return false
	}
	isHan := func(text string) bool {
		return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) })
	}
	isLatin := func(text string) bool {
		return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Latin, r) }) &&
			!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) })
	}
	if !(isHan(main) && isLatin(alias) || isLatin(main) && isHan(alias)) {
		return false
	}
	return single == main || single == alias
}

func editionKey(title, edition string) string {
	raw := strings.TrimSpace(title + " " + edition)
	stripped := songversion.StripPromoAnnotations(raw)
	text := fold(stripped)
	seen := map[string]bool{}
	var names []string
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	for _, item := range editionPatterns {
		if item.expr.MatchString(text) {
			add(item.name)
		}
	}
	// 统一复用 songversion.TokensForStreaming（先剥离明确宣发括号并忽略 remaster），
	// 避免网易云影视剧“中文主题曲”括号被误算成 lang-zh 拒绝 PT 原版。
	for _, token := range songversion.TokensForStreaming(raw) {
		add(token)
	}
	sort.Strings(names)
	return strings.Join(names, "+")
}

func artistKey(names []string) string {
	seen := map[string]bool{}
	var keys []string
	for _, name := range names {
		text := fold(name)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		keys = append(keys, text)
	}
	sort.Strings(keys)
	return strings.Join(keys, "\n")
}

func albumBase(title string) string {
	text := fold(title)
	text = bracketed.ReplaceAllStringFunc(text, func(part string) string {
		if specialEdition.MatchString(part) {
			return ""
		}
		return part
	})
	text = trailingSpecial.ReplaceAllString(text, "")
	text = strings.Trim(text, " -:–")
	return strings.Join(strings.Fields(text), " ")
}

var openCDLeadingYear = regexp.MustCompile(`^\[\d{4}\]\s*`)

func openCDTitle(artist, album, observed string) bool {
	artist = fold(artist)
	album = fold(album)
	observed = fold(observed)
	observed = openCDLeadingYear.ReplaceAllString(observed, "")
	if artist == "" || album == "" {
		return false
	}
	candidates := []string{artist}
	if parts := strings.Split(strings.ReplaceAll(artist, " & ", " / "), " / "); len(parts) > 1 {
		if first := strings.TrimSpace(parts[0]); first != "" {
			candidates = append(candidates, first)
		}
	}
	if latin := fold(artistnorm.LatinAlias(artist)); latin != "" {
		candidates = append(candidates, latin)
	}
	if canonical := fold(artistnorm.Canonical(artist)); canonical != "" {
		candidates = append(candidates, canonical)
	}
	for _, a := range candidates {
		prefix := a + " - " + album
		if !strings.HasPrefix(observed, prefix) {
			continue
		}
		tail := strings.TrimSpace(observed[len(prefix):])
		if tail == "" || openCDTail.MatchString(tail) {
			return true
		}
	}
	return false
}

func fold(value string) string {
	if !utf8.ValidString(value) {
		return ""
	}
	return textnorm.Fold(value)
}
