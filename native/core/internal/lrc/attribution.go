package lrc

import (
	"fmt"
	"regexp"
	"strings"
)

// AttributionText is the signature every non-empty lyric document MusicOps
// writes must end with. The "来自:" separator is deliberate: it stays a
// single ASCII colon for stable matching across tag encodings.
const AttributionText = "来自:MusicOps"

// attributionRe strips bracket groups so a line's visible text can be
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
func AppendMusicOpsLyricsAttribution(lyrics string) string {
	if strings.TrimSpace(lyrics) == "" {
		return lyrics
	}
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
			return base + newline + fmt.Sprintf("[%02d:%02d.%02d]", totalSeconds/60, totalSeconds%60, (stampMS%1000)/10) + AttributionText
		}
	}
	return base + newline + AttributionText
}

// TrimAttribution removes a trailing MusicOps attribution line from a lyric
// document — the plain trailing form and the timestamp-stamped form both —
// returning the document unchanged when none is present. It is the inverse of
// AppendMusicOpsLyricsAttribution and lets verbatim checks compare the lyrics
// themselves without the signature.
func TrimAttribution(lyrics string) string {
	newline := "\n"
	if strings.Contains(lyrics, "\r\n") {
		newline = "\r\n"
	}
	trimRight := func(text string) string {
		return strings.TrimRight(text, " \t\v\f\r\n")
	}
	if strings.HasSuffix(lyrics, newline+AttributionText) {
		return trimRight(lyrics[:len(lyrics)-len(newline)-len(AttributionText)])
	}
	if index := strings.LastIndex(lyrics, newline); index >= 0 {
		last := lyrics[index+len(newline):]
		if content := attributionBracketRe.ReplaceAllString(last, " "); strings.TrimSpace(content) == AttributionText {
			return trimRight(lyrics[:index])
		}
	}
	return lyrics
}

// ContainsAttribution reports whether any line of the document carries the
// MusicOps attribution once bracket groups (timestamps, metadata tags) are
// ignored and whitespace is trimmed.
func ContainsAttribution(lyrics string) bool {
	for _, raw := range strings.Split(lyrics, "\n") {
		content := attributionBracketRe.ReplaceAllString(raw, " ")
		if strings.Contains(content, AttributionText) {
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
