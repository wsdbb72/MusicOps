package sources

import (
	"context"
	"encoding/json"
)

type TrackFinder interface {
	SearchTracks(context.Context, TrackSearchQuery) (TrackSearchResult, error)
}

type TrackSearchQuery struct {
	Title           string `json:"title"`
	Artist          string `json:"artist,omitempty"`
	Album           string `json:"album,omitempty"`
	DurationSeconds int    `json:"duration_seconds,omitempty"`
	Limit           *int   `json:"limit,omitempty"`
}

type TrackSearchResult struct {
	Total      int              `json:"total"`
	TotalKnown *bool            `json:"total_known,omitempty"`
	Complete   *bool            `json:"complete,omitempty"`
	Items      []TrackCandidate `json:"items"`
}

type TrackCandidate struct {
	Source             string              `json:"source"`
	ExternalID         string              `json:"external_id"`
	Title              string              `json:"title"`
	Artists            []string            `json:"artists"`
	SourceURL          string              `json:"source_url"`
	ArtistIDs          []string            `json:"artist_ids,omitempty"`
	Album              string              `json:"album,omitempty"`
	AlbumID            string              `json:"album_id,omitempty"`
	AlbumArtists       []string            `json:"album_artists,omitempty"`
	TrackNumber        int                 `json:"track_number,omitempty"`
	DiscNumber         int                 `json:"disc_number,omitempty"`
	TotalTracks        int                 `json:"total_tracks,omitempty"`
	DurationSeconds    int                 `json:"duration_seconds,omitempty"`
	Year               int                 `json:"year,omitempty"`
	ReleaseDate        string              `json:"release_date,omitempty"`
	Genre              string              `json:"genre,omitempty"`
	ISRC               string              `json:"isrc,omitempty"`
	Aliases            []string            `json:"aliases,omitempty"`
	CoverURL           string              `json:"cover_url,omitempty"`
	Raw                json.RawMessage     `json:"raw,omitempty"`
	TrackNumberText    string              `json:"track_number_text,omitempty"`
	DurationMS         int                 `json:"duration_ms,omitempty"`
	Genres             []string            `json:"genres,omitempty"`
	ISRCs              []string            `json:"isrcs,omitempty"`
	LocalizedAliases   []TrackAlias        `json:"localized_aliases,omitempty"`
	ArtistCredits      []TrackArtistCredit `json:"artist_credits,omitempty"`
	AlbumArtistCredits []TrackArtistCredit `json:"album_artist_credits,omitempty"`
	RoleCredits        []TrackRoleCredit   `json:"role_credits,omitempty"`
	Identifiers        []TrackIdentifier   `json:"identifiers,omitempty"`
	Recording          *TrackRecording     `json:"recording,omitempty"`
	Release            *TrackRelease       `json:"release,omitempty"`
	Works              []TrackWork         `json:"works,omitempty"`
	Artwork            []TrackArtwork      `json:"artwork,omitempty"`
	LyricRefs          []TrackLyricRef     `json:"lyric_refs,omitempty"`
	Evidence           []TrackEvidence     `json:"evidence,omitempty"`
}

type TrackIdentifier struct {
	Scheme string `json:"scheme"`
	Value  string `json:"value"`
}

type TrackAlias struct {
	Name     string `json:"name"`
	Locale   string `json:"locale,omitempty"`
	SortName string `json:"sort_name,omitempty"`
	Primary  *bool  `json:"primary,omitempty"`
}

type TrackArtistCredit struct {
	Name            string            `json:"name"`
	ID              string            `json:"id,omitempty"`
	CanonicalName   string            `json:"canonical_name,omitempty"`
	SortName        string            `json:"sort_name,omitempty"`
	JoinPhrase      string            `json:"join_phrase,omitempty"`
	Aliases         []TrackAlias      `json:"aliases,omitempty"`
	Type            string            `json:"type,omitempty"`
	Country         string            `json:"country,omitempty"`
	Disambiguation  string            `json:"disambiguation,omitempty"`
	Description     string            `json:"description,omitempty"`
	Classifications []TrackIdentifier `json:"classifications,omitempty"`
	Links           []TrackArtistLink `json:"links,omitempty"`
	Identifiers     []TrackIdentifier `json:"identifiers,omitempty"`
}

type TrackArtistLink struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
	Lang string `json:"lang,omitempty"`
}

type TrackRoleCredit struct {
	TrackArtistCredit
	Role   string `json:"role"`
	Detail string `json:"detail,omitempty"`
}

type TrackRecording struct {
	ID               string              `json:"id,omitempty"`
	Title            string              `json:"title,omitempty"`
	Version          string              `json:"version,omitempty"`
	Live             *bool               `json:"live,omitempty"`
	Language         string              `json:"language,omitempty"`
	DurationMS       int                 `json:"duration_ms,omitempty"`
	RecordingDate    string              `json:"recording_date,omitempty"`
	StartDate        string              `json:"start_date,omitempty"`
	EndDate          string              `json:"end_date,omitempty"`
	FirstReleaseDate string              `json:"first_release_date,omitempty"`
	ArtistCredits    []TrackArtistCredit `json:"artist_credits,omitempty"`
	RoleCredits      []TrackRoleCredit   `json:"role_credits,omitempty"`
	Aliases          []TrackAlias        `json:"aliases,omitempty"`
	Identifiers      []TrackIdentifier   `json:"identifiers,omitempty"`
}

type TrackWork struct {
	Title          string               `json:"title"`
	ID             string               `json:"id,omitempty"`
	ParentID       string               `json:"parent_id,omitempty"`
	MovementTitle  string               `json:"movement_title,omitempty"`
	MovementNumber int                  `json:"movement_number,omitempty"`
	MovementTotal  int                  `json:"movement_total,omitempty"`
	Catalogs       []TrackCatalogNumber `json:"catalogs,omitempty"`
	RoleCredits    []TrackRoleCredit    `json:"role_credits,omitempty"`
	Identifiers    []TrackIdentifier    `json:"identifiers,omitempty"`
}

type TrackCatalogNumber struct {
	System string `json:"system,omitempty"`
	Number string `json:"number"`
}

type TrackRelease struct {
	Edition       string              `json:"edition,omitempty"`
	Country       string              `json:"country,omitempty"`
	Events        []TrackReleaseEvent `json:"events,omitempty"`
	Status        string              `json:"status,omitempty"`
	Packaging     string              `json:"packaging,omitempty"`
	Language      string              `json:"language,omitempty"`
	Script        string              `json:"script,omitempty"`
	SourceType    string              `json:"source_type,omitempty"`
	MediaType     string              `json:"media_type,omitempty"`
	AlbumTypes    []string            `json:"album_types,omitempty"`
	Compilation   *bool               `json:"compilation,omitempty"`
	Genres        []string            `json:"genres,omitempty"`
	Barcodes      []string            `json:"barcodes,omitempty"`
	Labels        []TrackLabel        `json:"labels,omitempty"`
	TotalDiscs    int                 `json:"total_discs,omitempty"`
	Media         []TrackMedium       `json:"media,omitempty"`
	MediaComplete *bool               `json:"media_complete,omitempty"`
	Group         *TrackReleaseGroup  `json:"group,omitempty"`
	Aliases       []TrackAlias        `json:"aliases,omitempty"`
	RoleCredits   []TrackRoleCredit   `json:"role_credits,omitempty"`
	Identifiers   []TrackIdentifier   `json:"identifiers,omitempty"`
}

type TrackReleaseEvent struct {
	Country string `json:"country,omitempty"`
	Date    string `json:"date,omitempty"`
}

type TrackLabel struct {
	ID            string            `json:"id,omitempty"`
	Name          string            `json:"name,omitempty"`
	CatalogNumber string            `json:"catalog_number,omitempty"`
	Identifiers   []TrackIdentifier `json:"identifiers,omitempty"`
}

type TrackMedium struct {
	Position    int               `json:"position"`
	Title       string            `json:"title,omitempty"`
	Format      string            `json:"format,omitempty"`
	TrackCount  int               `json:"track_count,omitempty"`
	DiscIDs     []string          `json:"disc_ids,omitempty"`
	Identifiers []TrackIdentifier `json:"identifiers,omitempty"`
}

type TrackReleaseGroup struct {
	ID               string            `json:"id,omitempty"`
	Title            string            `json:"title,omitempty"`
	PrimaryType      string            `json:"primary_type,omitempty"`
	SecondaryTypes   []string          `json:"secondary_types,omitempty"`
	FirstReleaseDate string            `json:"first_release_date,omitempty"`
	Genres           []string          `json:"genres,omitempty"`
	Aliases          []TrackAlias      `json:"aliases,omitempty"`
	Identifiers      []TrackIdentifier `json:"identifiers,omitempty"`
}

type TrackAttribution struct {
	ExternalID string `json:"external_id,omitempty"`
	SourceURL  string `json:"source_url,omitempty"`
	Author     string `json:"author,omitempty"`
	License    string `json:"license,omitempty"`
	LicenseURL string `json:"license_url,omitempty"`
}

type TrackArtwork struct {
	TrackAttribution
	Scope  string `json:"scope"`
	Kind   string `json:"kind"`
	URL    string `json:"url"`
	MIME   string `json:"mime,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

type TrackLyricRef struct {
	TrackAttribution
	Kind string `json:"kind,omitempty"`
	Lang string `json:"lang,omitempty"`
}

type TrackEvidence struct {
	TrackAttribution
	Paths []string `json:"paths"`
}
