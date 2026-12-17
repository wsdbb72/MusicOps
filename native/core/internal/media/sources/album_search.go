package sources

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
)

type AlbumFinder interface {
	SearchAlbums(context.Context, AlbumQuery) (AlbumSearchResult, error)
	AlbumTracks(ctx context.Context, albumID, cursor string) (AlbumTracksPage, error)
}

type FileIDFinder interface {
	LookupFileID(context.Context, FileIDQuery) (AlbumSearchResult, error)
}

type FileIDQuery struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type AlbumQuery struct {
	Title      string `json:"title"`
	Artist     string `json:"artist,omitempty"`
	TrackCount int    `json:"track_count,omitempty"`
	Limit      *int   `json:"limit,omitempty"`
}

type AlbumSearchResult struct {
	Total      int              `json:"total"`
	TotalKnown *bool            `json:"total_known,omitempty"`
	Complete   *bool            `json:"complete,omitempty"`
	Items      []AlbumCandidate `json:"items"`
}

type AlbumCandidate struct {
	Source        string              `json:"source"`
	ExternalID    string              `json:"external_id"`
	Title         string              `json:"title"`
	Artists       []string            `json:"artists"`
	SourceURL     string              `json:"source_url"`
	ArtistCredits []TrackArtistCredit `json:"artist_credits,omitempty"`
	TotalTracks   int                 `json:"total_tracks,omitempty"`
	Year          int                 `json:"year,omitempty"`
	ReleaseDate   string              `json:"release_date,omitempty"`
	Release       *TrackRelease       `json:"release,omitempty"`
	Artwork       []TrackArtwork      `json:"artwork,omitempty"`
	CoverURL      string              `json:"cover_url,omitempty"`
	Raw           json.RawMessage     `json:"raw,omitempty"`
}

type AlbumTracksPage struct {
	AlbumID     string         `json:"album_id"`
	TotalDiscs  int            `json:"total_discs"`
	TotalTracks int            `json:"total_tracks"`
	NextCursor  string         `json:"next_cursor,omitempty"`
	Complete    bool           `json:"complete"`
	SourceURL   string         `json:"source_url"`
	Artwork     []TrackArtwork `json:"artwork,omitempty"`
	Media       []AlbumMedium  `json:"media"`
}

type AlbumMedium struct {
	Position   int          `json:"position"`
	Title      string       `json:"title,omitempty"`
	Format     string       `json:"format,omitempty"`
	TrackCount int          `json:"track_count"`
	DiscIDs    []string     `json:"disc_ids,omitempty"`
	Tracks     []AlbumTrack `json:"tracks"`
}

type AlbumTrack struct {
	ExternalID      string              `json:"external_id"`
	TrackNumber     int                 `json:"track_number"`
	TrackNumberText string              `json:"track_number_text,omitempty"`
	Title           string              `json:"title"`
	Artists         []string            `json:"artists,omitempty"`
	ArtistCredits   []TrackArtistCredit `json:"artist_credits,omitempty"`
	DurationMS      int                 `json:"duration_ms,omitempty"`
	DurationSeconds int                 `json:"duration_seconds,omitempty"`
	Recording       *TrackRecording     `json:"recording,omitempty"`
	ISRCs           []string            `json:"isrcs,omitempty"`
	Works           []TrackWork         `json:"works,omitempty"`
	LyricRefs       []TrackLyricRef     `json:"lyric_refs,omitempty"`
}

// ReadAlbum 按游标合并最多 maxPages 页曲表，供发行结构核对使用。
func ReadAlbum(ctx context.Context, finder AlbumFinder, albumID string, maxPages int) (Release, error) {
	result := Release{ID: albumID}
	media := make(map[int]*Medium)
	var cursor string
	var page AlbumTracksPage
	var totalDiscs int
	consistent := true
	for i := range maxPages {
		var err error
		page, err = finder.AlbumTracks(ctx, albumID, cursor)
		if err != nil {
			return Release{}, err
		}
		if i == 0 {
			result.TotalTracks = page.TotalTracks
			result.SourceURL = page.SourceURL
			totalDiscs = page.TotalDiscs
		} else if result.TotalTracks != page.TotalTracks || totalDiscs != page.TotalDiscs {
			consistent = false
		}
		if len(result.Artwork) == 0 {
			result.Artwork = page.Artwork
		}
		for _, disc := range page.Media {
			m := media[disc.Position]
			if m == nil {
				m = &Medium{Position: disc.Position, Title: disc.Title, Format: disc.Format, TrackCount: disc.TrackCount, DiscIDs: disc.DiscIDs}
				media[disc.Position] = m
			} else {
				consistent = consistent && m.TrackCount == disc.TrackCount
				if m.Title == "" {
					m.Title = disc.Title
				}
				if m.Format == "" {
					m.Format = disc.Format
				}
				if len(m.DiscIDs) == 0 {
					m.DiscIDs = disc.DiscIDs
				}
			}
			for _, row := range disc.Tracks {
				m.Tracks = append(m.Tracks, albumTrack(row))
			}
		}
		cursor = page.NextCursor
		if cursor == "" || page.Complete {
			break
		}
	}
	result.Complete = consistent && page.Complete && cursor == "" && len(media) == totalDiscs
	trackCount := 0
	for _, m := range media {
		slices.SortStableFunc(m.Tracks, func(a, b Track) int { return a.Position - b.Position })
		for i := 1; i < len(m.Tracks); i++ {
			if m.Tracks[i-1].Position == m.Tracks[i].Position {
				result.Complete = false
			}
		}
		result.Complete = result.Complete && len(m.Tracks) == m.TrackCount
		trackCount += len(m.Tracks)
		result.Media = append(result.Media, *m)
	}
	result.Complete = result.Complete && trackCount == result.TotalTracks
	slices.SortFunc(result.Media, func(a, b Medium) int { return a.Position - b.Position })
	return result, nil
}

func albumTrack(row AlbumTrack) Track {
	t := Track{
		ID: row.ExternalID, Position: row.TrackNumber, Number: row.TrackNumberText, Title: row.Title,
		ISRCs: row.ISRCs, Works: row.Works, LyricRefs: row.LyricRefs,
	}
	if t.Number == "" {
		t.Number = strconv.Itoa(t.Position)
	}
	if row.DurationMS > 0 {
		v := int64(row.DurationMS)
		t.LengthMS = &v
	} else if row.DurationSeconds > 0 {
		v := int64(row.DurationSeconds) * 1000
		t.LengthMS = &v
	}
	for _, artist := range row.ArtistCredits {
		t.Artists = append(t.Artists, Credit{ArtistID: artist.ID, Name: artist.Name, JoinPhrase: artist.JoinPhrase})
	}
	if len(t.Artists) == 0 {
		for _, name := range row.Artists {
			t.Artists = append(t.Artists, Credit{Name: name})
		}
	}
	if row.Recording != nil {
		t.RecordingID, t.RecordingTitle = row.Recording.ID, row.Recording.Title
	}
	return t
}
