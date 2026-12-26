// Package wikipedia 读取中文或英文条目的纯文本导语。
package wikipedia

import (
	"cmp"
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

func Declaration() sources.Declaration {
	return sources.Declaration{ID: "wikipedia", Name: "Wikipedia", Capabilities: []sources.Capability{sources.ArtistBioLookup}, DefaultEnabled: true, MinInterval: time.Second}
}

type Client struct {
	baseURL string
	zh, en  *sources.Requester
}
type Options = sources.Options

func New(opts Options) *Client {
	opts.MaxRedirects = 5
	opts.AllowRedirect = sources.MediaHosts(opts.MockHost, "zh.wikipedia.org")
	zh := sources.NewWikimediaRequester(Declaration(), opts, "zh-cn")
	opts.AllowRedirect = sources.MediaHosts(opts.MockHost, "en.wikipedia.org")
	return &Client{strings.TrimRight(opts.BaseURL, "/"), zh, sources.NewWikimediaRequester(Declaration(), opts, "")}
}

func (c *Client) StartCacheCleanup(ctx context.Context) { c.zh.StartCacheCleanup(ctx) }

func (c *Client) requesterFor(lang string) *sources.Requester {
	switch lang {
	case "zh":
		return c.zh
	case "en":
		return c.en
	default:
		return nil
	}
}

// pageSummary reads the REST summary of one article title on the given
// language edition. It is the shared tail of ArtistBio and AlbumBio.
func (c *Client) pageSummary(ctx context.Context, requests *sources.Requester, lang, base, title string) (sources.ArtistBio, error) {
	official := "https://" + lang + ".wikipedia.org"
	address := base + "/api/rest_v1/page/summary/" + url.PathEscape(title)
	var bio sources.ArtistBio
	err := requests.GetJSON(ctx, address, func(body []byte) (bool, bool) {
		var item struct {
			Title       string
			Type        string
			Extract     *string
			Lang        string
			ContentURLs struct{ Desktop struct{ Page string } } `json:"content_urls"`
		}
		if json.Unmarshal(body, &item) != nil || item.Extract == nil {
			return false, false
		}
		text := sources.BioText(*item.Extract)
		if text == "" || item.Type == "disambiguation" || (item.Lang != "" && item.Lang != lang) {
			return true, true
		}
		page := official + "/wiki/" + url.PathEscape(strings.ReplaceAll(cmp.Or(item.Title, title), " ", "_"))
		if u, e := url.Parse(item.ContentURLs.Desktop.Page); e == nil && sources.MediaHosts(sources.MockHost{}, lang+".wikipedia.org")(u) {
			page = u.String()
		}
		bio = sources.ArtistBio{ID: page, Text: text, Lang: lang, Attribution: sources.Attribution{Source: "wikipedia", SourceURL: page, License: "CC BY-SA 4.0", LicenseURL: "https://creativecommons.org/licenses/by-sa/4.0/"}}
		return false, true
	})
	if err == nil && bio.Text == "" {
		err = sources.ErrNotFound
	}
	return bio, err
}

func (c *Client) ArtistBio(ctx context.Context, links sources.ArtistLinks, lang string) (sources.ArtistBio, error) {
	title := links.WikipediaZH
	switch lang {
	case "zh":
	case "en":
		title = links.WikipediaEN
	default:
		return sources.ArtistBio{}, sources.ErrInvalidQuery
	}
	requests := c.requesterFor(lang)
	if title == "" || requests == nil {
		return sources.ArtistBio{}, sources.ErrNotFound
	}
	base := "https://" + lang + ".wikipedia.org"
	if c.baseURL != "" {
		base = c.baseURL + "/" + lang
	}
	return c.pageSummary(ctx, requests, lang, base, title)
}

// SearchArtistBio 在缺少 MusicBrainz/Wikidata 外链时按艺人名搜索百科条目，
// 仅接受标题完整包含艺人规范名（或精准匹配）的条目，避免拉取到无关页面。
func (c *Client) SearchArtistBio(ctx context.Context, artist, lang string) (sources.ArtistBio, error) {
	requests := c.requesterFor(lang)
	if requests == nil {
		return sources.ArtistBio{}, sources.ErrInvalidQuery
	}
	artist = strings.TrimSpace(artist)
	if artist == "" {
		return sources.ArtistBio{}, sources.ErrInvalidQuery
	}
	base := "https://" + lang + ".wikipedia.org"
	if c.baseURL != "" {
		base = c.baseURL + "/" + lang
	}
	search := base + "/w/api.php?action=query&list=search&format=json&srlimit=5&srsearch=" + url.QueryEscape(artist)
	article := ""
	err := requests.GetJSON(ctx, search, func(body []byte) (bool, bool) {
		var response struct {
			Query struct {
				Search []struct{ Title string }
			}
		}
		if json.Unmarshal(body, &response) != nil {
			return false, false
		}
		want := compactArticleName(artist)
		if want == "" {
			return true, true
		}
		lowerArtist := strings.ToLower(strings.TrimSpace(artist))
		fallback := ""
		for _, item := range response.Query.Search {
			got := compactArticleName(item.Title)
			if got == want {
				article = item.Title
				break
			}
			lowerTitle := strings.ToLower(strings.TrimSpace(item.Title))
			if fallback == "" && lowerArtist != "" &&
				(strings.HasPrefix(lowerTitle, lowerArtist+" (") || strings.HasPrefix(lowerTitle, lowerArtist+"（")) {
				fallback = item.Title
			}
		}
		if article == "" {
			article = fallback
		}
		return article == "", true
	})
	if err != nil {
		return sources.ArtistBio{}, err
	}
	if article == "" {
		return sources.ArtistBio{}, sources.ErrNotFound
	}
	return c.pageSummary(ctx, requests, lang, base, article)
}

// AlbumBio fetches a plain-text introduction for an album article: it
// searches the language edition for the album (+ artist) query and accepts
// the first result whose article title names the album, then reads the
// standard page summary. A search hit that does not name the album is
// rejected, so an unrelated article never becomes the release description.
func (c *Client) AlbumBio(ctx context.Context, album, artist, lang string) (sources.ArtistBio, error) {
	requests := c.requesterFor(lang)
	if requests == nil {
		return sources.ArtistBio{}, sources.ErrInvalidQuery
	}
	album = strings.TrimSpace(album)
	if album == "" {
		return sources.ArtistBio{}, sources.ErrInvalidQuery
	}
	query := album
	if trimmed := strings.TrimSpace(artist); trimmed != "" {
		query += " " + trimmed
	}
	base := "https://" + lang + ".wikipedia.org"
	if c.baseURL != "" {
		base = c.baseURL + "/" + lang
	}
	search := base + "/w/api.php?action=query&list=search&format=json&srlimit=5&srsearch=" + url.QueryEscape(query)
	article := ""
	err := requests.GetJSON(ctx, search, func(body []byte) (bool, bool) {
		var response struct {
			Query struct {
				Search []struct{ Title string }
			}
		}
		if json.Unmarshal(body, &response) != nil {
			return false, false
		}
		want := compactArticleName(album)
		if want == "" {
			return true, true
		}
		for _, item := range response.Query.Search {
			if strings.Contains(compactArticleName(item.Title), want) {
				article = item.Title
				break
			}
		}
		// empty=true 表示“这次查询没有可接受的条目”，成功命中返回 empty=false。
		return article == "", true
	})
	if err != nil {
		return sources.ArtistBio{}, err
	}
	if article == "" {
		return sources.ArtistBio{}, sources.ErrNotFound
	}
	return c.pageSummary(ctx, requests, lang, base, article)
}

// compactArticleName keeps letters and digits only, so punctuation, fullwidth
// forms and whitespace do not decide the article-title match.
func compactArticleName(value string) string {
	var builder strings.Builder
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			builder.WriteRune(unicode.ToLower(r))
		}
	}
	return builder.String()
}
