package fieldresolve

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

// 仅对包内已经限定类型的 JSON 值编码。
func encode(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func prepareMedia(c Candidate) (json.RawMessage, bool) {
	if c.Layer != Model {
		return c.Value, true
	}
	var value string
	if json.Unmarshal(c.Value, &value) != nil {
		return c.Value, false
	}
	if c.ValidContext.RawCategory && metadata.MediaFamily(value) == "" {
		return encode(metadata.NormalizeValue(value)), true
	}
	return encode(metadata.NormalizeMediaType(value)), true
}

// 旧槽位名和统一名都使用合同的字符串数组编码。不能显示的模型类型保留原值。
func prepareAlbumTypes(c Candidate) (json.RawMessage, bool) {
	if c.Layer != Model {
		return c.Value, true
	}
	var values []string
	if json.Unmarshal(c.Value, &values) != nil {
		return c.Value, false
	}
	canonical, valid := metadata.NormalizeAlbumTypes(values)
	if !valid && c.ValidContext.RawCategory && len(values) == 1 {
		return encode([]string{metadata.NormalizeValue(values[0])}), true
	}
	if !valid || len(canonical) == 0 {
		return c.Value, false
	}
	return encode(canonical), true
}

func prepareLyrics(c Candidate) (json.RawMessage, bool) {
	var raw string
	if json.Unmarshal(c.Value, &raw) != nil {
		return c.Value, false
	}
	text, ok := metadata.NormalizeLyrics(raw)
	if !ok {
		return c.Value, false
	}
	_, ok = metadata.ParseLyrics(text)
	return encode(text), ok
}

type inputRef struct {
	Field  string `json:"field"`
	Layer  string `json:"layer"`
	Source string `json:"source,omitempty"`
}

func programValue(field, rule string, value any, inputs ...LayerRow) *Candidate {
	refs := make([]inputRef, 0, len(inputs))
	for _, in := range inputs {
		if in.Valid {
			refs = append(refs, inputRef{in.Field, in.Layer, in.Source})
		}
	}
	return &Candidate{Field: field, Layer: Program, Source: rule, Value: encode(value), Evidence: encode(refs)}
}

func displayValue[T any](rows Rows, field string) (LayerRow, T) {
	row, ok := rows.Display(field)
	var value T
	if ok {
		_ = json.Unmarshal(row.Value, &value)
	}
	return row, value
}

func deriveAlbumTypes(obj Object, rows Rows) *Candidate {
	if _, ok := rows.Display("album_types"); ok || obj.CompletedScope {
		return nil
	}
	title, name := displayValue[string](rows, "title")
	_, _, types := metadata.AlbumDisplay(name, nil, nil, true)
	if len(types) == 0 {
		return nil
	}
	return programValue("album_types", "album_display", types, title)
}

func deriveEdition(obj Object, rows Rows) *Candidate {
	if _, ok := rows.Display("edition"); ok || obj.CompletedScope {
		return nil
	}
	title, name := displayValue[string](rows, "title")
	typeRow, types := displayValue[[]string](rows, "album_types")
	_, edition, inferred := metadata.AlbumDisplay(name, nil, types, true)
	// 类型已先推导。若人工清空类型，不可借函数内部猜出的类型越过末尾后缀。
	if edition == nil || !slices.Equal(inferred, types) {
		return nil
	}
	return programValue("edition", "album_display", *edition, title, typeRow)
}

func deriveAlbumTitle(_ Object, rows Rows) *Candidate {
	title, name := displayValue[string](rows, "title")
	if name == "" {
		return nil
	}
	typeRow, types := displayValue[[]string](rows, "album_types")
	editionRow, edition := displayValue[*string](rows, "edition")
	display, _, _ := metadata.AlbumDisplay(name, edition, types, false)
	if display == name {
		return nil
	}
	return programValue("album_title", "album_display", display, title, editionRow, typeRow)
}

func deriveRoleParts(obj Object, rows Rows) *Candidate {
	scan, ok := rows.first(roleCredits, Scan)
	if !ok {
		return nil
	}
	var credits []Credit
	if json.Unmarshal(scan.Value, &credits) != nil {
		return nil
	}
	var parts []Credit
	for _, credit := range credits {
		for _, name := range metadata.CanonicalArtistNames(credit.Name) {
			names := []string{name}
			if obj.ProtectedRoleName == nil || !obj.ProtectedRoleName(name) {
				names = metadata.SplitRoleCreditNames(name)
			}
			for _, part := range names {
				c := credit
				c.Name = strings.TrimSpace(part)
				if c.Name != credit.Name {
					c.MBID = ""
				}
				parts = append(parts, c)
			}
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return programValue(roleCredits, "role_credit_split", parts, scan)
}
