// Package sources 定义外部资料源的能力、查询结果与请求策略。
package sources

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Capability string

const (
	Identification    Capability = "identification"
	ReleaseLookup     Capability = "release_lookup"
	RecordingLookup   Capability = "recording_lookup"
	ArtistLookup      Capability = "artist_lookup"
	CoverArt          Capability = "cover_art"
	LyricsLookup      Capability = "lyrics"
	FingerprintLookup Capability = "fingerprint_lookup"
	ArtistImageLookup Capability = "artist_image"
	ArtistBioLookup   Capability = "artist_bio"
	TrackSearch       Capability = "track_search"
	AlbumSearch       Capability = "album_search"
	FileIDLookup      Capability = "file_id_lookup"
	AlbumTracks       Capability = "album_tracks"
)

type Declaration struct {
	ID, Name       string
	Capabilities   []Capability
	DefaultEnabled bool
	Keys           []string
	Upstreams      []string
	OptionalKeys   []string
	MinInterval    time.Duration
}

type ReleaseFinder interface {
	ReleaseByID(context.Context, string) (Release, error)
	ReleasesByBarcode(context.Context, string) ([]Release, error)
	ReleasesByCatalog(context.Context, string, string) ([]Release, error)
	ReleasesByDisc(context.Context, DiscTOC) (DiscMatch, error)
	SearchReleases(context.Context, ReleaseQuery) ([]Release, error)
}

type RecordingFinder interface {
	RecordingByID(context.Context, string) (Recording, error)
	RecordingsByISRC(context.Context, string) ([]Recording, error)
	SearchRecordings(context.Context, RecordingQuery) ([]Recording, error)
}

type ArtistFinder interface {
	ArtistByID(context.Context, string) (Artist, error)
	SearchArtists(context.Context, string) ([]Artist, error)
}

type CoverFinder interface {
	Covers(context.Context, CoverTarget) ([]CoverImage, error)
	FrontCover(context.Context, CoverTarget) (CoverFile, error)
}

type CoverTarget struct {
	Title, Artist string
	Kind          string // release 或 release_group
	ID            string
	AlbumID       string
}

type CoverImage struct {
	PluginVersion string `json:",omitempty"`
	ID, ReleaseID string
	Front, Back   bool
	Types         []string
	URL           string
	Thumbnails    map[string]string
	Echo          *CoverEcho `json:",omitempty"`
}

type CoverEcho struct {
	Title, Artist, AlbumID string
}

// FrontImage 优先选择明确标为主封面的图片，其次使用类型为 Front 的第一张。
func FrontImage(images []CoverImage) CoverImage {
	var fallback CoverImage
	for _, image := range images {
		if image.ID == "" {
			continue
		}
		if image.Front {
			return image
		}
		if fallback.ID == "" {
			for _, kind := range image.Types {
				if strings.EqualFold(kind, "Front") {
					fallback = image
					break
				}
			}
		}
	}
	return fallback
}

type CoverFile struct {
	Image CoverImage
	Size  string
	Data  []byte
}

type LyricsFinder interface {
	LyricsFor(context.Context, LyricsQuery) (Lyrics, error)
	SearchLyrics(context.Context, LyricsQuery) ([]Lyrics, error)
}

type FingerprintFinder interface {
	LookupFingerprint(context.Context, Fingerprint) ([]FingerprintMatch, error)
}

type Fingerprint struct {
	Value           string
	DurationSeconds int
}

type FingerprintMatch struct {
	ID         string
	Score      float64
	Recordings []FingerprintRecording
}

type FingerprintRecording struct {
	ID, Title  string
	LengthMS   *int64
	Artists    []Credit
	ReleaseIDs []string
	Releases   []FingerprintRelease
}

type FingerprintRelease struct {
	ID, Title, Date, Country string
	Artists                  []Credit
	TrackCount, MediumCount  int
}

type LyricsQuery struct {
	Title, Artist, Album string
	DurationSeconds      int
	TrackID, LyricsID    string
}

type Lyrics struct {
	Unverified           bool   `json:",omitempty"`
	PluginVersion        string `json:",omitempty"`
	ID                   string
	Title, Artist, Album string
	DurationSeconds      float64
	Instrumental         bool
	Synced, Plain        string
	Echo                 *LyricsEcho `json:",omitempty"`
}

type LyricsEcho struct {
	Title, Artist, TrackID string
	DurationSeconds        *float64
}

type ReleaseQuery struct {
	Title, Artist string
	TrackCount    int
}

const (
	MatchDurationToleranceSeconds  = 5
	MatchDurationToleranceFraction = 0.02
)

type RecordingQuery struct {
	Title, Artist string
	LengthMS      *int64
}
type DiscTOC struct {
	Offsets []int
	Leadout int
}
type DiscMatch struct {
	Exact    bool
	Releases []Release
}
type Release struct {
	ID, Title, Disambiguation      string
	Artists                        []Credit
	Date, Country, Barcode, Status string
	Labels                         []Label
	Group                          Group
	Media                          []Medium
	TotalTracks                    int `json:",omitempty"`
	Complete                       bool
	Genres                         []string       `json:"genres,omitempty"`
	CoverURL                       string         `json:"cover_url,omitempty"`
	SourceURL                      string         `json:"source_url,omitempty"`
	Artwork                        []TrackArtwork `json:"artwork,omitempty"`
}
type Credit struct{ ArtistID, Name, JoinPhrase string }
type Label struct{ Name, CatalogNumber string }
type Group struct {
	ID, Title, PrimaryType, FirstReleaseDate string
	SecondaryTypes                           []string
}
type Medium struct {
	Position      int
	Format, Title string
	TrackCount    int
	DiscIDs       []string
	Tracks        []Track
}
type Track struct {
	ID                          string
	Position                    int
	Number, Title               string
	LengthMS                    *int64
	Artists                     []Credit
	RecordingID, RecordingTitle string
	ISRCs                       []string
	Works                       []TrackWork     `json:"works,omitempty"`
	LyricRefs                   []TrackLyricRef `json:"lyric_refs,omitempty"`
}
type Recording struct {
	ID, Title string
	LengthMS  *int64
	Artists   []Credit
	ISRCs     []string
	Releases  []Release
}
type Artist struct {
	ID, Name, SortName, Disambiguation, Type, Country string
	Aliases                                           []Alias
}
type Alias struct {
	Name, Locale string
	Primary      bool
}

var (
	ErrNotFound        = errors.New("not_found")
	ErrRateLimited     = errors.New("rate_limited")
	ErrInvalidResponse = errors.New("invalid_source_response")
	ErrUnavailable     = errors.New("source_unavailable")
	ErrIncompleteList  = fmt.Errorf("incomplete_source_list: %w", ErrUnavailable)
	ErrTryLater        = errors.New("try_later")
	ErrInvalidQuery    = errors.New("invalid_query")
	ErrInvalidKey      = errors.New("invalid_key")
)

// InvalidKeyError 指明外部源拒绝了哪一项密钥。
type InvalidKeyError struct{ Name string }

func (e *InvalidKeyError) Error() string { return ErrInvalidKey.Error() + ": " + e.Name }
func (e *InvalidKeyError) Unwrap() error { return ErrInvalidKey }

type backgroundKey struct{}
type caller struct{ permit func(context.Context) error }

// CheckPermit 在候用的插件获得实例配额后再次核对整理与源开关。
func CheckPermit(ctx context.Context) error {
	c, _ := ctx.Value(backgroundKey{}).(caller)
	return c.check(ctx)
}

// WithBackground 标记后台调用；传入的回调在读取缓存和每次出站前重新核对权限。
func WithBackground(ctx context.Context, permit ...func(context.Context) error) context.Context {
	c := caller{}
	if len(permit) > 0 {
		c.permit = permit[0]
	}
	return context.WithValue(ctx, backgroundKey{}, c)
}
