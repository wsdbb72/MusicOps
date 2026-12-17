package fieldresolve

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/textnorm"
	"golang.org/x/text/unicode/norm"
)

type Credit struct {
	Role string `json:"role"`
	Name string `json:"name"`
	MBID string `json:"mbid,omitempty"`
}

type Work struct {
	Title   string   `json:"title"`
	MBID    string   `json:"mbid,omitempty"`
	Credits []Credit `json:"credits"`
}

type ArtworkRef struct {
	Ref string `json:"ref"`
}

type Comparison string

const (
	Name          Comparison = "name"
	Word          Comparison = "word"
	Identifier    Comparison = "identifier"
	Position      Comparison = "position"
	Media         Comparison = "media"
	LyricText     Comparison = "lyrics"
	Number        Comparison = "number"
	DatePrecision Comparison = "date_precision"
	WordSet       Comparison = "word_set"
	OrderedWords  Comparison = "ordered_words"
	ExactSet      Comparison = "exact_set"
	IdentifierSet Comparison = "identifier_set"
	CreditNames   Comparison = "credits"
	WorkTitles    Comparison = "works"
	Reference     Comparison = "reference"
)

func (f Field) value(c Candidate) (json.RawMessage, bool) {
	if isNull(c.Value) {
		return c.Value, c.Layer == Manual
	}
	raw := c.Value
	if f.Prepare != nil {
		var ok bool
		raw, ok = f.Prepare(c)
		if !ok {
			return c.Value, false
		}
	}
	_, ok := f.decode(raw)
	return raw, ok
}

func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

func nonblank(value string) bool { return strings.TrimSpace(value) != "" }

func validCredit(c Credit) bool { return nonblank(c.Role) && nonblank(c.Name) }

func (f Field) decode(raw json.RawMessage) (any, bool) {
	if f.Comparison == OrderedWords {
		// 介质格式允许某张碟的格式未知，空字符串保留其位置。
		var slots []*string
		if json.Unmarshal(raw, &slots) != nil || len(slots) == 0 {
			return nil, false
		}
		values := make([]string, len(slots))
		for i, slot := range slots {
			if slot == nil {
				return nil, false
			}
			values[i] = *slot
		}
		return values, true
	}
	return f.Kind.decode(raw)
}

func (kind Kind) decode(raw json.RawMessage) (any, bool) {
	if isNull(raw) {
		return nil, false
	}
	switch kind {
	case Text, Date:
		var value string
		ok := json.Unmarshal(raw, &value) == nil && nonblank(value) && (kind != Date || metadata.ValidDate(value))
		return value, ok
	case Int:
		var value int64
		err := json.Unmarshal(raw, &value)
		return value, err == nil
	case List:
		var values []string
		ok := json.Unmarshal(raw, &values) == nil && len(values) > 0 && !slices.ContainsFunc(values, func(v string) bool { return !nonblank(v) })
		return values, ok
	case Artwork:
		var value ArtworkRef
		ok := json.Unmarshal(raw, &value) == nil && nonblank(value.Ref)
		return value, ok
	case Credits:
		var values []Credit
		ok := json.Unmarshal(raw, &values) == nil && len(values) > 0 && !slices.ContainsFunc(values, func(c Credit) bool { return !validCredit(c) })
		return values, ok
	case Works:
		var values []Work
		ok := json.Unmarshal(raw, &values) == nil && len(values) > 0 && !slices.ContainsFunc(values, func(w Work) bool {
			return !nonblank(w.Title) || slices.ContainsFunc(w.Credits, func(c Credit) bool { return !validCredit(c) })
		})
		return values, ok
	}
	return nil, false
}

func scanDateFallback(scan LayerRow, rows Rows) string {
	first, ok := rows.first(scan.Field, External)
	if !ok {
		return ""
	}
	var local, external string
	if json.Unmarshal(scan.Value, &local) == nil && json.Unmarshal(first.Value, &external) == nil && strings.HasPrefix(external, local+"-") {
		return "less_precise"
	}
	return ""
}

// Equal 按字段声明比较显示值与外部值，保留原行的精度、拼写、顺序和出处。
func (f Field) Equal(left, right json.RawMessage) bool {
	if isNull(left) || isNull(right) {
		return isNull(left) && isNull(right)
	}
	a, ok := f.decode(left)
	b, valid := f.decode(right)
	if !ok || !valid {
		return false
	}
	if f.Comparison == DatePrecision {
		first, second := a.(string), b.(string)
		length := min(len(first), len(second))
		return first[:length] == second[:length]
	}
	return reflect.DeepEqual(f.Comparison.key(a), f.Comparison.key(b))
}

func nameKey(value string) string {
	value = norm.NFKC.String(value)
	if key := textnorm.MergeKey(value); key != "" {
		return key
	}
	return metadata.GenreKey(value)
}

func identifierKey(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.Is(unicode.Pd, r) || r == '−' {
			return -1
		}
		return r
	}, metadata.GenreKey(value))
}

func (c Comparison) key(value any) any {
	switch v := value.(type) {
	case string:
		switch c {
		case Name:
			return nameKey(v)
		case Identifier:
			return identifierKey(v)
		case Media:
			return metadata.NormalizeMediaType(metadata.GenreKey(v))
		case Position:
			word := metadata.GenreKey(v)
			if n, err := strconv.ParseUint(word, 10, 64); err == nil {
				return strconv.FormatUint(n, 10)
			}
			return word
		case LyricText:
			text, _ := metadata.NormalizeLyrics(v)
			return text
		default:
			return metadata.GenreKey(v)
		}
	case []string:
		for i, s := range v {
			switch c {
			case IdentifierSet:
				v[i] = identifierKey(s)
			case ExactSet:
				v[i] = strings.TrimSpace(s)
			default:
				v[i] = metadata.GenreKey(s)
			}
		}
		if c == OrderedWords {
			return v
		}
		slices.Sort(v)
		return slices.Compact(v)
	case []Credit:
		return creditKeys(v)
	case []Work:
		keys := make([]string, 0, len(v))
		for _, w := range v {
			keys = append(keys, string(encode([]any{nameKey(w.Title), creditKeys(w.Credits)})))
		}
		slices.Sort(keys)
		return slices.Compact(keys)
	default:
		return v
	}
}

func creditKeys(credits []Credit) []string {
	keys := make([]string, 0, len(credits))
	for _, c := range credits {
		keys = append(keys, string(encode([2]string{metadata.GenreKey(c.Role), nameKey(c.Name)})))
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// ManualValue 按字段声明校验人工设值，返回统一编码所对应的 Go 值。
func (f Field) ManualValue(raw json.RawMessage) (any, bool) {
	if !f.Editable || isNull(raw) {
		return nil, false
	}
	if f.Prepare != nil {
		var ok bool
		raw, ok = f.Prepare(Candidate{Field: f.Name, Layer: Manual, Value: raw})
		if !ok {
			return nil, false
		}
	}
	v, ok := f.decode(raw)
	if !ok {
		return nil, false
	}
	switch x := v.(type) {
	case string:
		if f.Comparison == Media {
			return metadata.NormalizeMediaType(x), ok
		}
	case int64:
		return int(x), ok
	case []Credit:
		normalizeRoles(x)
	case []Work:
		for i := range x {
			if x[i].Credits == nil {
				return nil, false
			}
			normalizeRoles(x[i].Credits)
		}
	}
	return v, ok
}

func normalizeRoles(credits []Credit) {
	for i := range credits {
		credits[i].Role = strings.ToLower(strings.TrimSpace(credits[i].Role))
		credits[i].Name = strings.TrimSpace(credits[i].Name)
	}
}
