package app

// 在调用 AI 翻译之前，先尝试从已配置的 LrcApi 与网易云（tlyric 双语歌词）
// 获取现成的中文翻译。任何现成译文都必须通过严格的版本校验（歌名/歌手归一化、
// 时长容差、版本修饰词一致、远端原词与本地歌词的时间轴/文本相似度），否则一律
// 拒绝并回退到原有 AI 翻译流程，避免 Live / Remix / Acoustic / TV Size /
// Instrumental / 翻唱等不同录音串版。

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

const (
	lyricsTranslationDurationToleranceMS int64 = 3000
	lyricsPretranslationTimeout                = 12 * time.Second
)

var lyricAnyTimestampRe = regexp.MustCompile(`\[(\d{1,2}):(\d{2})(?:[.:](\d{1,3}))?\]`)

type lyricTimedEntry struct {
	MS   int64
	Text string
}

type translatedLyricLine struct {
	MS        int64
	Text      string
	OrigIndex int
}

// translateLyricsForScrapeWithDuration 在 AI 翻译前优先复用 LrcApi / 网易云
// 现成的双语歌词；durationMS 为本地曲目时长（未知可传 0，但仍会做原词时间轴校验）。
func (a *App) translateLyricsForScrapeWithDuration(ctx context.Context, lyrics, artist, album, title string, durationMS int64) string {
	lyrics = strings.TrimSpace(lyrics)
	if lyrics == "" || !lyricsNeedsChineseTranslation(lyrics) || lyricsAlreadyBilingual(lyrics) {
		return lyrics
	}
	if lrc.IsInstrumentalTitle(title) || lrc.IsInstrumentalLyrics(lyrics) || lrc.IsInstrumentalPlaceholderLyrics(lyrics) {
		return lyrics
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if translated, ok := a.lookupPreTranslatedLyrics(ctx, lyrics, artist, album, title, durationMS); ok {
		return translated
	}
	return a.translateLyricsWithAIForScrape(ctx, lyrics, artist, album, title)
}

func (a *App) lookupPreTranslatedLyrics(ctx context.Context, localLyrics, artist, album, title string, durationMS int64) (string, bool) {
	if strings.TrimSpace(title) == "" || strings.TrimSpace(artist) == "" {
		return "", false
	}
	lookupCtx, cancel := context.WithTimeout(ctx, lyricsPretranslationTimeout)
	defer cancel()
	if translated, ok := a.lookupLrcAPITranslatedLyrics(lookupCtx, localLyrics, artist, album, title, durationMS); ok {
		return translated, true
	}
	if lookupCtx.Err() != nil {
		return "", false
	}
	if translated, ok := a.lookupNeteaseTranslatedLyrics(lookupCtx, localLyrics, artist, album, title, durationMS); ok {
		return translated, true
	}
	return "", false
}

func absoluteMS(value int64) int64 {
	if value < 0 {
		return -value
	}
	return value
}

func lyricsTitleMatch(expectedTitle, candidateTitle string) bool {
	want := foldTagText(expectedTitle)
	got := foldTagText(candidateTitle)
	if want == "" || got == "" || want != got {
		return false
	}
	return !streamVersionConflict(expectedTitle, candidateTitle)
}

func lyricsAlbumVersionMatch(expectedTitle, candidateAlbum string) bool {
	if strings.TrimSpace(candidateAlbum) == "" {
		return true
	}
	return !streamAlbumVersionConflict(expectedTitle, candidateAlbum)
}

func lyricsArtistsMatch(expectedArtist string, candidates []string) bool {
	cleaned := make([]string, 0, len(candidates))
	for _, name := range candidates {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) == 0 {
		return false
	}
	return streamCatalogArtistsMatch(expectedArtist, strings.Join(cleaned, " / "))
}

func lyricsDurationMatches(targetDurationMS, candidateDurationMS int64) bool {
	if targetDurationMS > 0 && candidateDurationMS > 0 {
		return absoluteMS(targetDurationMS-candidateDurationMS) <= lyricsTranslationDurationToleranceMS
	}
	return true
}

func lyricLineLooksChineseTranslation(text string) bool {
	cjk, kana, hangul, latin, other := letterCounts(text)
	if cjk == 0 || kana > 0 || hangul > 0 {
		return false
	}
	return cjk*2 >= latin+other
}

func normalizeLyricMatchText(text string) string {
	folded := foldTagText(text)
	var b strings.Builder
	for _, r := range folded {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func lyricLineSimilarity(left, right string) float64 {
	a := []rune(normalizeLyricMatchText(left))
	b := []rune(normalizeLyricMatchText(right))
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if string(a) == string(b) {
		return 1
	}
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				cur[j] = prev[j-1] + 1
			} else if prev[j] > cur[j-1] {
				cur[j] = prev[j]
			} else {
				cur[j] = cur[j-1]
			}
		}
		copy(prev, cur)
		for j := range cur {
			cur[j] = 0
		}
	}
	return float64(prev[len(b)]) / float64(maxLen)
}

func parseLyricTimestampMS(inside string) (int64, bool) {
	parts := strings.SplitN(inside, ":", 2)
	if len(parts) != 2 {
		return 0, false
	}
	minutes, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, false
	}
	rest := parts[1]
	fraction := ""
	if idx := strings.IndexAny(rest, ".:"); idx >= 0 {
		fraction = rest[idx+1:]
		rest = rest[:idx]
	}
	seconds, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return 0, false
	}
	ms := (minutes*60 + seconds) * 1000
	if fraction != "" {
		for len(fraction) < 3 {
			fraction += "0"
		}
		if len(fraction) > 3 {
			fraction = fraction[:3]
		}
		fracMS, err := strconv.ParseInt(fraction, 10, 64)
		if err != nil {
			return 0, false
		}
		ms += fracMS
	}
	return ms, true
}

func parseTimedLyricEntries(text string) []lyricTimedEntry {
	out := []lyricTimedEntry{}
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || lyricMetadataLine.MatchString(trimmed) {
			continue
		}
		match := lyricTimestampLine.FindStringSubmatch(trimmed)
		if match == nil {
			continue
		}
		body := strings.TrimSpace(match[2])
		if body == "" || lyricCreditLine.MatchString(body) || lrc.ContainsAttribution(body) || !hasTranslatableLetters(body) {
			continue
		}
		stamps := lyricAnyTimestampRe.FindAllStringSubmatch(match[1], -1)
		for _, stamp := range stamps {
			ms, ok := parseLyricTimestampMS(lyricStampValue(stamp))
			if ok {
				out = append(out, lyricTimedEntry{MS: ms, Text: body})
			}
		}
	}
	return out
}

func lyricStampValue(stamp []string) string {
	if len(stamp) < 3 {
		return ""
	}
	value := stamp[1] + ":" + stamp[2]
	if len(stamp) > 3 && stamp[3] != "" {
		value += "." + stamp[3]
	}
	return value
}

func parsePlainLyricLines(text string) []string {
	out := []string{}
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || lyricMetadataLine.MatchString(trimmed) {
			continue
		}
		if m := lyricTimestampLine.FindStringSubmatch(trimmed); m != nil {
			trimmed = strings.TrimSpace(m[2])
		}
		if trimmed == "" || lyricCreditLine.MatchString(trimmed) || lrc.ContainsAttribution(trimmed) || !hasTranslatableLetters(trimmed) {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

func lyricLinesCoverage(local, remote []string) float64 {
	if len(local) == 0 || len(remote) == 0 {
		return 0
	}
	used := make([]bool, len(remote))
	matched := 0
	for _, line := range local {
		bestIdx := -1
		bestSim := 0.0
		for j, candidate := range remote {
			if used[j] {
				continue
			}
			sim := lyricLineSimilarity(line, candidate)
			if sim > bestSim {
				bestSim = sim
				bestIdx = j
			}
		}
		if bestIdx >= 0 && bestSim >= 0.8 {
			used[bestIdx] = true
			matched++
		}
	}
	return float64(matched) / float64(len(local))
}

func validateRemoteOriginalLyrics(localLyrics, remoteOriginal string) bool {
	localTimed := parseTimedLyricEntries(localLyrics)
	remoteTimed := parseTimedLyricEntries(remoteOriginal)
	if len(localTimed) >= 2 && len(remoteTimed) >= 2 {
		if absoluteMS(localTimed[len(localTimed)-1].MS-remoteTimed[len(remoteTimed)-1].MS) > 5000 {
			return false
		}
		if absoluteMS(localTimed[0].MS-remoteTimed[0].MS) > 5000 {
			return false
		}
		used := make([]bool, len(remoteTimed))
		matched := 0
		for _, localLine := range localTimed {
			bestIdx := -1
			bestScore := -1.0
			for j, remoteLine := range remoteTimed {
				if used[j] {
					continue
				}
				if absoluteMS(localLine.MS-remoteLine.MS) > 2500 {
					continue
				}
				sim := lyricLineSimilarity(localLine.Text, remoteLine.Text)
				if sim < 0.8 {
					continue
				}
				score := sim - float64(absoluteMS(localLine.MS-remoteLine.MS))/1e6
				if score > bestScore {
					bestScore = score
					bestIdx = j
				}
			}
			if bestIdx >= 0 {
				used[bestIdx] = true
				matched++
			}
		}
		required := 2
		if len(localTimed) < required {
			required = len(localTimed)
		}
		return matched >= required && float64(matched) >= float64(len(localTimed))*0.6
	}
	localLines := parsePlainLyricLines(localLyrics)
	remoteLines := parsePlainLyricLines(remoteOriginal)
	if len(localLines) == 0 || len(remoteLines) == 0 {
		return false
	}
	return lyricLinesCoverage(localLines, remoteLines) >= 0.7
}

func validChineseTranslations(translations []translatedLyricLine, originalLines []lyricTimedEntry) bool {
	valid := 0
	cjkTotal := 0
	seen := map[string]bool{}
	for _, tr := range translations {
		text := strings.TrimSpace(tr.Text)
		if text == "" || !lyricLineLooksChineseTranslation(text) {
			continue
		}
		key := normalizeLyricMatchText(text)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		valid++
		for _, r := range text {
			if unicode.Is(unicode.Han, r) {
				cjkTotal++
			}
		}
	}
	if valid == 0 || cjkTotal < 4 {
		return false
	}
	// 译文不能只是原词的逐字重复（例如中日同形歌词被误判为翻译）。
	distinct := false
	for _, tr := range translations {
		key := normalizeLyricMatchText(tr.Text)
		if key == "" || !lyricLineLooksChineseTranslation(tr.Text) {
			continue
		}
		sameAsOriginal := false
		for _, orig := range originalLines {
			if key == normalizeLyricMatchText(orig.Text) {
				sameAsOriginal = true
				break
			}
		}
		if !sameAsOriginal {
			distinct = true
			break
		}
	}
	return distinct
}

// splitBilingualCandidate 从 LrcApi 返回的歌词中识别“原文 + 中文译文”双语格式：
// 支持译文紧随原文的无时间轴行（MusicOps/Navidrome 格式）以及同时间戳成对行。
func splitBilingualCandidate(text string) (string, []translatedLyricLine, bool) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	original := []lyricTimedEntry{}
	translations := []translatedLyricLine{}
	pendingOriginal := -1
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || lyricMetadataLine.MatchString(trimmed) {
			continue
		}
		if match := lyricTimestampLine.FindStringSubmatch(trimmed); match != nil {
			body := strings.TrimSpace(match[2])
			if body == "" || lyricCreditLine.MatchString(body) || lrc.ContainsAttribution(body) || !hasTranslatableLetters(body) {
				continue
			}
			ms := int64(0)
			if stamp := lyricAnyTimestampRe.FindStringSubmatch(match[1]); stamp != nil {
				ms, _ = parseLyricTimestampMS(lyricStampValue(stamp))
			}
			// 同时间戳的原文/译文成对出现。
			if lyricLineLooksChineseTranslation(body) && len(original) > 0 && pendingOriginal == len(original)-1 &&
				absoluteMS(ms-original[pendingOriginal].MS) <= 150 && !lyricLineLooksChineseTranslation(original[pendingOriginal].Text) {
				translations = append(translations, translatedLyricLine{MS: original[pendingOriginal].MS, Text: body, OrigIndex: pendingOriginal})
				continue
			}
			original = append(original, lyricTimedEntry{MS: ms, Text: body})
			pendingOriginal = len(original) - 1
			continue
		}
		if lyricCreditLine.MatchString(trimmed) || lrc.ContainsAttribution(trimmed) || !hasTranslatableLetters(trimmed) {
			continue
		}
		if lyricLineLooksChineseTranslation(trimmed) && pendingOriginal >= 0 {
			translations = append(translations, translatedLyricLine{MS: original[pendingOriginal].MS, Text: trimmed, OrigIndex: pendingOriginal})
		}
	}
	if len(original) == 0 || len(translations) == 0 {
		return "", nil, false
	}
	formatted := make([]lrc.Line, 0, len(original))
	for _, entry := range original {
		formatted = append(formatted, lrc.Line{TimeMS: entry.MS, Text: entry.Text})
	}
	return strings.TrimSpace(lrc.Format(formatted)), translations, true
}

func assignTranslationIndices(translations []translatedLyricLine, remoteOriginal []lyricTimedEntry) []translatedLyricLine {
	out := make([]translatedLyricLine, 0, len(translations))
	for i, tr := range translations {
		idx := tr.OrigIndex
		if idx < 0 || idx >= len(remoteOriginal) {
			idx = -1
			if len(remoteOriginal) > 0 {
				bestDiff := int64(1500)
				for j, orig := range remoteOriginal {
					if tr.MS >= 0 && orig.MS >= 0 {
						diff := absoluteMS(tr.MS - orig.MS)
						if diff <= bestDiff {
							bestDiff = diff
							idx = j
						}
					}
				}
			}
			if idx < 0 && len(translations) == len(remoteOriginal) && i < len(remoteOriginal) {
				idx = i
			}
		}
		if idx >= 0 && idx < len(remoteOriginal) {
			tr.OrigIndex = idx
			out = append(out, tr)
		}
	}
	return out
}

func matchLocalToRemoteIndex(local lyricTimedEntry, remote []lyricTimedEntry, used []bool) int {
	bestIdx := -1
	bestSim := 0.0
	for j, remoteLine := range remote {
		if used[j] {
			continue
		}
		sim := lyricLineSimilarity(local.Text, remoteLine.Text)
		if sim < 0.8 {
			continue
		}
		if local.MS >= 0 && remoteLine.MS >= 0 && absoluteMS(local.MS-remoteLine.MS) > 3000 {
			continue
		}
		// 精确文本优先于近似文本，再按时间接近程度排序。
		deltaPenalty := 0.0
		if local.MS >= 0 && remoteLine.MS >= 0 {
			deltaPenalty = float64(absoluteMS(local.MS-remoteLine.MS)) / 1000
		}
		score := sim*1000 - deltaPenalty
		if score > bestSim {
			bestSim = score
			bestIdx = j
		}
	}
	return bestIdx
}

// mergeLyricsWithTranslations 以本地歌词时间轴为准，把远端译文按匹配到的原文行
// 逐行插入为无时间轴续行（保持与现有 Navidrome/MusicOps 双语格式一致），并保留
// 统一署名。
func mergeLyricsWithTranslations(localLyrics, remoteOriginal string, translations []translatedLyricLine, title string) (string, bool) {
	localTimed := parseTimedLyricEntries(localLyrics)
	remoteTimed := parseTimedLyricEntries(remoteOriginal)
	if len(localTimed) > 0 && len(remoteTimed) > 0 {
		translations = assignTranslationIndices(translations, remoteTimed)
		if len(translations) == 0 {
			return "", false
		}
		byRemote := map[int]string{}
		for _, tr := range translations {
			if text := strings.TrimSpace(tr.Text); text != "" && lyricLineLooksChineseTranslation(text) {
				byRemote[tr.OrigIndex] = text
			}
		}
		if len(byRemote) == 0 {
			return "", false
		}
		used := make([]bool, len(remoteTimed))
		rawLines := strings.Split(strings.ReplaceAll(strings.TrimSpace(localLyrics), "\r\n", "\n"), "\n")
		out := make([]string, 0, len(rawLines)*2)
		added := 0
		for _, raw := range rawLines {
			out = append(out, raw)
			trimmed := strings.TrimSpace(raw)
			match := lyricTimestampLine.FindStringSubmatch(trimmed)
			if match == nil {
				continue
			}
			body := strings.TrimSpace(match[2])
			if body == "" || lyricCreditLine.MatchString(body) || lrc.ContainsAttribution(body) || !hasTranslatableLetters(body) {
				continue
			}
			ms := int64(0)
			if stamp := lyricAnyTimestampRe.FindStringSubmatch(match[1]); stamp != nil {
				ms, _ = parseLyricTimestampMS(lyricStampValue(stamp))
			}
			idx := matchLocalToRemoteIndex(lyricTimedEntry{MS: ms, Text: body}, remoteTimed, used)
			if idx < 0 {
				continue
			}
			used[idx] = true
			translated, ok := byRemote[idx]
			if !ok || normalizeLyricMatchText(translated) == normalizeLyricMatchText(body) {
				continue
			}
			out = append(out, translated)
			added++
		}
		if added == 0 {
			return "", false
		}
		return lrc.NormalizeLyricsForTrack(strings.Join(out, "\n"), title), true
	}

	// 无时间轴歌词：按原词行顺序对齐，译文逐行插入。
	localPlain := parsePlainLyricLines(localLyrics)
	remotePlain := parsePlainLyricLines(remoteOriginal)
	if len(localPlain) == 0 || len(remotePlain) == 0 || len(translations) == 0 {
		return "", false
	}
	// 将无时间轴译文转换为有索引映射。
	indexed := make([]translatedLyricLine, 0, len(translations))
	remoteEntries := make([]lyricTimedEntry, len(remotePlain))
	for i, line := range remotePlain {
		remoteEntries[i] = lyricTimedEntry{MS: -1, Text: line}
	}
	indexed = assignTranslationIndices(translations, remoteEntries)
	byRemote := map[int]string{}
	for _, tr := range indexed {
		if text := strings.TrimSpace(tr.Text); text != "" && lyricLineLooksChineseTranslation(text) {
			byRemote[tr.OrigIndex] = text
		}
	}
	if len(byRemote) == 0 {
		return "", false
	}
	used := make([]bool, len(remoteEntries))
	rawLines := strings.Split(strings.ReplaceAll(strings.TrimSpace(localLyrics), "\r\n", "\n"), "\n")
	out := make([]string, 0, len(rawLines)*2)
	added := 0
	for _, raw := range rawLines {
		out = append(out, raw)
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || lyricMetadataLine.MatchString(trimmed) || lyricCreditLine.MatchString(trimmed) ||
			lrc.ContainsAttribution(trimmed) || !hasTranslatableLetters(trimmed) {
			continue
		}
		if match := lyricTimestampLine.FindStringSubmatch(trimmed); match != nil {
			trimmed = strings.TrimSpace(match[2])
		}
		idx := matchLocalToRemoteIndex(lyricTimedEntry{MS: -1, Text: trimmed}, remoteEntries, used)
		if idx < 0 {
			continue
		}
		used[idx] = true
		translated, ok := byRemote[idx]
		if !ok || normalizeLyricMatchText(translated) == normalizeLyricMatchText(trimmed) {
			continue
		}
		out = append(out, translated)
		added++
	}
	if added == 0 {
		return "", false
	}
	return lrc.NormalizeLyricsForTrack(strings.Join(out, "\n"), title), true
}

func (a *App) lookupLrcAPITranslatedLyrics(ctx context.Context, localLyrics, artist, album, title string, durationMS int64) (string, bool) {
	settings, err := a.loadLyricsSettings()
	if err != nil {
		return "", false
	}
	base, ok := savedLyricsBase(settings)
	if !ok || strings.TrimSpace(settings.CandidatesPath) == "" {
		return "", false
	}
	header, value := a.lyricsAuth(settings)
	target := artworkTarget{URL: base + settings.CandidatesPath, Header: header, Value: value}
	query := url.Values{"title": {strings.TrimSpace(title)}, "artist": {strings.TrimSpace(artist)}}
	if strings.TrimSpace(album) != "" {
		query.Set("album", strings.TrimSpace(album))
	}
	body, found, err := artworkGET(ctx, target, query)
	if err != nil || !found {
		return "", false
	}
	var candidates []lyricCandidate
	if err := json.Unmarshal(body, &candidates); err != nil {
		return "", false
	}
	checked := 0
	for _, candidate := range candidates {
		if checked >= 8 {
			break
		}
		if strings.TrimSpace(candidate.Title) == "" {
			continue
		}
		if !lyricsTitleMatch(title, candidate.Title) {
			continue
		}
		if !lyricsAlbumVersionMatch(title, candidate.Album) {
			continue
		}
		if !lyricsArtistsMatch(artist, candidate.candidateArtists()) {
			continue
		}
		if !lyricsDurationMatches(durationMS, candidateDurationMS(candidate)) {
			continue
		}
		checked++
		text := candidate.lyricText()
		if strings.TrimSpace(text) == "" {
			continue
		}
		remoteOriginal, translations, ok := splitBilingualCandidate(text)
		if !ok || !validateRemoteOriginalLyrics(localLyrics, remoteOriginal) {
			continue
		}
		originalEntries := parseTimedLyricEntries(remoteOriginal)
		if !validChineseTranslations(translations, originalEntries) {
			continue
		}
		if merged, ok := mergeLyricsWithTranslations(localLyrics, remoteOriginal, translations, title); ok {
			return merged, true
		}
	}
	return "", false
}

func candidateDurationMS(candidate lyricCandidate) int64 {
	if candidate.DurationMS > 0 {
		return candidate.DurationMS
	}
	if candidate.Duration > 0 {
		if candidate.Duration < 1000 {
			return int64(candidate.Duration*1000 + 0.5)
		}
		return int64(candidate.Duration + 0.5)
	}
	return 0
}

type neteaseLyricPayload struct {
	Code int `json:"code"`
	LRC  struct {
		Lyric string `json:"lyric"`
	} `json:"lrc"`
	TLyric struct {
		Lyric string `json:"lyric"`
	} `json:"tlyric"`
}

func decodeNeteaseLyrics(body []byte) (string, string, error) {
	var payload neteaseLyricPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", "", errNeteaseUnexpectedJSON
	}
	if payload.Code != 0 && payload.Code != 200 {
		return "", "", errors.New("netease lyric unavailable")
	}
	return strings.TrimSpace(payload.LRC.Lyric), strings.TrimSpace(payload.TLyric.Lyric), nil
}

func (a *App) fetchNeteaseLyrics(ctx context.Context, id int64) (string, string, error) {
	if id <= 0 {
		return "", "", errors.New("invalid netease song id")
	}
	endpoint, err := url.Parse(a.neteaseBase() + "/api/song/lyric")
	if err != nil {
		return "", "", err
	}
	values := endpoint.Query()
	values.Set("id", strconv.FormatInt(id, 10))
	values.Set("lv", "1")
	values.Set("kv", "1")
	values.Set("tv", "-1")
	values.Set("rv", "-1")
	endpoint.RawQuery = values.Encode()
	cookie := a.neteaseCookie()
	var firstErr error
	if body, err := a.neteaseGet(ctx, endpoint.String(), cookie); err == nil {
		if lrcText, tlyric, decodeErr := decodeNeteaseLyrics(body); decodeErr == nil {
			return lrcText, tlyric, nil
		} else {
			firstErr = decodeErr
		}
	} else {
		firstErr = err
	}
	if ctx.Err() != nil {
		return "", "", firstErr
	}
	if body, respCookies, err := a.neteaseWeapiPost(ctx, "/song/lyric", map[string]any{
		"id": id, "lv": -1, "kv": -1, "tv": -1, "rv": -1,
	}, cookie); err == nil {
		if len(respCookies) > 0 {
			a.mergeNeteaseSetCookies(respCookies)
		}
		if lrcText, tlyric, decodeErr := decodeNeteaseLyrics(body); decodeErr == nil {
			return lrcText, tlyric, nil
		} else if firstErr == nil {
			firstErr = decodeErr
		}
	} else if firstErr == nil {
		firstErr = err
	}
	if firstErr == nil {
		firstErr = errors.New("netease lyric unavailable")
	}
	return "", "", firstErr
}

func (a *App) lookupNeteaseTranslatedLyrics(ctx context.Context, localLyrics, artist, album, title string, durationMS int64) (string, bool) {
	query := strings.TrimSpace(strings.TrimSpace(artist) + " " + strings.TrimSpace(title))
	if query == "" {
		return "", false
	}
	_, items, err := a.neteaseSearchSongs(ctx, query, 10)
	if err != nil || len(items) == 0 {
		return "", false
	}
	checked := 0
	for _, item := range items {
		if checked >= 4 {
			break
		}
		if item.ID <= 0 || strings.TrimSpace(item.Name) == "" {
			continue
		}
		if !lyricsTitleMatch(title, item.Name) {
			continue
		}
		if !lyricsAlbumVersionMatch(title, item.Album.Name) {
			continue
		}
		artists := make([]string, 0, len(item.Artists))
		for _, artistItem := range item.Artists {
			if name := strings.TrimSpace(artistItem.Name); name != "" {
				artists = append(artists, name)
			}
		}
		if !lyricsArtistsMatch(artist, artists) {
			continue
		}
		if !lyricsDurationMatches(durationMS, int64(item.Duration)) {
			continue
		}
		checked++
		if ctx.Err() != nil {
			return "", false
		}
		lyricText, tlyricText, err := a.fetchNeteaseLyrics(ctx, item.ID)
		if err != nil || strings.TrimSpace(lyricText) == "" || strings.TrimSpace(tlyricText) == "" {
			continue
		}
		if !validateRemoteOriginalLyrics(localLyrics, lyricText) {
			continue
		}
		remoteOriginal := parseTimedLyricEntries(lyricText)
		tlyricEntries := parseTimedLyricEntries(tlyricText)
		translations := make([]translatedLyricLine, 0, len(tlyricEntries))
		for _, entry := range tlyricEntries {
			if lyricLineLooksChineseTranslation(entry.Text) {
				translations = append(translations, translatedLyricLine{MS: entry.MS, Text: entry.Text, OrigIndex: -1})
			}
		}
		if len(translations) == 0 {
			// 网易云有时返回无时间轴逐行 tlyric，按行顺序对齐。
			rawTranslationLines := parsePlainLyricLines(tlyricText)
			for i, line := range rawTranslationLines {
				if lyricLineLooksChineseTranslation(line) {
					translations = append(translations, translatedLyricLine{MS: -1, Text: line, OrigIndex: i})
				}
			}
		}
		if !validChineseTranslations(translations, remoteOriginal) {
			continue
		}
		if merged, ok := mergeLyricsWithTranslations(localLyrics, lyricText, translations, title); ok {
			return merged, true
		}
	}
	return "", false
}
