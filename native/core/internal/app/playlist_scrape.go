package app

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

var (
	leadingTrackNumberSpacedRe  = regexp.MustCompile(`^\s*(?:(\d{1,2})\s*[-.]\s*)?(\d{1,3})\s*(?:(\.|-|–|—)\s+|(、)\s*)(.+?)\s*$`)
	leadingTrackNumberCompactRe = regexp.MustCompile(`^\s*(?:(\d{1,2})[-.])?(\d{1,3})(\.|-|–|—)(.+?)\s*$`)
	numericOnlyTitleRe          = regexp.MustCompile(`^\d+(?:[\s.\-–—:/]+\d+)*$`)
)

// stripLeadingTrackNumberFromTitle 清洗明确带分隔符的前导曲序（如 "01. 晴天" /
// "01.晴天" / "01-晴天" / "1-02 - 晴天" / "03、晴天"），同时保守保护小数（"1.5"）、
// 纯数字表达（"24 - 7"、"2024 - 2025"、"100 - 1"）、无前导零连字符歌名（"7-Eleven"）
// 及纯空格数字歌名（"7 Years" / "21 Guns"）。
func stripLeadingTrackNumberFromTitle(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if m := leadingTrackNumberSpacedRe.FindStringSubmatch(trimmed); m != nil {
		disc, num, dunhao, tail := m[1], m[2], m[4], strings.TrimSpace(m[5])
		if tail != "" {
			hasLeadingZero := len(num) >= 2 && strings.HasPrefix(num, "0")
			if disc == "" && dunhao == "" && !hasLeadingZero && numericOnlyTitleRe.MatchString(tail) {
				return trimmed
			}
			return tail
		}
	}
	if m := leadingTrackNumberCompactRe.FindStringSubmatch(trimmed); m != nil {
		disc, num, sep, tail := m[1], m[2], m[3], strings.TrimSpace(m[4])
		if tail == "" {
			return trimmed
		}
		first, _ := utf8.DecodeRuneInString(tail)
		if first == utf8.RuneError || unicode.IsDigit(first) || strings.ContainsRune(".-–—/:", first) {
			return trimmed
		}
		hasLeadingZero := len(num) >= 2 && strings.HasPrefix(num, "0")
		if sep != "." && disc == "" && !hasLeadingZero {
			return trimmed
		}
		return tail
	}
	return trimmed
}

type playlistScrapeResult struct {
	Artwork     string `json:"artwork"`
	Lyrics      bool   `json:"lyrics"`
	TimedLyrics bool   `json:"timed_lyrics"`
	Cover       bool   `json:"cover"`
	lyrics      string
}

// Work on a separate staging file, never on the qBittorrent payload or an
// existing library file. Keep an identical staged file on replay.
func (a *App) scrapePlaylistIncoming(ctx context.Context, incoming, name, artist, albumArtist, album, fallbackTitle string, track int) (string, string, *playlistScrapeResult, error) {
	key := "scraped-" + name
	src, dest := filepath.Join(incoming, name), filepath.Join(incoming, key)
	hotSlowTags := isHotSlowCompilationAlbum(album)
	for _, candidate := range []string{dest, src} {
		body, err := os.ReadFile(candidate)
		if candidate == dest && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", "", nil, err
		}
		tags, err := flactags.ReadBytes(body)
		if err != nil {
			return "", "", nil, err
		}
		// Filenames are bounded later by publishComponent, but FLAC tags must keep the full catalogue title. Truncating here made a successfully downloaded long title fail every playlist presence check.
		durationMS := int64(0)
		if seconds, ok := flacDuration(tags.StreamInfo); ok {
			durationMS = int64(seconds * 1000)
		}
		title := stripLeadingTrackNumberFromTitle(strings.TrimSpace(firstNonEmpty(tags.Title, fallbackTitle)))
		lyrics := firstValue(tags.Raw["LYRICS"])
		if lyrics != "" || lrc.IsInstrumentalTitle(title) {
			lyrics = lrc.NormalizeLyricsForTrack(lyrics, title)
		}
		cover := flactags.FrontCover(body)
		if !imageBytes(cover) {
			cover = nil
		}
		result := &playlistScrapeResult{Artwork: "retained"}
		if candidate == src {
			updates := tags.Raw
			if lyrics != "" {
				updates["LYRICS"] = []string{lyrics}
			}
			plannedArtists := normalizedArtistValues([]string{artist})
			// 源 FLAC 已有有效 ARTIST 时保留曲目自身的多歌手信息（只做规范化拆分），
			// 仅在缺失时用计划级艺人补齐；避免整专/多歌手文件被统一改写成同一艺人。
			artistValues := normalizedArtistValues(updates["ARTIST"])
			if len(artistValues) == 0 {
				artistValues = plannedArtists
			}
			resolvedAlbumArtist := ""
			if strings.TrimSpace(albumArtist) != "" {
				resolvedAlbumArtist = primaryAlbumArtistValue(albumArtist)
			}
			if !hotSlowTags {
				if existing := primaryAlbumArtistValue(
					firstValue(updates["ALBUMARTIST"]),
					firstValue(updates["ALBUM ARTIST"]),
					firstValue(updates["ALBUM_ARTIST"]),
					firstValue(updates["ALBUMARTIST_CREDIT"]),
				); existing != "" {
					resolvedAlbumArtist = existing
				}
			}
			updatesByField := map[string][]string{"TITLE": {title}, "ALBUM": {album}, "TRACKNUMBER": {strconv.Itoa(track)}}
			if len(artistValues) > 0 {
				updatesByField["ARTIST"] = artistValues
			}
			if resolvedAlbumArtist != "" {
				updatesByField["ALBUMARTIST"] = []string{resolvedAlbumArtist}
			}
			for field, values := range updatesByField {
				if len(updates[field]) == 0 {
					updates[field] = values
				}
			}
			// 若源标签 TITLE 含明确前导曲序（如 "01. 歌名"），入库时同步写回清洗后的纯净标题。
			if title != "" && strings.TrimSpace(tags.Title) != "" && strings.TrimSpace(tags.Title) != title {
				updates["TITLE"] = []string{title}
			}
			if hotSlowTags {
				// The large compilation owns its album identity, while ARTIST
				// stays track-specific and the per-track cover remains intact.
				updates["ALBUM"] = []string{album}
				if resolvedAlbumArtist != "" {
					updates["ALBUMARTIST"] = []string{resolvedAlbumArtist}
				}
			}
			syncArtistTagAliases(updates, artistValues, resolvedAlbumArtist)
			if lyrics == "" || len(cover) == 0 {
				request, cancel := context.WithTimeout(ctx, 20*time.Second)
				fetchedLyrics, fetchedCover, fetchErr := a.fetchArtworkContextWithDuration(request, "", "", artist, album, title, durationMS)
				cancel()
				if ctx.Err() != nil {
					return "", "", nil, ctx.Err()
				}
				if hotSlowTags {
					// The source cover came from the selected NetEase song. A
					// provider lookup may map the compilation title to an unrelated
					// artist album and must not replace it.
					fetchedCover = nil
				}
				switch {
				case fetchErr != nil:
					result.Artwork = "source_unavailable"
				case fetchedLyrics == "" && len(fetchedCover) == 0:
					result.Artwork = "not_found"
				default:
					result.Artwork = "fetched"
				}
				if lyrics == "" && fetchedLyrics != "" {
					lyrics = lrc.NormalizeLyricsForTrack(fetchedLyrics, title)
					updates["LYRICS"] = []string{lyrics}
				}
				if len(cover) == 0 {
					cover = fetchedCover
				}
			}
			if lyrics != "" && lyrics != lrc.InstrumentalLyricsText {
				if translated := a.translateLyricsForScrapeWithDuration(ctx, lyrics, artist, album, title, durationMS); translated != lyrics {
					lyrics = lrc.NormalizeLyricsForTrack(translated, title)
					updates["LYRICS"] = []string{lyrics}
				}
			}
			tags.Raw = updates
			body, err = flactags.WriteBytes(body, flactags.Tags{Raw: updates})
			if err != nil {
				return "", "", nil, err
			}
			currentCover := flactags.FrontCover(body)
			switch {
			case len(cover) > 0 && !imageBytes(currentCover):
				body, err = flactags.EmbedFrontCover(body, cover)
			case len(currentCover) > 0 && !imageBytes(currentCover):
				body, err = flactags.RemoveFrontCover(body)
			}
			if err != nil {
				return "", "", nil, err
			}
			release, err := a.reserveAudioCacheContext(ctx, incoming, int64(len(body)))
			if err != nil {
				return "", "", nil, err
			}
			defer release()
			temp, err := os.CreateTemp(incoming, ".scraped-*.tmp")
			if err != nil {
				return "", "", nil, err
			}
			defer os.Remove(temp.Name())
			_, err = temp.Write(body)
			closeErr := temp.Close()
			if err != nil {
				return "", "", nil, err
			}
			if closeErr != nil {
				return "", "", nil, closeErr
			}
			if err := renameFileWithRetry(temp.Name(), dest); err != nil {
				return "", "", nil, err
			}
		}
		result.Lyrics, result.Cover = lyrics != "", len(cover) > 0
		if lyrics != "" {
			if _, err := lrc.Parse(lyrics); err == nil {
				result.TimedLyrics = true
			}
			// 保留已规范化与 AI 翻译后的完整歌词（含无时间戳双语中文译文与纯音乐固定两行），
			// 仅在存在 [offset:] 时原位平移时间戳而不丢失译文行或署名行。
			result.lyrics = lrc.FoldOffsetPreservingLines(lyrics)
		}
		return key, title, result, nil
	}
	return "", "", nil, os.ErrNotExist
}

func firstValue(values []string) string {
	return strings.TrimSpace(strings.Join(values, "\n"))
}
