package app

// 专辑简介与歌手简介刮削：目录确认发行后，用已保存的百科/资料源客户端
// 读取专辑条目与歌手条目的纯文本简介，并用既有 AI 翻译接口译成简体中文，
// 最终写进 DESCRIPTION / ARTISTDESCRIPTION 标签（扫描器会把标签读进目录，
// 完成持久化）。全程尽力而为：任何来源不可用、翻译不可用都静默跳过，
// 绝不让简介拉取阻塞或失败整条入库链路。

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

// descriptionTagsTimeout 约束一次简介刮削（专辑与歌手并发抓取 + 可选 AI 翻译）。
const descriptionTagsTimeout = 20 * time.Second

const (
	descriptionCacheTTL     = 6 * time.Hour
	descriptionCacheMaxSize = 2048
)

type descriptionCacheEntry struct {
	value string
	at    time.Time
}

var descriptionTextCache = struct {
	sync.Mutex
	entries map[string]descriptionCacheEntry
}{entries: map[string]descriptionCacheEntry{}}

func descriptionCacheScope(a *App, clients *mediaSources) string {
	dir := ""
	aiSig := "ai:off"
	if a != nil {
		dir = a.Dir
		if _, settings, err := a.configuredAIClient(); err == nil {
			aiSig = "ai:" + strings.TrimSpace(settings.BaseURL) + "|" + strings.TrimSpace(settings.Model)
		}
	}
	return fmt.Sprintf("%p|%s|%s", clients, dir, aiSig)
}

func descriptionCacheGet(key string) (string, bool) {
	descriptionTextCache.Lock()
	defer descriptionTextCache.Unlock()
	entry, ok := descriptionTextCache.entries[key]
	if !ok {
		return "", false
	}
	if time.Since(entry.at) > descriptionCacheTTL {
		delete(descriptionTextCache.entries, key)
		return "", false
	}
	return entry.value, true
}

func descriptionCachePut(key, value string) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(value) == "" {
		return
	}
	descriptionTextCache.Lock()
	defer descriptionTextCache.Unlock()
	if len(descriptionTextCache.entries) >= descriptionCacheMaxSize {
		now := time.Now()
		for k, entry := range descriptionTextCache.entries {
			if now.Sub(entry.at) > descriptionCacheTTL {
				delete(descriptionTextCache.entries, k)
			}
		}
		if len(descriptionTextCache.entries) >= descriptionCacheMaxSize {
			type kv struct {
				key string
				at  time.Time
			}
			items := make([]kv, 0, len(descriptionTextCache.entries))
			for k, entry := range descriptionTextCache.entries {
				items = append(items, kv{key: k, at: entry.at})
			}
			sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
			evict := max(1, descriptionCacheMaxSize/10)
			if evict > len(items) {
				evict = len(items)
			}
			for _, item := range items[:evict] {
				delete(descriptionTextCache.entries, item.key)
			}
		}
	}
	descriptionTextCache.entries[key] = descriptionCacheEntry{value: value, at: time.Now()}
}

// scrapeDescriptionTags returns the DESCRIPTION / ARTISTDESCRIPTION tag
// values for one album/artist. Only fields the sources actually provide are
// included; an absent bio never clears or overwrites an existing tag (the
// caller merges these into the desired-tag map and planTagWrite decides).
func (a *App) scrapeDescriptionTags(ctx context.Context, artist, album string, artistMBIDs []string) map[string][]string {
	out := map[string][]string{}
	clients := a.mediaSourceClients()
	if clients == nil || clients.wikipedia == nil {
		return out
	}
	bounded, cancel := context.WithTimeout(ctx, descriptionTagsTimeout)
	defer cancel()
	var (
		albumText  string
		artistText string
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		albumText = a.albumDescriptionText(bounded, clients, album, artist)
	}()
	go func() {
		defer wg.Done()
		artistText = a.artistDescriptionText(bounded, clients, artist, artistMBIDs)
	}()
	wg.Wait()
	if albumText != "" {
		out["DESCRIPTION"] = []string{albumText}
	}
	if artistText != "" {
		out["ARTISTDESCRIPTION"] = []string{artistText}
	}
	return out
}

// bioInPreferredLanguage tries Simplified Chinese first, then English. The
// first fetched bio wins: an already-Chinese text is kept as-is, an English
// text is translated through the configured AI, and when no AI is configured
// the original text is kept with its source note rather than dropped.
func (a *App) bioInPreferredLanguage(ctx context.Context, fetch func(lang string) (sources.ArtistBio, error), contextText, instruction string) (string, bool) {
	_, _, aiErr := a.configuredAIClient()
	aiEnabled := aiErr == nil
	for _, lang := range []string{"zh", "en"} {
		bio, err := fetch(lang)
		if err != nil || strings.TrimSpace(bio.Text) == "" {
			continue
		}
		text := lrc.StripTextAttribution(strings.TrimSpace(bio.Text))
		if text == "" {
			continue
		}
		if zh := lrc.StripTextAttribution(a.translateMetadataText(ctx, text, contextText, instruction)); zh != "" {
			return lrc.AppendMusicOpsTextAttribution(zh + "\n（简介由 " + bio.Source + " 提供，MusicOps AI 译为简体中文；" + bio.SourceURL + "）"), false
		}
		if textLooksChinese(text) || lang == "en" {
			degraded := aiEnabled && !textLooksChinese(text) && lyricsNeedsChineseTranslation(text)
			return lrc.AppendMusicOpsTextAttribution(text + "\n（简介来源：" + bio.Source + "，" + bio.SourceURL + "）"), degraded
		}
	}
	return "", false
}

func (a *App) albumDescriptionText(ctx context.Context, clients *mediaSources, album, artist string) string {
	trimmedAlbum := strings.TrimSpace(album)
	if trimmedAlbum == "" {
		return ""
	}
	trimmedArtist := strings.TrimSpace(artist)
	cacheKey := descriptionCacheScope(a, clients) + "|album|" + artistnorm.Key(trimmedArtist) + "|" + foldTagText(trimmedAlbum)
	if cached, ok := descriptionCacheGet(cacheKey); ok {
		return cached
	}
	contextText := "音乐专辑简介：" + trimmedAlbum
	if trimmedArtist != "" {
		contextText += "（" + trimmedArtist + "）"
	}
	text, degraded := a.bioInPreferredLanguage(ctx, func(lang string) (sources.ArtistBio, error) {
		return clients.wikipedia.AlbumBio(ctx, trimmedAlbum, trimmedArtist, lang)
	}, contextText,
		"这是音乐专辑简介，请忠实翻译并概括为简体中文（约30-120字），保留专辑名、乐队名、曲名等专有名词，不添加原文没有的信息。")
	if !degraded {
		descriptionCachePut(cacheKey, text)
	}
	return text
}

func (a *App) artistDescriptionText(ctx context.Context, clients *mediaSources, artist string, artistMBIDs []string) string {
	trimmedArtist := strings.TrimSpace(artist)
	if trimmedArtist == "" {
		return ""
	}
	mbid := ""
	for _, candidate := range artistMBIDs {
		if strings.TrimSpace(candidate) != "" {
			mbid = strings.ToLower(strings.TrimSpace(candidate))
			break
		}
	}
	cacheKey := descriptionCacheScope(a, clients) + "|artist|" + mbid + "|" + artistnorm.Key(trimmedArtist)
	if cached, ok := descriptionCacheGet(cacheKey); ok {
		return cached
	}
	links := sources.ArtistLinks{Name: trimmedArtist, MBID: mbid}
	if mbid != "" {
		if clients.wikidata != nil {
			if resolved, err := clients.wikidata.ArtistLinks(ctx, links); err == nil {
				links = resolved
			}
		}
		if clients.musicbrainz != nil && links.WikipediaZH == "" && links.WikipediaEN == "" {
			if resolved, err := clients.musicbrainz.ArtistLinks(ctx, links); err == nil {
				links = resolved
			}
		}
	}
	contextText := "音乐艺人简介：" + trimmedArtist
	instruction := "这是音乐艺人简介，请忠实翻译并概括为简体中文（约30-120字），保留人名、乐队名、专辑名、曲名等专有名词，不添加原文没有的信息。"
	var text string
	var degraded bool
	if links.WikipediaZH != "" || links.WikipediaEN != "" {
		text, degraded = a.bioInPreferredLanguage(ctx, func(lang string) (sources.ArtistBio, error) {
			return clients.wikipedia.ArtistBio(ctx, links, lang)
		}, contextText, instruction)
	}
	if text == "" {
		// MBID 缺失或 Wikidata/MusicBrainz 未挂百科外链时，按艺人规范名兜底查百科条目。
		text, degraded = a.bioInPreferredLanguage(ctx, func(lang string) (sources.ArtistBio, error) {
			return clients.wikipedia.SearchArtistBio(ctx, trimmedArtist, lang)
		}, contextText, instruction)
	}
	if !degraded {
		descriptionCachePut(cacheKey, text)
	}
	return text
}
