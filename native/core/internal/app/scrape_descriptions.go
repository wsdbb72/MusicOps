package app

// 专辑简介与歌手简介刮削：目录确认发行后，用已保存的百科/资料源客户端
// 读取专辑条目与歌手条目的纯文本简介，并用既有 AI 翻译接口译成简体中文，
// 最终写进 DESCRIPTION / ARTISTDESCRIPTION 标签（扫描器会把标签读进目录，
// 完成持久化）。全程尽力而为：任何来源不可用、翻译不可用都静默跳过，
// 绝不让简介拉取阻塞或失败整条入库链路。

import (
	"context"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/lrc"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

// descriptionTagsTimeout 约束一次简介刮削（两次百科请求 + 可选 AI 翻译）。
const descriptionTagsTimeout = 20 * time.Second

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
	if text := a.albumDescriptionText(bounded, clients, album, artist); text != "" {
		out["DESCRIPTION"] = []string{text}
	}
	if text := a.artistDescriptionText(bounded, clients, artist, artistMBIDs); text != "" {
		out["ARTISTDESCRIPTION"] = []string{text}
	}
	return out
}

// bioInPreferredLanguage tries Simplified Chinese first, then English. The
// first fetched bio wins: an already-Chinese text is kept as-is, an English
// text is translated through the configured AI, and when no AI is configured
// the original text is kept with its source note rather than dropped.
func (a *App) bioInPreferredLanguage(ctx context.Context, fetch func(lang string) (sources.ArtistBio, error), contextText, instruction string) string {
	for _, lang := range []string{"zh", "en"} {
		bio, err := fetch(lang)
		if err != nil || strings.TrimSpace(bio.Text) == "" {
			continue
		}
		text := strings.TrimSpace(bio.Text)
		if zh := a.translateMetadataText(ctx, text, contextText, instruction); zh != "" {
			return lrc.AppendMusicOpsTextAttribution(zh + "\n（简介由 " + bio.Source + " 提供，MusicOps AI 译为简体中文；" + bio.SourceURL + "）")
		}
		if textLooksChinese(text) || lang == "en" {
			return lrc.AppendMusicOpsTextAttribution(text + "\n（简介来源：" + bio.Source + "，" + bio.SourceURL + "）")
		}
	}
	return ""
}

func (a *App) albumDescriptionText(ctx context.Context, clients *mediaSources, album, artist string) string {
	if strings.TrimSpace(album) == "" {
		return ""
	}
	contextText := "音乐专辑简介：" + strings.TrimSpace(album)
	if strings.TrimSpace(artist) != "" {
		contextText += "（" + strings.TrimSpace(artist) + "）"
	}
	return a.bioInPreferredLanguage(ctx, func(lang string) (sources.ArtistBio, error) {
		return clients.wikipedia.AlbumBio(ctx, album, artist, lang)
	}, contextText,
		"这是音乐专辑简介，请忠实翻译并概括为简体中文（约30-120字），保留专辑名、乐队名、曲名等专有名词，不添加原文没有的信息。")
}

func (a *App) artistDescriptionText(ctx context.Context, clients *mediaSources, artist string, artistMBIDs []string) string {
	mbid := ""
	for _, candidate := range artistMBIDs {
		if strings.TrimSpace(candidate) != "" {
			mbid = strings.ToLower(strings.TrimSpace(candidate))
			break
		}
	}
	if mbid == "" || strings.TrimSpace(artist) == "" {
		return ""
	}
	links := sources.ArtistLinks{Name: strings.TrimSpace(artist), MBID: mbid}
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
	if links.WikipediaZH == "" && links.WikipediaEN == "" {
		return ""
	}
	contextText := "音乐艺人简介：" + strings.TrimSpace(artist)
	return a.bioInPreferredLanguage(ctx, func(lang string) (sources.ArtistBio, error) {
		return clients.wikipedia.ArtistBio(ctx, links, lang)
	}, contextText,
		"这是音乐艺人简介，请忠实翻译并概括为简体中文（约30-120字），保留人名、乐队名、专辑名、曲名等专有名词，不添加原文没有的信息。")
}
