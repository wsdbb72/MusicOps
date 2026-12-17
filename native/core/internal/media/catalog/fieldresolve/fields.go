package fieldresolve

import (
	"encoding/json"
	"slices"
)

type Kind string

const (
	Text    Kind = "text"
	Int     Kind = "int"
	List    Kind = "list"
	Date    Kind = "date"
	Credits Kind = "credits"
	Works   Kind = "works"
	Artwork Kind = "artwork"
)

type Field struct {
	Object                ObjectType
	Name                  string
	Kind                  Kind
	Comparison            Comparison
	Displayable, Editable bool
	Layers                []string
	// Original 给出本层原有字段名；输入同时接受统一名。值使用统一 JSON 编码。
	Original map[string]string
	// ShowLayers 限定可成为显示行的层，其他层仍保留候选值和依据。nil 表示允许全部层。
	ShowLayers []string
	Derive     func(Object, Rows) *Candidate
	// InheritFrom 是无需程序改写时沿用显示行的原字段。
	InheritFrom string
	// ScanFallback 返回扫描值排在外部值之后的原因，空串表示沿用声明层序。
	ScanFallback func(scan LayerRow, rows Rows) string
	// Prepare 将旧槽位的显示值转为统一编码；失败的原文保留在无效行。
	Prepare func(Candidate) (json.RawMessage, bool)
}

const roleCredits = "role_credits"

var rolePartLayers = []string{Manual, Model, Program}

func (r *Registry) RegisterField(field Field) {
	if field.Layers == nil {
		field.Layers = []string{Manual, Model, Scan, External, Program}
	}
	if field.Kind == Date && field.ScanFallback == nil {
		field.ScanFallback = scanDateFallback
	}
	for i, existing := range r.Fields {
		if existing.Object == field.Object && existing.Name == field.Name {
			r.Fields[i] = field
			return
		}
	}
	r.Fields = append(r.Fields, field)
}

func NewRegistry() *Registry {
	r := &Registry{Layers: map[string]LayerRule{
		Manual: {}, Scan: {}, Program: {},
		Model: {InvalidReason: func(o Object, c Candidate) string {
			if c.ValidContext.Withdrawn {
				return "withdrawn"
			}
			if !c.ValidContext.ScopeValid {
				return "scope_invalid"
			}
			return basisReason(o, c)
		}, Prefer: preferModel},
		External: {InvalidReason: externalBasisReason, BySource: true},
	}}

	// 字段依赖次序为完整名、类型、版本说明、显示名。
	add := func(object ObjectType, name string, kind Kind, comparison Comparison, opts ...func(*Field)) {
		f := Field{Object: object, Name: name, Kind: kind, Comparison: comparison, Displayable: true, Editable: true}
		for _, opt := range opts {
			opt(&f)
		}
		r.RegisterField(f)
	}
	layers := func(names ...string) func(*Field) { return func(f *Field) { f.Layers = names } }
	showLayers := func(names ...string) func(*Field) { return func(f *Field) { f.ShowLayers = names } }
	original := func(layer, name string) func(*Field) {
		return func(f *Field) {
			if f.Original == nil {
				f.Original = map[string]string{}
			}
			f.Original[layer] = name
		}
	}
	derive := func(fn func(Object, Rows) *Candidate) func(*Field) { return func(f *Field) { f.Derive = fn } }
	prepare := func(fn func(Candidate) (json.RawMessage, bool)) func(*Field) {
		return func(f *Field) { f.Prepare = fn }
	}
	clue := func(f *Field) { f.Displayable, f.Editable = false, false; f.Layers = []string{Model} }

	scanName := func(f *Field) { f.ScanFallback = scanNameFallback }
	localDisplay := showLayers(Manual, Model, Scan, Program)
	add(Release, "title", Text, Name, original(Model, "album"), scanName)
	add(Release, "album_artist", Text, Name, scanName)
	add(Release, "year", Int, Number)
	add(Release, "release_date", Date, DatePrecision)
	add(Release, "genre", List, WordSet, original(Scan, "genres"), localDisplay)
	add(Release, "label", Text, Name)
	add(Release, "catalog_number", Text, Identifier)
	add(Release, "barcode", Text, Identifier)
	add(Release, "album_types", List, WordSet, original(Model, "album_type"), original(Manual, "album_type"),
		prepare(prepareAlbumTypes), derive(deriveAlbumTypes))
	add(Release, "edition", Text, Name, localDisplay, derive(deriveEdition))
	add(Release, "album_title", Text, Name, layers(Manual, Program),
		original(Manual, "title"), derive(deriveAlbumTitle), func(f *Field) { f.InheritFrom = "title" })
	add(Release, "media_type", Text, Media, layers(Manual, Model, Scan), original(Model, "medium"), prepare(prepareMedia))
	add(Release, "source_type", Text, Word)
	add(Release, "country", Text, Word, original(Model, "region"))
	add(Release, "status", Text, Word)
	add(Release, "packaging", Text, Word)
	add(Release, "language", Text, Word)
	add(Release, "script", Text, Word)
	add(Release, "release_group_title", Text, Name)
	add(Release, "first_release_date", Date, DatePrecision)
	add(Release, "media_formats", List, OrderedWords)
	add(Release, "disc_ids", List, ExactSet)
	add(Release, "artwork", Artwork, Reference, layers(Manual, Scan, External), func(f *Field) {
		f.ScanFallback = func(scan LayerRow, _ Rows) string {
			var value struct{ Fallback bool }
			if json.Unmarshal(scan.Value, &value) == nil && value.Fallback {
				return "numbered_image"
			}
			return ""
		}
	})
	add(Release, "alias", Text, Name, clue)

	add(Track, "title", Text, Name, scanName)
	add(Track, "artist", Text, Name, scanName)
	add(Track, roleCredits, Credits, CreditNames, layers(slices.Concat(rolePartLayers, []string{Scan, External})...),
		showLayers(Scan, External), derive(deriveRoleParts))
	add(Track, "track_number", Text, Position, original(Scan, "position"))
	add(Track, "disc_number", Int, Number, original(Scan, "media.position"))
	add(Track, "duration_ms", Int, Number, original(Scan, "duration_seconds"))
	add(Track, "lyrics", Text, LyricText, layers(Manual, Scan, External), prepare(prepareLyrics))
	add(Track, "isrc", List, IdentifierSet, original(Scan, "cue_isrc"))
	add(Track, "artwork", Artwork, Reference, layers(Manual, Scan, External))
	add(Track, "recording_title", Text, Name)
	add(Track, "works", Works, WorkTitles)
	add(Track, "alias", Text, Name, clue)
	return r
}
