package lrc

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/songversion"
)

// LyricsAttributionText is the signature every non-empty lyric document
// MusicOps writes must end with.
const LyricsAttributionText = "- Presented by : MusicOps -"

// AttributionText is kept as an alias of the lyric signature for callers of
// the previous single exported constant.
const AttributionText = LyricsAttributionText

// TextAttributionText is the signature every non-empty album/artist
// description MusicOps writes must end with.
const TextAttributionText = "- Presented by : MusicOps"

// InstrumentalLyricsLine is the fixed first line MusicOps writes for
// instrumental / pure-music tracks, followed by LyricsAttributionText.
const InstrumentalLyricsLine = "纯音乐,敬请欣赏"

// InstrumentalLyricsText is the exact two-line lyric document MusicOps writes
// for instrumental / pure-music tracks.
const InstrumentalLyricsText = InstrumentalLyricsLine + "\n" + LyricsAttributionText

var instrumentalTitleRe = regexp.MustCompile(`(?i)\binstrumental\b|纯音乐|純音樂|器乐|器樂|off[- ]?vocal|伴奏|无人声|無人聲|インスト`)

// instrumentalPlaceholderLineRe matches catalogue placeholder lines that only
// say the track is instrumental/pure music, optionally with 请欣赏 wording.
var instrumentalPlaceholderLineRe = regexp.MustCompile(`(?i)^[\s\p{P}\p{S}]*(?:(?:此歌曲|本歌曲|这首歌|這首歌)?[\s\p{P}\p{S}]*(?:为|為|是)?[\s\p{P}\p{S}]*)?(?:纯音乐|純音樂|器乐|器樂|instrumental|inst\.?|伴奏|off[- ]?vocal)[\s\p{P}\p{S}]*(?:(?:敬请欣赏|敬請欣賞|请欣赏|請欣賞)[\s\p{P}\p{S}]*)?$`)

// IsInstrumentalTitle reports whether a track title identifies an
// instrumental / pure-music recording (Instrumental, 纯音乐, 器乐, 伴奏,
// off vocal and similar version qualifiers).
func IsInstrumentalTitle(title string) bool {
	if strings.TrimSpace(title) == "" {
		return false
	}
	for _, token := range songversion.Tokens(title) {
		if token == "instrumental" {
			return true
		}
	}
	return instrumentalTitleRe.MatchString(title)
}

// IsInstrumentalLyrics reports whether text is exactly the fixed two-line
// instrumental lyric document (ignoring CRLF and surrounding whitespace).
func IsInstrumentalLyrics(text string) bool {
	normalized := strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	return normalized == InstrumentalLyricsText
}

// IsInstrumentalPlaceholderLyrics reports whether every visible line is an
// instrumental placeholder (纯音乐 / Instrumental / 请欣赏 etc.) and optional
// attribution, with no real lyric content.
func IsInstrumentalPlaceholderLyrics(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	sawPlaceholder := false
	for _, raw := range strings.Split(text, "\n") {
		content := strings.TrimSpace(attributionBracketRe.ReplaceAllString(raw, " "))
		if content == "" {
			continue
		}
		if content == LyricsAttributionText || content == TextAttributionText || legacyAttributionLineRe.MatchString(content) {
			continue
		}
		if !instrumentalPlaceholderLineRe.MatchString(content) {
			return false
		}
		sawPlaceholder = true
	}
	return sawPlaceholder
}

// NormalizeLyricsForTrack returns the fixed two-line instrumental lyric
// document for instrumental titles or placeholder-only lyrics, otherwise the
// regular attributed lyrics. It is idempotent.
func NormalizeLyricsForTrack(lyrics, title string) string {
	if IsInstrumentalTitle(title) || IsInstrumentalPlaceholderLyrics(lyrics) {
		return InstrumentalLyricsText
	}
	return AppendMusicOpsLyricsAttribution(lyrics)
}

// legacyAttributionRe matches current and earlier MusicOps signatures
// ("来自:MusicOps"/"来自：MusicOps"/"Present by MusicOps"/
// "- Present by MusicOps -"/"- Present by MusicOps"/"Present by : MusicOps"/
// "Presented by MusicOps" with colon variants), case-insensitively, so
// existing documents are normalized in place instead of duplicated. The
// "present(?:ed)?" form matches "Present" only on a word boundary and never
// double-rewrites an already normal "Presented" signature.
var legacyAttributionRe = regexp.MustCompile(`(?i)(?:来自[ \t]*[:：][ \t]*musicops|(?:-[ \t]*)?\bpresent(?:ed)?\b[ \t]+by[ \t]*(?::[ \t]*)?musicops(?:[ \t]*-)?)`)

// legacyAttributionLineRe matches a line whose visible text is only an
// attribution signature, ignoring surrounding whitespace.
var legacyAttributionLineRe = regexp.MustCompile(`(?i)^(?:来自[ \t]*[:：][ \t]*musicops|(?:-[ \t]*)?\bpresent(?:ed)?\b[ \t]+by[ \t]*(?::[ \t]*)?musicops(?:[ \t]*-)?)$`)

// attributionBracketRe strips bracket groups so a line's visible text can be
// checked for the attribution without confusing a timestamp or metadata
// prefix with lyric content.
var attributionBracketRe = regexp.MustCompile(`\[[^\[\]]*\]`)

// maxAttributionTimestampSeconds caps the appended timestamp: a signature
// stamped at or beyond [99:58] sits against the ceiling some players use,
// where it can be truncated or hidden, so those documents fall back to a
// plain trailing line.
const maxAttributionTimestampSeconds = 99*60 + 58

// AppendMusicOpsLyricsAttribution appends the MusicOps attribution to the
// end of a lyric document:
//
//   - an empty or all-whitespace document is returned unchanged;
//   - a document that already carries the attribution on any line
//     (ignoring timestamp/metadata prefixes and surrounding whitespace)
//     is returned unchanged, so the operation is idempotent;
//   - a timed LRC document gets one more timed line, one second after the
//     last valid timestamp in the text ("[04:12.34]" -> "[04:13.34]"); a
//     stamp that would reach the [99:58] ceiling is replaced by a plain
//     trailing line, and a document without any valid timestamp is
//     appended as plain text too;
//   - plain-text lyrics (no timeline) get the attribution as a trailing
//     line.
//
// The rest of the document is never rewritten: metadata tags ([ti:]/[ar:]/
// [al:]), offset tags, multiple timestamps per line, bilingual text, line
// order and even malformed lines are preserved byte for byte.
// isStandaloneAttributionLine reports whether raw is a standalone MusicOps
// attribution line (ignoring timestamps/metadata brackets and whitespace).
func isStandaloneAttributionLine(raw string) bool {
	content := strings.TrimSpace(attributionBracketRe.ReplaceAllString(raw, " "))
	if content == "" {
		return false
	}
	return content == LyricsAttributionText || content == TextAttributionText || legacyAttributionLineRe.MatchString(content)
}

// collapseTrailingLyricAttributions removes redundant consecutive attribution
// lines at the end of a lyric document, preserving the first of those trailing
// attribution lines (including any timestamp it carries).
func collapseTrailingLyricAttributions(lyrics string) string {
	newline := "\n"
	if strings.Contains(lyrics, "\r\n") {
		newline = "\r\n"
	}
	rawLines := strings.Split(strings.TrimRight(lyrics, " \t\v\f\r\n"), "\n")
	lines := make([]string, len(rawLines))
	for i, ln := range rawLines {
		lines[i] = strings.TrimSuffix(ln, "\r")
	}
	trailingIdx := make([]int, 0, 4)
	i := len(lines) - 1
	for i >= 0 {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			i--
			continue
		}
		if isStandaloneAttributionLine(trimmed) {
			trailingIdx = append(trailingIdx, i)
			i--
			continue
		}
		break
	}
	if len(trailingIdx) < 2 {
		return lyrics
	}
	// trailingIdx is in reverse order; keep lines up through the earliest
	// trailing attribution line so its timestamp (if any) is preserved.
	keepEnd := trailingIdx[len(trailingIdx)-1] + 1
	return strings.Join(lines[:keepEnd], newline)
}

func AppendMusicOpsLyricsAttribution(lyrics string) string {
	if strings.TrimSpace(lyrics) == "" {
		return lyrics
	}
	if IsInstrumentalPlaceholderLyrics(lyrics) {
		return InstrumentalLyricsText
	}
	lyrics = normalizeLegacyLyricAttribution(lyrics)
	lyrics = collapseTrailingLyricAttributions(lyrics)
	if ContainsAttribution(lyrics) {
		return lyrics
	}
	newline := "\n"
	if strings.Contains(lyrics, "\r\n") {
		newline = "\r\n"
	}
	base := strings.TrimRight(lyrics, " \t\v\f\r\n")
	if lastMS, ok := LastTimestampMS(lyrics); ok {
		stampMS := lastMS + 1000
		if stampMS/1000 <= maxAttributionTimestampSeconds {
			totalSeconds := stampMS / 1000
			return base + newline + fmt.Sprintf("[%02d:%02d.%02d]", totalSeconds/60, totalSeconds%60, (stampMS%1000)/10) + LyricsAttributionText
		}
	}
	return base + newline + LyricsAttributionText
}

// normalizeLegacyLyricAttribution rewrites legacy attribution lines to
// LyricsAttributionText while leaving lyric bodies (even those mentioning the
// old signature mid-line) untouched.
func normalizeLegacyLyricAttribution(lyrics string) string {
	return normalizeLegacyAttributionLines(lyrics, LyricsAttributionText)
}

// normalizeLegacyTextAttribution rewrites legacy attribution lines to
// TextAttributionText while leaving description bodies untouched.
func normalizeLegacyTextAttribution(text string) string {
	return normalizeLegacyAttributionLines(text, TextAttributionText)
}

func normalizeLegacyAttributionLines(document, target string) string {
	lines := strings.Split(document, "\n")
	changed := false
	for i, raw := range lines {
		content := strings.TrimSpace(attributionBracketRe.ReplaceAllString(raw, " "))
		if content == "" || !legacyAttributionLineRe.MatchString(content) {
			continue
		}
		rewritten := legacyAttributionRe.ReplaceAllString(raw, target)
		if rewritten == raw {
			continue
		}
		lines[i] = rewritten
		changed = true
	}
	if !changed {
		return document
	}
	return strings.Join(lines, "\n")
}

// StripTextAttribution removes every standalone MusicOps attribution line
// anywhere in a plain description/bio text (both interior and trailing lines,
// including legacy variants), while leaving inline prose mentions untouched.
func StripTextAttribution(text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	rawLines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(rawLines))
	droppedPrev := false
	for _, raw := range rawLines {
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" && isStandaloneAttributionLine(trimmed) {
			droppedPrev = true
			continue
		}
		// Dropping an interior attribution line between blank lines must not
		// leave extra blank lines behind.
		if trimmed == "" && droppedPrev && len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
			continue
		}
		kept = append(kept, raw)
		droppedPrev = false
	}
	return strings.Trim(strings.Join(kept, "\n"), " \t\v\f\r\n")
}

// AppendMusicOpsTextAttribution appends the MusicOps attribution to a plain
// description/bio text. It strips any standalone MusicOps signature lines
// (interior or trailing, including legacy variants) so appending a source note
// or re-signing can never produce duplicate signatures, and leaves empty text
// unchanged.
func AppendMusicOpsTextAttribution(text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	body := StripTextAttribution(text)
	if body == "" {
		return TextAttributionText
	}
	return body + "\n" + TextAttributionText
}

// FoldOffsetPreservingLines folds any [offset:+/-ms] tag into leading
// [mm:ss.xx] timestamps in place and removes the [offset:] tag, while keeping
// all untimed lines (such as bilingual Chinese translations, instrumental
// two-line text and attribution lines) intact.
func FoldOffsetPreservingLines(lyrics string) string {
	if strings.TrimSpace(lyrics) == "" {
		return lyrics
	}
	if !strings.Contains(strings.ToLower(lyrics), "[offset:") {
		return lyrics
	}
	newline := "\n"
	if strings.Contains(lyrics, "\r\n") {
		newline = "\r\n"
	}
	rawLines := strings.Split(lyrics, "\n")
	var offsetMS int64
	hasOffset := false
	for _, raw := range rawLines {
		rest := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		for strings.HasPrefix(rest, "[") {
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				break
			}
			inside := rest[1:end]
			rest = strings.TrimSpace(rest[end+1:])
			if m := offsetRe.FindStringSubmatch(inside); m != nil {
				if v, err := strconv.ParseInt(m[1], 10, 64); err == nil {
					offsetMS = v
					hasOffset = true
				}
			}
		}
	}
	if !hasOffset {
		return lyrics
	}
	out := make([]string, 0, len(rawLines))
	for _, raw := range rawLines {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "[") {
			out = append(out, line)
			continue
		}
		var prefix strings.Builder
		rest := trimmed
		removedOffset := false
		for strings.HasPrefix(rest, "[") {
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				break
			}
			inside := rest[1:end]
			after := rest[end+1:]
			if m := offsetRe.FindStringSubmatch(inside); m != nil {
				if _, err := strconv.ParseInt(m[1], 10, 64); err == nil {
					removedOffset = true
					rest = strings.TrimLeft(after, " \t")
					continue
				}
			}
			if ms, valid, _ := parseTimestamp(inside); valid {
				shifted := ms + offsetMS
				if shifted < 0 {
					shifted = 0
				}
				totalSeconds := shifted / 1000
				fmt.Fprintf(&prefix, "[%02d:%02d.%02d]", totalSeconds/60, totalSeconds%60, (shifted%1000)/10)
				rest = after
				continue
			}
			prefix.WriteString(rest[:end+1])
			rest = after
		}
		rebuilt := prefix.String() + rest
		if removedOffset && strings.TrimSpace(rebuilt) == "" {
			continue
		}
		out = append(out, rebuilt)
	}
	return strings.Join(out, newline)
}

// TrimAttribution removes a trailing MusicOps attribution line from a lyric
// document — the plain trailing form and the timestamp-stamped form both,
// including legacy signatures — returning the document unchanged when none is
// present. It is the inverse of AppendMusicOpsLyricsAttribution and lets
// verbatim checks compare the lyrics themselves without the signature.
func TrimAttribution(lyrics string) string {
	newline := "\n"
	if strings.Contains(lyrics, "\r\n") {
		newline = "\r\n"
	}
	trimRight := func(text string) string {
		return strings.TrimRight(text, " \t\v\f\r\n")
	}
	if strings.HasSuffix(lyrics, newline+LyricsAttributionText) {
		return trimRight(lyrics[:len(lyrics)-len(newline)-len(LyricsAttributionText)])
	}
	if strings.HasSuffix(lyrics, newline+TextAttributionText) {
		return trimRight(lyrics[:len(lyrics)-len(newline)-len(TextAttributionText)])
	}
	if index := strings.LastIndex(lyrics, newline); index >= 0 {
		last := lyrics[index+len(newline):]
		content := strings.TrimSpace(attributionBracketRe.ReplaceAllString(last, " "))
		if content == LyricsAttributionText || content == TextAttributionText || legacyAttributionLineRe.MatchString(content) {
			return trimRight(lyrics[:index])
		}
	}
	return lyrics
}

// ContainsAttribution reports whether any line of the document carries the
// MusicOps attribution once bracket groups (timestamps, metadata tags) are
// ignored and whitespace is trimmed. Legacy signatures also count so they are
// never duplicated.
func ContainsAttribution(lyrics string) bool {
	for _, raw := range strings.Split(lyrics, "\n") {
		content := strings.TrimSpace(attributionBracketRe.ReplaceAllString(raw, " "))
		if content == "" {
			continue
		}
		if content == LyricsAttributionText || content == TextAttributionText || legacyAttributionLineRe.MatchString(content) {
			return true
		}
	}
	return false
}

// LastTimestampMS returns the largest valid [mm:ss.xx] timestamp in the
// document. It scans every bracket of every line, so multi-timestamp lines
// and lines after blank separators are all considered; ok is false when
// the document has no valid timeline.
func LastTimestampMS(lyrics string) (ms int64, ok bool) {
	for _, raw := range strings.Split(lyrics, "\n") {
		rest := strings.TrimSpace(raw)
		for strings.HasPrefix(rest, "[") {
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				break
			}
			inside := rest[1:end]
			rest = strings.TrimSpace(rest[end+1:])
			if value, valid, _ := parseTimestamp(inside); valid && value > ms {
				ms, ok = value, true
			}
		}
	}
	return ms, ok
}
