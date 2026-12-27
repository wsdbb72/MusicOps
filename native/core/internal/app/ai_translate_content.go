package app

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

var (
	// lyricTimestampLine captures one or more leading LRC timestamps such as
	// [00:12.34] or [00:12.340][01:20.00] while leaving the lyric text intact.
	lyricTimestampLine = regexp.MustCompile(`^((?:\s*\[\d{1,2}:\d{2}(?:[.:]\d{1,3})?\])+)(.*)$`)
	lyricMetadataLine  = regexp.MustCompile(`^\s*\[[a-zA-Z]{2,12}:[^\]]*\]\s*$`)
	lyricCreditLine    = regexp.MustCompile(`(?i)^\s*(作曲|作词|编曲|制作人|监制|混音|母带|录音|和声|填词|谱曲|词|曲|lyrics?|composer|composed|written|arranger|arranged|producer|produced|music|music by|arrangement)\s*[:：]`)
)

func letterCounts(text string) (cjk, kana, hangul, latin, other int) {
	for _, r := range text {
		switch {
		case (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) || (r >= 0xF900 && r <= 0xFAFF):
			cjk++
		case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			kana++
		case unicode.Is(unicode.Hangul, r):
			hangul++
		case (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'):
			latin++
		case unicode.IsLetter(r):
			other++
		}
	}
	return
}

// textLooksChinese reports whether text is already a Chinese sentence rather
// than a Japanese/Korean/foreign line that happens to contain kanji.
func textLooksChinese(text string) bool {
	cjk, kana, hangul, latin, other := letterCounts(text)
	if kana >= 3 || hangul >= 3 {
		return false
	}
	if cjk == 0 {
		return false
	}
	return cjk >= 4 && cjk*2 >= latin+other
}

// lyricsNeedsChineseTranslation classifies the whole lyric document. A song
// with any meaningful kana/hangul is never treated as already Chinese.
func lyricsNeedsChineseTranslation(text string) bool {
	cjk, kana, hangul, latin, other := letterCounts(text)
	if kana >= 3 || hangul >= 3 {
		return true
	}
	if cjk >= 8 && cjk*2 >= latin+other {
		return false
	}
	return latin+other >= 5
}

func hasTranslatableLetters(text string) bool {
	cjk, kana, hangul, latin, other := letterCounts(text)
	return cjk+kana+hangul+latin+other >= 2
}

// lyricsAlreadyBilingual recognizes our own output so repeated scrape passes
// do not stack translations. Synced sidecars use Navidrome's supported format:
// the translation is an untimed line directly after the timed original line.
func lyricsAlreadyBilingual(text string) bool {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	timed, untimed := 0, 0
	chineseAfterForeign := 0
	previousForeign := false
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || lyricMetadataLine.MatchString(line) {
			continue
		}
		if m := lyricTimestampLine.FindStringSubmatch(line); m != nil {
			body := strings.TrimSpace(m[2])
			if lrc.ContainsAttribution(body) {
				continue
			}
			timed++
			previousForeign = body != "" && !textLooksChinese(body)
			continue
		}
		if lyricCreditLine.MatchString(line) || lrc.ContainsAttribution(line) {
			continue
		}
		untimed++
		if textLooksChinese(line) {
			if previousForeign {
				chineseAfterForeign++
			}
			previousForeign = false
		} else {
			previousForeign = hasTranslatableLetters(line)
		}
	}
	if timed >= 2 && chineseAfterForeign*2 >= timed {
		return true
	}
	// Unsynced lyrics (no timestamps): compare adjacent lines.
	if timed == 0 {
		return untimed >= 4 && chineseAfterForeign*2 >= untimed
	}
	return false
}

// translateLyricsForScrape appends a Simplified Chinese translation line under
// every foreign lyric line while preserving LRC timestamps and metadata tags.
// It is best-effort: when AI is disabled/unavailable the original lyrics are
// returned unchanged so a scrape never fails because of translation.
func (a *App) translateLyricsForScrape(ctx context.Context, lyrics, artist, album, title string) string {
	return a.translateLyricsForScrapeWithDuration(ctx, lyrics, artist, album, title, 0)
}

// translateLyricsWithAIForScrape 是回退到 AI 模型的翻译路径；输入端已完成
// LrcApi / 网易云现成双语歌词与严格版本校验。
func (a *App) translateLyricsWithAIForScrape(ctx context.Context, lyrics, artist, album, title string) string {
	lyrics = strings.TrimSpace(lyrics)
	normalized := strings.ReplaceAll(lyrics, "\r\n", "\n")
	rawLines := strings.Split(normalized, "\n")
	type candidate struct {
		lineIndex int
		prefix    string
		body      string
	}
	candidates := make([]candidate, 0, len(rawLines))
	for i, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || lyricMetadataLine.MatchString(trimmed) {
			continue
		}
		if m := lyricTimestampLine.FindStringSubmatch(line); m != nil {
			body := strings.TrimSpace(m[2])
			if body == "" || lyricCreditLine.MatchString(body) || lrc.ContainsAttribution(body) || !hasTranslatableLetters(body) {
				continue
			}
			candidates = append(candidates, candidate{lineIndex: i, prefix: m[1], body: body})
			continue
		}
		if lyricCreditLine.MatchString(trimmed) || lrc.ContainsAttribution(trimmed) || !hasTranslatableLetters(trimmed) {
			continue
		}
		candidates = append(candidates, candidate{lineIndex: i, prefix: "", body: trimmed})
	}
	if len(candidates) == 0 {
		return lyrics
	}
	contextText := strings.TrimSpace(strings.TrimSpace(title))
	if strings.TrimSpace(artist) != "" {
		if contextText != "" {
			contextText += " - " + strings.TrimSpace(artist)
		} else {
			contextText = strings.TrimSpace(artist)
		}
	}
	if strings.TrimSpace(album) != "" {
		contextText += "（专辑：" + strings.TrimSpace(album) + "）"
	}
	translated := make(map[int]string, len(candidates))
	// 整份歌词共享一个总预算（2×单次上游超时），避免多 chunk 循环长期占满全局翻译槽位。
	translateSettings, _ := a.loadAISettings()
	translateTimeout := time.Duration(translateSettings.Timeout) * time.Second
	if translateTimeout <= 0 {
		translateTimeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, translateTimeout*2)
	defer cancel()
	// Group lines so each upstream request stays well below the output token
	// budget while avoiding one HTTP call per lyric line. 配合 translateTextsWithAI
	// 的批内去重（副歌去重），绝大多数歌曲 1~2 次请求即可完成整首翻译，同时在总超时
	// 到达时立即停止后续 chunk，不浪费上游槽位。
	const (
		maxLinesPerChunk = 36
		maxRunesPerChunk = 1800
	)
	const lyricTranslateInstruction = "这是歌曲歌词。请逐句忠实翻译成通顺自然的简体中文，保持原意和语气，保留人名、曲名等专有名词；不要解释，不要添加原文没有的内容，只输出译文。"
	anyChunkFailed := false
	for start := 0; start < len(candidates); {
		if ctx.Err() != nil {
			anyChunkFailed = true
			break
		}
		end := start
		runes := 0
		for end < len(candidates) && end-start < maxLinesPerChunk {
			lineRunes := utf8.RuneCountInString(candidates[end].body)
			if end > start && runes+lineRunes > maxRunesPerChunk {
				break
			}
			runes += lineRunes
			end++
		}
		chunk := candidates[start:end]
		texts := make([]string, len(chunk))
		for i, item := range chunk {
			texts[i] = item.body
		}
		results, err := a.translateTextsWithAI(ctx, texts, "zh-CN", contextText, lyricTranslateInstruction)
		if err != nil || len(results) != len(chunk) {
			anyChunkFailed = true
			// 任一分片失败都不能回写半译结果（保留原文待重试）；
			// 遇 429/鉴权/未配置/超时/瞬时失败更应立即中止，不再继续打后续分片。
			if err != nil && (aiTranslateStopError(err) || err.Error() == "AI_NOT_CONFIGURED") || ctx.Err() != nil {
				break
			}
			break
		}
		for i, item := range chunk {
			value := strings.TrimSpace(results[i])
			if value != "" && value != item.body {
				translated[item.lineIndex] = value
			}
		}
		start = end
	}
	if anyChunkFailed || len(translated) == 0 {
		return lyrics
	}
	out := make([]string, 0, len(rawLines)+len(translated))
	for i, line := range rawLines {
		value, ok := translated[i]
		prefix := ""
		body := strings.TrimSpace(line)
		if m := lyricTimestampLine.FindStringSubmatch(line); m != nil {
			prefix = m[1]
			if strings.TrimSpace(m[2]) != "" {
				body = strings.TrimSpace(m[2])
			}
		}
		if !ok {
			out = append(out, line)
			continue
		}
		if prefix != "" {
			// Navidrome 0.64 LRC parser appends an untimed line to the previous
			// timed line's value, which is the portable bilingual format.
			out = append(out, prefix+body, value)
		} else {
			out = append(out, line, value)
		}
	}
	return strings.Join(out, "\n")
}

// translateMetadataText translates one non-Chinese bio/description. It returns
// an empty string when the text is already Chinese or AI is unavailable so
// callers can keep serving the original text.
func (a *App) translateMetadataText(ctx context.Context, text, contextText, instruction string) string {
	text = strings.TrimSpace(text)
	if text == "" || textLooksChinese(text) || !lyricsNeedsChineseTranslation(text) {
		return ""
	}
	if strings.TrimSpace(instruction) == "" {
		instruction = "请忠实翻译为简体中文，保留人名、专辑名、曲名等专有名词，不要添加原文没有的信息，只输出译文。"
	}
	results, err := a.translateTextsWithAI(ctx, []string{text}, "zh-CN", contextText, instruction)
	if err != nil || len(results) == 0 {
		return ""
	}
	return strings.TrimSpace(results[0])
}
