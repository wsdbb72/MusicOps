package musicbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/uuid"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

var luceneEscapes = strings.NewReplacer(
	`\`, `\\`, "+", `\+`, "-", `\-`, "&&", `\&\&`, "||", `\|\|`, "!", `\!`, "(", `\(`, ")", `\)`,
	"{", `\{`, "}", `\}`, "[", `\[`, "]", `\]`, "^", `\^`, `"`, `\"`, "~", `\~`, "*", `\*`, "?", `\?`, ":", `\:`, "/", `\/`,
)
var isrcPattern = regexp.MustCompile(`^[A-Z]{2}[A-Z0-9]{3}[0-9]{7}$`)

func field(terms []string, name, value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return terms
	}
	return append(terms, name+`:"`+luceneEscapes.Replace(value)+`"`)
}

const legacyReleaseIncludes = "recordings isrcs artist-credits labels release-groups media discids"
const ReleaseIncludes = legacyReleaseIncludes + " genres tags recording-level-rels work-rels work-level-rels artist-rels recording-rels"

func (c *Client) ReleaseByID(ctx context.Context, id string) (sources.Release, error) {
	if !uuid.Valid(id) {
		return sources.Release{}, sources.ErrInvalidQuery
	}
	request, err := releaseURL(c.baseURL, id, ReleaseIncludes)
	if err != nil {
		return sources.Release{}, err
	}
	var observed time.Time
	var item Entity
	var raw json.RawMessage
	err = c.requests.GetJSON(ctx, request.String(), func(body []byte) (bool, bool) {
		var e Entity
		if json.Unmarshal(body, &e) != nil || e.ID == "" || !hasReleaseTracks(e) {
			return false, false
		}
		item, raw = e, body
		if c.saveRelease != nil {
			observed = c.now()
		}
		return false, true
	})
	if err != nil {
		return sources.Release{}, err
	}
	if c.saveRelease != nil {
		fetchedAt := observed
		if entry, err := readCachedRelease(c.cacheDir, request, observed); err == nil && entry != nil && entry.Body == string(raw) {
			fetchedAt = entry.StoredAt
		}
		if err := c.saveRelease(ctx, item.ID, request.RequestURI(), raw, fetchedAt); err != nil {
			return sources.Release{}, err
		}
	}
	return release(item, true), nil
}

func (c *Client) searchReleases(ctx context.Context, q string, limit int) ([]sources.Release, error) {
	if q == "" {
		return nil, sources.ErrInvalidQuery
	}
	items, err := c.Search(ctx, "release", q, limit)
	if err != nil {
		return nil, err
	}
	return releases(items), nil
}

func barcodeTerm(barcode string) string {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, barcode)
	if digits == "" {
		return ""
	}
	if len(digits) == 13 && digits[0] == '0' {
		digits = digits[1:]
	}
	q := "barcode:" + digits
	if len(digits) == 12 {
		q += " OR barcode:0" + digits
	}
	return q
}

func (c *Client) ReleasesByBarcode(ctx context.Context, barcode string) ([]sources.Release, error) {
	return c.searchReleases(ctx, barcodeTerm(barcode), 25)
}

func (c *Client) ReleasesByCatalog(ctx context.Context, catalogNumber, label string) ([]sources.Release, error) {
	terms := field(nil, "catno", catalogNumber)
	if len(terms) == 0 {
		return nil, sources.ErrInvalidQuery
	}
	terms = field(terms, "label", label)
	return c.searchReleases(ctx, strings.Join(terms, " AND "), 25)
}

func (c *Client) SearchReleases(ctx context.Context, q sources.ReleaseQuery) ([]sources.Release, error) {
	terms := field(nil, "release", q.Title)
	terms = field(terms, "artist", q.Artist)
	if q.TrackCount > 0 {
		terms = append(terms, "tracks:"+strconv.Itoa(q.TrackCount))
	}
	return c.searchReleases(ctx, strings.Join(terms, " AND "), 10)
}

func (c *Client) RecordingByID(ctx context.Context, id string) (sources.Recording, error) {
	e, err := c.Lookup(ctx, "recording", id, []string{"artist-credits", "isrcs", "releases"})
	if err != nil {
		return sources.Recording{}, err
	}
	return recording(e), nil
}

func normalizedISRC(isrc string) string {
	return strings.ToUpper(strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, isrc))
}

func (c *Client) RecordingsByISRC(ctx context.Context, isrc string) ([]sources.Recording, error) {
	id := normalizedISRC(isrc)
	if !isrcPattern.MatchString(id) {
		return nil, sources.ErrInvalidQuery
	}
	items, err := c.entities(ctx, "isrc/"+id, url.Values{"inc": {"artist-credits releases"}}, "recordings", 0)
	if errors.Is(err, sources.ErrNotFound) {
		return []sources.Recording{}, nil
	}
	if err != nil {
		return nil, err
	}
	return recordings(items), nil
}

func (c *Client) SearchRecordings(ctx context.Context, q sources.RecordingQuery) ([]sources.Recording, error) {
	terms := field(nil, "recording", q.Title)
	terms = field(terms, "artist", q.Artist)
	if q.LengthMS != nil {
		terms = append(terms, recordingDurationTerm(*q.LengthMS))
	}
	if len(terms) == 0 {
		return nil, sources.ErrInvalidQuery
	}
	items, err := c.Search(ctx, "recording", strings.Join(terms, " AND "), 10)
	if err != nil {
		return nil, err
	}
	return recordings(items), nil
}

func (c *Client) ArtistByID(ctx context.Context, id string) (sources.Artist, error) {
	e, err := c.artistEntity(ctx, id)
	if err != nil {
		return sources.Artist{}, err
	}
	return artist(e), nil
}

func (c *Client) artistEntity(ctx context.Context, id string) (Entity, error) {
	return c.Lookup(ctx, "artist", id, []string{"aliases", "url-rels"})
}

func artistExpression(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", sources.ErrInvalidQuery
	}
	return `"` + luceneEscapes.Replace(name) + `"`, nil
}

func (c *Client) SearchArtists(ctx context.Context, name string) ([]sources.Artist, error) {
	query, err := artistExpression(name)
	if err != nil {
		return nil, err
	}
	items, err := c.Search(ctx, "artist", query, 10)
	if err != nil {
		return nil, err
	}
	return artists(items), nil
}

func artists(items []Entity) []sources.Artist {
	out := make([]sources.Artist, 0, len(items))
	for _, e := range items {
		out = append(out, artist(e))
	}
	return out
}
