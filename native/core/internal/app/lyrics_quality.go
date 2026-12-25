package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
)

const defaultLyricsFallbackURL = "https://lrclib.net/api/search"

var maskedLyricsPattern = regexp.MustCompile(`(?i)(?:\*{2,}|[[:alpha:]]\*+[[:alpha:]]*)`)
var lrcTimestampPattern = regexp.MustCompile(`\[\d{1,2}:\d{2}(?:[.:]\d{1,3})?\]`)

// hasLRCTimestamps 判断歌词是否包含标准时间轴（如 [00:12.34]）。
func hasLRCTimestamps(text string) bool {
	return lrcTimestampPattern.MatchString(text)
}

// hasMaskedLyrics rejects common catalogue placeholders such as "****",
// "f***", "p*ssy" and "s**t". A single decorative asterisk is not enough to
// discard otherwise complete lyrics.
func hasMaskedLyrics(text string) bool {
	return maskedLyricsPattern.MatchString(text)
}

func lyricsTextUsable(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || hasMaskedLyrics(trimmed) {
		return false
	}
	// 旧占位（纯音乐 / Instrumental 等）视为缺失，便于统一修复为固定两行；
	// 已规范化的固定两行本身仍是可用歌词。
	if lrc.IsInstrumentalPlaceholderLyrics(trimmed) && !lrc.IsInstrumentalLyrics(trimmed) {
		return false
	}
	return true
}

// embeddedLyricsUsable 判断内嵌歌词标签是否已有可用的非占位内容。
// 多值 LYRICS 标签需逐个检查，任一可用即视为可用，避免把有效歌词误判为缺失而覆盖。
func embeddedLyricsUsable(embedded []string) bool {
	return firstUsableLyrics(embedded) != ""
}

// firstUsableLyrics 返回第一个不含屏蔽词占位符的非空歌词值。
func firstUsableLyrics(values []string) string {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			continue
		}
		if lyricsTextUsable(value) {
			return value
		}
	}
	return ""
}

// lyricsNeedsWrite treats an embedded or sidecar placeholder as absent. The
// scraped replacement must repair both copies rather than preserving a user's
// existing censored text merely because the file is non-empty.
func lyricsNeedsWrite(audioPath string, embedded []string) bool {
	embeddedClean := embeddedLyricsUsable(embedded)
	// FLAC is the library's writable embedded-lyrics format. Full scraping
	// must keep both the player-visible tag and the portable sidecar in sync;
	// a clean sidecar alone does not repair a censored or absent embedded tag.
	if strings.EqualFold(filepath.Ext(audioPath), ".flac") && !embeddedClean {
		return true
	}
	return !lyricsSidecarUsable(audioPath)
}

// lyricsSidecarUsable reads both the standard and the legacy spelling. A
// placeholder/zero-byte/corrupt spelling must not hide a usable sibling file:
// any usable sidecar counts as the user's own lyrics, while files that are all
// missing or unusable remain repair candidates.
func lyricsSidecarUsable(audioPath string) bool {
	for _, path := range []string{lyricsSidecarPath(audioPath), audioPath + ".lrc"} {
		if lyricsSidecarFileUsable(path) {
			return true
		}
	}
	return false
}

func lyricsSidecarFileUsable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return false
	}
	if info.Size() > 4<<20 {
		// An oversized sidecar is still the user's own lyrics file. It is not
		// parsed here (cost), but it must not be reported as missing: doing so
		// would let a scrape silently replace it.
		return true
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return lyricsTextUsable(string(body))
}

// cleanFetchedLyrics accepts the configured LrcApi result only when it has no
// masked words. For a censored result it asks LRCLIB for the exact track and
// requires an exact normalized title plus artist match. If no clean timed text
// exists, it returns empty so a placeholder is never newly written.
func (a *App) cleanFetchedLyrics(ctx context.Context, artist, album, title, lyrics string) string {
	lyrics = strings.TrimSpace(lyrics)
	// 若已拿到可用且带时间轴的 LRC 歌词，直接采用
	if lyricsTextUsable(lyrics) && hasLRCTimestamps(lyrics) {
		return lyrics
	}
	// 若为空、含屏蔽词或缺少时间轴，尝试向 LRCLIB 获取带时间轴的同步歌词
	fallback, err := a.fetchLRCLIBCleanLyrics(ctx, artist, album, title)
	if err == nil && lyricsTextUsable(fallback) {
		if hasLRCTimestamps(fallback) || !lyricsTextUsable(lyrics) {
			return fallback
		}
	}
	if lyricsTextUsable(lyrics) {
		return lyrics
	}
	return ""
}

type lrclibSearchResult struct {
	TrackName    string  `json:"trackName"`
	ArtistName   string  `json:"artistName"`
	AlbumName    string  `json:"albumName"`
	Duration     float64 `json:"duration"`
	Instrumental bool    `json:"instrumental"`
	SyncedLyrics string  `json:"syncedLyrics"`
	PlainLyrics  string  `json:"plainLyrics"`
}

func (a *App) fetchLRCLIBCleanLyrics(ctx context.Context, artist, album, title string) (string, error) {
	if strings.TrimSpace(artist) == "" || strings.TrimSpace(title) == "" {
		return "", errors.New("LRCLIB lookup requires artist and title")
	}
	base := strings.TrimSpace(a.lyricsFallbackBase)
	if base == "" {
		base = defaultLyricsFallbackURL
	}
	endpoint, err := url.Parse(base)
	if err != nil || endpoint.User != nil || endpoint.Host == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
		return "", errors.New("invalid lyrics fallback URL")
	}
	query := endpoint.Query()
	query.Set("track_name", strings.TrimSpace(title))
	query.Set("artist_name", strings.TrimSpace(artist))
	if strings.TrimSpace(album) != "" {
		query.Set("album_name", strings.TrimSpace(album))
	}
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("User-Agent", "MusicOps (+https://github.com/wsdbb72/MusicOps)")
	request.Header.Set("Accept", "application/json")
	client := a.lyricsHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("LRCLIB returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20+1))
	if err != nil {
		return "", err
	}
	if len(body) == 0 || len(body) > 4<<20 {
		return "", errors.New("LRCLIB response is empty or too large")
	}
	var results []lrclibSearchResult
	if err := json.Unmarshal(body, &results); err != nil {
		return "", fmt.Errorf("decode LRCLIB response: %w", err)
	}
	wantTitle := foldTagText(title)
	wantAlbum := foldTagText(album)
	var syncedFallback string
	var plainAlbum string
	var plainFallback string
	for _, result := range results {
		if foldTagText(result.TrackName) != wantTitle || !artistCreditEquivalent(result.ArtistName, artist) {
			continue
		}
		if result.Instrumental {
			return lrc.InstrumentalLyricsText, nil
		}
		albumMatched := wantAlbum != "" && foldTagText(result.AlbumName) == wantAlbum
		synced := strings.TrimSpace(result.SyncedLyrics)
		if lyricsTextUsable(synced) {
			if albumMatched {
				return synced, nil
			}
			if syncedFallback == "" {
				syncedFallback = synced
			}
			continue
		}
		// 没有同步时间轴歌词时，按同专辑 > 跨专辑保留可用的纯文本歌词作为次级兜底。
		plain := strings.TrimSpace(result.PlainLyrics)
		if lyricsTextUsable(plain) {
			if albumMatched && plainAlbum == "" {
				plainAlbum = plain
			} else if plainFallback == "" {
				plainFallback = plain
			}
		}
	}
	if syncedFallback != "" {
		return syncedFallback, nil
	}
	if plainAlbum != "" {
		return plainAlbum, nil
	}
	return plainFallback, nil
}

func artistCreditEquivalent(left, right string) bool {
	leftParts := flattenPlaylistArtists([]string{left})
	rightParts := flattenPlaylistArtists([]string{right})
	if len(leftParts) == 0 || len(rightParts) == 0 {
		return false
	}
	leftKeys := make(map[string]bool, len(leftParts))
	for _, part := range leftParts {
		if key := artistnorm.Key(part); key != "" {
			leftKeys[key] = true
		}
	}
	rightKeys := make(map[string]bool, len(rightParts))
	for _, part := range rightParts {
		if key := artistnorm.Key(part); key != "" {
			rightKeys[key] = true
		}
	}
	if len(leftKeys) == 0 || len(leftKeys) != len(rightKeys) {
		return false
	}
	for key := range leftKeys {
		if !rightKeys[key] {
			return false
		}
	}
	return true
}
