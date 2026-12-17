package musicbrainz

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// ReleaseFieldValues 只提取快照中存在的值，曲目映射的键为发行曲目 MBID。
func ReleaseFieldValues(body json.RawMessage, trackIDs map[string]string, normalizeAlbumTypes func([]string) ([]string, bool)) ([]FieldValue, error) {
	var r Entity
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, err
	}
	if r.ID == "" {
		return nil, errors.New("MusicBrainz 发行快照缺少实体编号")
	}
	fields := fieldRows{}
	fields.text("title", r.Title)
	fields.text("album_artist", creditName(r.ArtistCredit))
	if year := releaseYear(r.Date); year > 0 {
		fields.text("release_date", r.Date)
		fields.add("year", year)
	}
	fields.text("country", r.Country)
	fields.text("status", r.Status)
	fields.text("barcode", r.Barcode)
	var labels, numbers []string
	for _, l := range r.LabelInfo {
		if !strings.EqualFold(l.Label.Name, "[no label]") {
			labels = appendUniqueText(labels, l.Label.Name)
		}
		if !strings.EqualFold(l.CatalogNumber, "[none]") {
			numbers = appendUniqueText(numbers, l.CatalogNumber)
		}
	}
	fields.text("label", strings.Join(labels, "; "))
	fields.text("catalog_number", strings.Join(numbers, "; "))
	fields.text("edition", strings.Join(strings.Fields(r.Disambiguation), " "))
	fields.text("packaging", r.Packaging)
	fields.text("language", r.TextRepresentation.Language)
	fields.text("script", r.TextRepresentation.Script)
	var genres []string
	for _, g := range r.Genres {
		genres = appendUniqueText(genres, g.Name)
	}
	if g := r.ReleaseGroup; g != nil {
		for _, v := range g.Genres {
			genres = appendUniqueText(genres, v.Name)
		}
		types, _ := normalizeAlbumTypes(append([]string{g.PrimaryType}, g.SecondaryTypes...))
		fields.list("album_types", types)
		fields.text("release_group_title", g.Title)
		if releaseYear(g.FirstReleaseDate) > 0 {
			fields.text("first_release_date", g.FirstReleaseDate)
		}
	}
	fields.list("genre", genres)
	slices.SortStableFunc(r.Media, func(a, b Medium) int { return cmp.Compare(a.Position, b.Position) })
	var formats, discs []string
	for _, m := range r.Media {
		formats = append(formats, strings.TrimSpace(m.Format))
		for _, d := range m.Discs {
			discs = appendUniqueText(discs, d.ID)
		}
	}
	if slices.ContainsFunc(formats, func(v string) bool { return v != "" }) {
		fields.list("media_formats", formats)
	}
	fields.list("disc_ids", discs)
	for _, m := range r.Media {
		for _, t := range m.Tracks {
			if id := trackIDs[t.ID]; id != "" {
				fields.trackID = id
				fields.track(m.Position, t)
			}
		}
	}
	return fields.rows, nil
}

type FieldValue struct {
	Object  string
	TrackID string
	Field   string
	Value   json.RawMessage
}

type fieldRows struct {
	trackID string
	rows    []FieldValue
}

func (f *fieldRows) add(field string, value any) {
	object := "release"
	if f.trackID != "" {
		object = "track"
	}
	// 调用方只传字符串、整数及由这些类型构成的切片。
	raw, _ := json.Marshal(value)
	f.rows = append(f.rows, FieldValue{Object: object, TrackID: f.trackID, Field: field, Value: raw})
}

func (f *fieldRows) text(field, value string) {
	if v := strings.TrimSpace(value); v != "" {
		f.add(field, v)
	}
}

func (f *fieldRows) list(field string, values []string) {
	if len(values) > 0 {
		f.add(field, values)
	}
}

func releaseYear(value string) int {
	for _, layout := range []string{"2006", "2006-01", "2006-01-02"} {
		if len(layout) == len(value) {
			d, err := time.Parse(layout, value)
			if err == nil && d.Year() > 0 {
				return d.Year()
			}
		}
	}
	return 0
}

func appendUniqueText(values []string, s string) []string {
	s = strings.TrimSpace(s)
	if s != "" && !slices.Contains(values, s) {
		values = append(values, s)
	}
	return values
}

func creditName(credits []ArtistCredit) string {
	var b strings.Builder
	for _, c := range credits {
		b.WriteString(c.Name)
		b.WriteString(c.JoinPhrase)
	}
	return b.String()
}

type roleCredit struct {
	Role string `json:"role"`
	Name string `json:"name"`
	MBID string `json:"mbid,omitempty"`
}
type workValue struct {
	Title   string       `json:"title"`
	MBID    string       `json:"mbid"`
	Credits []roleCredit `json:"credits"`
}

func artistRoles(relations []Relation) []roleCredit {
	roles := []roleCredit{}
	for _, r := range relations {
		if r.Artist == nil || r.Artist.Name == "" || r.Type == "" {
			continue
		}
		name := r.TargetCredit
		if name == "" {
			name = r.Artist.Name
		}
		credit := roleCredit{strings.ToLower(r.Type), name, r.Artist.ID}
		if !slices.Contains(roles, credit) {
			roles = append(roles, credit)
		}
	}
	return roles
}

func (f *fieldRows) track(disc int, t Track) {
	f.text("title", t.Title)
	f.text("artist", creditName(t.ArtistCredit))
	length := t.Length
	if length == nil && t.Recording != nil {
		length = t.Recording.Length
	}
	if length != nil && *length >= 0 {
		f.add("duration_ms", *length)
	}
	f.text("track_number", t.Number)
	if disc > 0 {
		f.add("disc_number", disc)
	}
	r := t.Recording
	if r == nil {
		return
	}
	f.text("recording_title", r.Title)
	var isrcs []string
	for _, v := range r.ISRCs {
		isrcs = appendUniqueText(isrcs, v)
	}
	f.list("isrc", isrcs)
	roles := artistRoles(r.Relations)
	var works []workValue
	for _, rel := range r.Relations {
		w := rel.Work
		if w == nil {
			continue
		}
		credits := artistRoles(w.Relations)
		works = append(works, workValue{w.Title, w.ID, credits})
		for _, c := range credits {
			if !slices.Contains(roles, c) {
				roles = append(roles, c)
			}
		}
	}
	if len(roles) > 0 {
		f.add("role_credits", roles)
	}
	if len(works) > 0 {
		f.add("works", works)
	}
}
