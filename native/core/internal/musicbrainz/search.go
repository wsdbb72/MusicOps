package musicbrainz

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Release is one row of a MusicBrainz release search (/ws/2/release/).
// Score is the server's relevance score; higher is a better match.
type Release struct {
	MBID       string
	Title      string
	Date       string
	Country    string
	Status     string
	Artists    []string
	TrackCount int
	Score      int
}

// DetailTrack is one track of a release lookup. LengthMs is the track
// length in milliseconds as reported by the service (0 when absent);
// DurationSec is LengthMs / 1000 and HasDuration is false when the service
// gave no positive length.
type DetailTrack struct {
	RecordingMBID string
	Disc          int
	Position      int
	Title         string
	Artists       []string
	LengthMs      int64
	DurationSec   float64
	HasDuration   bool
	// ISRC is the first recording ISRC the service returned (empty when the
	// recording carries none).
	ISRC string
}

// ReleaseDetail is a full release lookup (/ws/2/release/<mbid> with
// inc=artists+recordings). TracklistComplete is true only when the release
// has at least one track and every track has a title and a positive length;
// anything less means the tracklist cannot be trusted as complete.
type ReleaseDetail struct {
	MBID    string
	Title   string
	Date    string
	Country string
	Status  string
	Artists []string
	// ArtistIDs carries the MusicBrainz artist MBIDs of Artists, in the
	// same order when the credit provides them; a missing id is skipped,
	// so the two lists can differ in length.
	ArtistIDs      []string
	ReleaseGroupID string
	// OriginalDate is the release group's first-release-date (the earliest
	// release of the same work), distinct from this edition's Date.
	OriginalDate string
	// Label / CatalogNumber / Barcode come from the release label-info rows
	// and barcode field; empty strings mean the service has no value.
	Label         string
	CatalogNumber string
	Barcode       string
	// Genres are the release-level genre names, most-voted first. They are
	// only what the service returned: an empty list means "not tagged on
	// MusicBrainz", never a guess.
	Genres            []string
	Tracks            []DetailTrack
	TracklistComplete bool
}

type searchReleaseRow struct {
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	Date         string          `json:"date"`
	Country      string          `json:"country"`
	Status       string          `json:"status"`
	ArtistCredit json.RawMessage `json:"artist-credit"`
	Media        []struct {
		TrackCount int `json:"track-count"`
	} `json:"media"`
	Score int `json:"score"`
}

type searchResponse struct {
	Releases []searchReleaseRow `json:"releases"`
}

// SearchRelease searches releases by artist, album and/or recording title.
// At least one input must be non-empty; an all-empty query is rejected
// with ErrEmptyQuery and no request is sent.
//
// Rows missing an id or title, or carrying a malformed MBID, are skipped
// rather than returned: a candidate without a verifiable identity must
// never reach the caller. An empty result set is not an error: it returns
// an empty (non-nil) slice. Results are sorted by score descending.
func (c *Client) SearchRelease(artist, album, title string) ([]Release, error) {
	return c.SearchReleaseContext(context.Background(), artist, album, title)
}

func (c *Client) SearchReleaseContext(ctx context.Context, artist, album, title string) ([]Release, error) {
	query, err := buildQuery(artist, album, title)
	if err != nil {
		return nil, err
	}
	params := url.Values{
		"query": {query},
		"limit": {strconv.Itoa(searchLimit)},
	}
	body, err := c.get(ctx, "/ws/2/release", params)
	if err != nil {
		return nil, err
	}
	var payload searchResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, &ParseError{Message: "search response is not valid JSON", Err: err}
	}
	releases := make([]Release, 0, len(payload.Releases))
	for _, row := range payload.Releases {
		mbid, err := normalizeMBID(row.ID)
		if err != nil {
			continue
		}
		if row.Title == "" {
			continue
		}
		trackCount := 0
		for _, medium := range row.Media {
			trackCount += medium.TrackCount
		}
		releases = append(releases, Release{
			MBID:       mbid,
			Title:      row.Title,
			Date:       row.Date,
			Country:    row.Country,
			Status:     row.Status,
			Artists:    parseArtistCredit(row.ArtistCredit),
			TrackCount: trackCount,
			Score:      row.Score,
		})
	}
	sort.SliceStable(releases, func(i, j int) bool {
		return releases[i].Score > releases[j].Score
	})
	return releases, nil
}

type detailTrackRow struct {
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	Position     int             `json:"position"`
	Length       *int64          `json:"length"`
	ArtistCredit json.RawMessage `json:"artist-credit"`
	Recording    *struct {
		ID           string          `json:"id"`
		Title        string          `json:"title"`
		Length       *int64          `json:"length"`
		ArtistCredit json.RawMessage `json:"artist-credit"`
		ISRCs        []string        `json:"isrcs"`
	} `json:"recording"`
}

type labelInfoRow struct {
	CatalogNumber string `json:"catalog-number"`
	Label         *struct {
		Name string `json:"name"`
	} `json:"label"`
}

type detailResponse struct {
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	Date         string          `json:"date"`
	Country      string          `json:"country"`
	Status       string          `json:"status"`
	Barcode      string          `json:"barcode"`
	ArtistCredit json.RawMessage `json:"artist-credit"`
	LabelInfo    []labelInfoRow  `json:"label-info"`
	ReleaseGroup *struct {
		ID               string `json:"id"`
		FirstReleaseDate string `json:"first-release-date"`
	} `json:"release-group"`
	Genres []genreRow `json:"genres"`
	Media  []struct {
		Position   int              `json:"position"`
		TrackCount int              `json:"track-count"`
		Tracks     []detailTrackRow `json:"tracks"`
	} `json:"media"`
}

// GetRelease fetches one release by MBID, including its recordings. The
// MBID is validated before any request is sent. A response whose id does
// not match the requested MBID is a ParseError, never a result.
func (c *Client) GetRelease(mbid string) (ReleaseDetail, error) {
	return c.GetReleaseContext(context.Background(), mbid)
}

func (c *Client) GetReleaseContext(ctx context.Context, mbid string) (ReleaseDetail, error) {
	normalised, err := normalizeMBID(mbid)
	if err != nil {
		return ReleaseDetail{}, err
	}
	// genres is part of the same lookup: a separate request would double the
	// rate-limit cost of every completion for one field.
	params := url.Values{"inc": {"artists+recordings+genres+labels+isrcs+release-groups"}}
	body, err := c.get(ctx, "/ws/2/release/"+normalised, params)
	if err != nil {
		return ReleaseDetail{}, err
	}
	var payload detailResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return ReleaseDetail{}, &ParseError{Message: "detail response is not valid JSON", Err: err}
	}
	if id, err := normalizeMBID(payload.ID); err != nil || id != normalised {
		return ReleaseDetail{}, &ParseError{Message: fmt.Sprintf("detail response id %q does not match requested MBID %q", payload.ID, normalised)}
	}
	if payload.Title == "" {
		return ReleaseDetail{}, &ParseError{Message: "detail response has no title"}
	}
	detail := ReleaseDetail{
		MBID:      normalised,
		Title:     payload.Title,
		Date:      payload.Date,
		Country:   payload.Country,
		Status:    payload.Status,
		Artists:   parseArtistCredit(payload.ArtistCredit),
		ArtistIDs: artistIDsFromCredit(payload.ArtistCredit),
		Barcode:   strings.TrimSpace(payload.Barcode),
		Genres:    genreNames(payload.Genres),
	}
	for _, row := range payload.LabelInfo {
		if detail.Label == "" && row.Label != nil {
			detail.Label = strings.TrimSpace(row.Label.Name)
		}
		if detail.CatalogNumber == "" {
			detail.CatalogNumber = strings.TrimSpace(row.CatalogNumber)
		}
	}
	if payload.ReleaseGroup != nil {
		detail.ReleaseGroupID, _ = normalizeMBID(payload.ReleaseGroup.ID)
		detail.OriginalDate = strings.TrimSpace(payload.ReleaseGroup.FirstReleaseDate)
	}
	complete := true
	for _, medium := range payload.Media {
		for _, row := range medium.Tracks {
			track := DetailTrack{
				Disc:     medium.Position,
				Position: row.Position,
				Title:    row.Title,
			}
			if row.Recording != nil {
				track.RecordingMBID, _ = normalizeMBID(row.Recording.ID)
				if track.Title == "" {
					track.Title = row.Recording.Title
				}
				for _, isrc := range row.Recording.ISRCs {
					if isrc = strings.TrimSpace(isrc); isrc != "" {
						track.ISRC = isrc
						break
					}
				}
			}
			artists := parseArtistCredit(row.ArtistCredit)
			if len(artists) == 0 && row.Recording != nil {
				artists = parseArtistCredit(row.Recording.ArtistCredit)
			}
			if len(artists) == 0 {
				artists = detail.Artists
			}
			track.Artists = artists
			length := row.Length
			if length == nil && row.Recording != nil {
				length = row.Recording.Length
			}
			if length != nil && *length > 0 {
				track.LengthMs = *length
				track.DurationSec = float64(*length) / 1000
				track.HasDuration = true
			}
			if track.Title == "" || !track.HasDuration {
				complete = false
			}
			detail.Tracks = append(detail.Tracks, track)
		}
	}
	detail.TracklistComplete = complete && len(detail.Tracks) > 0
	return detail, nil
}

// genreRow is one entry of MusicBrainz' genres array.
type genreRow struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// genreNames sorts genres by vote count and drops duplicates and blanks. The
// service may return the same name twice with different counts.
func genreNames(rows []genreRow) []string {
	sorted := make([]genreRow, len(rows))
	copy(sorted, rows)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Count > sorted[j].Count })
	seen := map[string]bool{}
	names := []string{}
	for _, row := range sorted {
		name := strings.TrimSpace(row.Name)
		key := strings.ToLower(name)
		if name == "" || seen[key] {
			continue
		}
		seen[key] = true
		names = append(names, name)
	}
	return names
}

// GetReleaseGroupGenres reads the genre tags of a release group. A release
// often carries no genres of its own while its release group does, so the
// caller uses this only as a fallback. A missing group id is an error; an
// empty list is a valid "not tagged" answer.
func (c *Client) GetReleaseGroupGenres(mbid string) ([]string, error) {
	return c.GetReleaseGroupGenresContext(context.Background(), mbid)
}

func (c *Client) GetReleaseGroupGenresContext(ctx context.Context, mbid string) ([]string, error) {
	normalised, err := normalizeMBID(mbid)
	if err != nil {
		return nil, err
	}
	body, err := c.get(ctx, "/ws/2/release-group/"+normalised, url.Values{"inc": {"genres"}})
	if err != nil {
		return nil, err
	}
	var payload struct {
		ID     string     `json:"id"`
		Genres []genreRow `json:"genres"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, &ParseError{Message: "release-group response is not valid JSON", Err: err}
	}
	if id, err := normalizeMBID(payload.ID); err != nil || id != normalised {
		return nil, &ParseError{Message: "release-group response id does not match the requested MBID"}
	}
	return genreNames(payload.Genres), nil
}
