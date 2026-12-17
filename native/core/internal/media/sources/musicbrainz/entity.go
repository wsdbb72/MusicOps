package musicbrainz

import "encoding/json"

// 只解码整理专辑需要的字段，支持实体读取与三种查找能力的投影。
type Entity struct {
	Relations []Relation `json:"relations,omitempty"`
	Genres    []struct {
		Name string `json:"name"`
	} `json:"genres"`
	Packaging          string `json:"packaging"`
	TextRepresentation struct {
		Language string `json:"language"`
		Script   string `json:"script"`
	} `json:"text-representation"`
	SortName       string   `json:"sort-name"`
	Type           string   `json:"type"`
	Status         string   `json:"status"`
	SecondaryTypes []string `json:"secondary-types"`
	PrimaryType    string   `json:"primary-type"`
	ISRCs          []string `json:"isrcs"`
	Aliases        []struct {
		Name    string `json:"name"`
		Locale  string `json:"locale"`
		Primary bool   `json:"primary"`
	} `json:"aliases"`
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	Title            string         `json:"title"`
	Disambiguation   string         `json:"disambiguation"`
	Date             string         `json:"date"`
	FirstReleaseDate string         `json:"first-release-date"`
	Country          string         `json:"country"`
	Barcode          string         `json:"barcode"`
	Length           *int64         `json:"length"`
	ArtistCredit     []ArtistCredit `json:"artist-credit"`
	LabelInfo        []struct {
		Label struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"label"`
		CatalogNumber string `json:"catalog-number"`
	} `json:"label-info"`
	TrackCount    *int     `json:"track-count"`
	Media         []Medium `json:"media"`
	ReleaseGroup  *Entity  `json:"release-group"`
	Releases      []Entity `json:"releases"`
	ReleaseGroups []Entity `json:"release-groups"`
	Recordings    []Entity `json:"recordings"`
}

type Relation struct {
	Type         string `json:"type"`
	TargetCredit string `json:"target-credit"`
	Artist       *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
	Work *Entity `json:"work"`
	URL  struct {
		Resource string `json:"resource"`
	} `json:"url"`
}

type ArtistCredit struct {
	Name       string `json:"name"`
	JoinPhrase string `json:"joinphrase"`
	Artist     struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
}

type Medium struct {
	TrackCount         int  `json:"-"`
	DeclaredTrackCount *int `json:"track-count"`
	Discs              []struct {
		ID string `json:"id"`
	} `json:"discs"`
	Position int     `json:"position"`
	Format   string  `json:"format"`
	Title    string  `json:"title"`
	Tracks   []Track `json:"tracks"`
}

type Track struct {
	Position     int            `json:"position"`
	ID           string         `json:"id"`
	Number       string         `json:"number"`
	Title        string         `json:"title"`
	Length       *int64         `json:"length"`
	ArtistCredit []ArtistCredit `json:"artist-credit"`
	Recording    *Entity        `json:"recording"`
}

// 搜索能力需要区分缺失的曲目数和零首。TrackCount 保留原有导出投影。
func (m *Medium) UnmarshalJSON(raw []byte) error {
	type wire Medium
	if err := json.Unmarshal(raw, (*wire)(m)); err != nil {
		return err
	}
	if m.DeclaredTrackCount != nil {
		m.TrackCount = *m.DeclaredTrackCount
	}
	return nil
}
