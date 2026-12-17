// Package fieldresolve 按发行或曲目的字段声明推导各层取值。默认层序为人工、模型、
// 扫描、外部、程序。人工显式清空仍有效；模型和外部有已存扫描依据时须与当前值匹配，模型还须
// 属于当前有效范围且未撤回。有效模型引文中标签优先，其次取最新记录。
// NewRegistry 返回独立声明表；注册字段或层、调整字段的 Layers 后重新 Resolve
// 即可使用新规则。依赖其他显示字段的推导声明排在依赖项之后。
package fieldresolve

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/i18n"
)

type ObjectType string

const (
	Release ObjectType = "release"
	Track   ObjectType = "track"

	Manual   = "manual"
	Model    = "model"
	Scan     = "scan"
	External = "external"
	Program  = "program"
)

type Object struct {
	Type ObjectType
	// ScanBasis 按统一字段名提供当前依据；JSON null 表示扫描时确实没有该字段。
	ScanBasis      map[string]json.RawMessage
	CompletedScope bool
	ExternalOrder  []string
	// ProtectedRoleName 由调用方依据本批主署名和已知艺人对应判断整体姓名。
	ProtectedRoleName func(string) bool
}

// ValidContext 对应公共视图的 valid_context JSON 列。Sequence 为修正记录递增 id。
type ValidContext struct {
	RawCategory bool  `json:"raw_category,omitempty"`
	ScopeValid  bool  `json:"scope_valid"`
	Withdrawn   bool  `json:"withdrawn"`
	Sequence    int64 `json:"sequence"`
}

func (v *ValidContext) Scan(src any) error {
	*v = ValidContext{}
	switch data := src.(type) {
	case nil:
		return nil
	case []byte:
		return json.Unmarshal(data, v)
	case string:
		return json.Unmarshal([]byte(data), v)
	default:
		return fmt.Errorf("valid_context 需要 JSON，收到 %T", src)
	}
}

// Candidate 对应 catalog_layer_values 的一行。调用方按对象分组后推导。
type Candidate struct {
	ReleaseID    string          `json:"release_id"`
	TrackID      *string         `json:"track_id"`
	Field        string          `json:"field"`
	Layer        string          `json:"layer"`
	Source       string          `json:"source"`
	Value        json.RawMessage `json:"value"`
	Evidence     json.RawMessage `json:"evidence"`
	ScanBasis    json.RawMessage `json:"scan_basis"`
	OperationID  *string         `json:"operation_id"`
	ValidContext ValidContext    `json:"valid_context"`
}

type LayerRow struct {
	Field       string          `json:"field"`
	Layer       string          `json:"layer"`
	Source      string          `json:"source"`
	Rank        int             `json:"rank"`
	Value       json.RawMessage `json:"value"`
	Valid       bool            `json:"valid"`
	Shown       bool            `json:"shown"`
	Evidence    json.RawMessage `json:"evidence"`
	OperationID *string         `json:"operation_id"`
}

type Rows []LayerRow

func (rows Rows) Display(field string) (LayerRow, bool) {
	for _, row := range rows {
		if row.Field == field && row.Shown {
			return row, true
		}
	}
	return LayerRow{}, false
}

func (rows Rows) LocalFirst(field string) (LayerRow, bool) {
	return rows.first(field, Manual, Model, Scan)
}

func (rows Rows) first(field string, layers ...string) (LayerRow, bool) {
	for _, row := range rows {
		if row.Field == field && row.Valid && slices.Contains(layers, row.Layer) {
			return row, true
		}
	}
	return LayerRow{}, false
}

// RoleCreditParts 返回角色署名拆分；显示值优先采用扫描原文，其后采用有效外部署名。
func (rows Rows) RoleCreditParts() (LayerRow, bool) {
	return rows.first(roleCredits, rolePartLayers...)
}

// LayerRule 控制候选有效性、同层择优与是否按来源分别保留行。
type LayerRule struct {
	Valid         func(Object, Candidate) bool
	InvalidReason func(Object, Candidate) string
	Prefer        func(candidate, current Candidate) bool
	BySource      bool
}

type Registry struct {
	Fields []Field
	Layers map[string]LayerRule
}

func (r *Registry) RegisterLayer(name string, rule LayerRule) { r.Layers[name] = rule }

func (r *Registry) Field(object ObjectType, name string) (Field, bool) {
	for _, field := range r.Fields {
		if field.Object == object && field.Name == name {
			return field, true
		}
	}
	return Field{}, false
}

var builtins = NewRegistry()

func Resolve(object Object, inputs []Candidate) Rows { return builtins.Resolve(object, inputs) }

func (r *Registry) Resolve(object Object, inputs []Candidate) Rows {
	type key struct{ field, layer string }
	byField := make(map[key][]Candidate)
	for _, c := range inputs {
		k := key{c.Field, c.Layer}
		byField[k] = append(byField[k], c)
	}

	var rows Rows
	for _, f := range r.Fields {
		if f.Object != object.Type {
			continue
		}
		var candidates []Candidate
		for _, layer := range f.Layers {
			candidates = append(candidates, byField[key{f.Name, layer}]...)
			if alias := f.Original[layer]; alias != "" && alias != f.Name {
				candidates = append(candidates, byField[key{alias, layer}]...)
			}
		}
		start := len(rows)
		rows = append(rows, r.fieldRows(f, object, candidates)...)
		if f.Derive != nil {
			if derived := f.Derive(object, rows); derived != nil {
				shown, _ := rows[start:].Display(f.Name)
				if f.InheritFrom == "" || !bytes.Equal(derived.Value, shown.Value) {
					rows = append(rows[:start], r.fieldRows(f, object, append(candidates, *derived))...)
				}
			} else if f.InheritFrom != "" {
				if original, ok := rows[:start].Display(f.InheritFrom); ok {
					rows = append(rows[:start], f.inheritTitle(rows[start:], original)...)
				}
			}
		}
	}
	return rows
}

// 没有单独指定显示名时，沿用完整标题的来源和出处。
func (f Field) inheritTitle(rows Rows, original LayerRow) Rows {
	inherited := original
	inherited.Field = f.Name
	inherited.Rank = len(f.Layers)
	description := i18n.T("与完整原名相同", "Same as the full original title.")
	inherited.Evidence = encode(struct {
		InheritedFrom   string          `json:"inherited_from"`
		Description     string          `json:"description"`
		DescriptionI18n i18n.Text       `json:"description_i18n"`
		Original        json.RawMessage `json:"original,omitempty"`
	}{original.Field, description.Zh, description, original.Evidence})
	for i, row := range rows {
		if row.Layer == inherited.Layer && row.Source == inherited.Source {
			if row.Valid {
				if row.Shown && bytes.Equal(row.Value, inherited.Value) && reflect.DeepEqual(row.OperationID, inherited.OperationID) {
					rows[i].Evidence = inherited.Evidence
				}
				return rows
			}
			rows = slices.Delete(rows, i, i+1)
			break
		}
	}
	shown, ok := rows.Display(f.Name)
	if ok && bytes.Equal(shown.Value, inherited.Value) {
		return rows
	}
	inherited.Shown = !ok
	return append(rows, inherited)
}

type choice struct {
	row   LayerRow
	input Candidate
}

func (r *Registry) fieldRows(f Field, obj Object, candidates []Candidate) Rows {
	var rows Rows
	for i, layer := range f.Layers {
		rule, registered := r.Layers[layer]
		if registered {
			rows = append(rows, rule.selectRows(f, obj, layer, i+1, candidates)...)
		}
	}
	if f.ScanFallback != nil {
		f.rankScanFallback(rows)
	}
	for i := range rows {
		row := &rows[i]
		if row.Valid && f.Displayable && (f.ShowLayers == nil || slices.Contains(f.ShowLayers, row.Layer)) {
			row.Shown = true
			break
		}
	}
	return rows
}

// 保留扫描值及其有效性，只将该层移到外部层之后。其余层和外部来源之间的顺序沿用声明。
func (f Field) rankScanFallback(rows Rows) {
	for i := range rows {
		row := &rows[i]
		if row.Layer != Scan || !row.Valid {
			continue
		}
		reason := f.ScanFallback(*row, rows)
		if reason == "" {
			return
		}
		var evidence map[string]json.RawMessage
		if len(row.Evidence) > 0 && json.Unmarshal(row.Evidence, &evidence) != nil {
			evidence = map[string]json.RawMessage{"observation": row.Evidence}
		}
		if evidence == nil {
			evidence = make(map[string]json.RawMessage)
		}
		evidence["fallback_reason"] = encode(reason)
		row.Evidence = encode(evidence)

		from, to := row.Rank, slices.Index(f.Layers, External)+1
		if from >= to {
			return
		}
		for j := range rows {
			if rows[j].Rank > from && rows[j].Rank <= to {
				rows[j].Rank--
			}
		}
		row.Rank = to
		slices.SortStableFunc(rows, func(a, b LayerRow) int { return cmp.Compare(a.Rank, b.Rank) })
		return
	}
}

func (rule LayerRule) selectRows(f Field, obj Object, layer string, rank int, candidates []Candidate) Rows {
	slots := make(map[string]choice)
	for _, c := range candidates {
		if c.Layer != layer {
			continue
		}
		v, valid := f.value(c)
		c.Field = f.Name
		reason := ""
		if rule.InvalidReason != nil {
			reason = rule.InvalidReason(obj, c)
		}
		if reason == "" && (!valid || (rule.Valid != nil && !rule.Valid(obj, c))) {
			reason = "invalid_value"
		}
		valid = reason == ""
		source := ""
		if rule.BySource {
			source = c.Source
		}
		old, found := slots[source]
		if found {
			prefer := valid && !old.row.Valid
			if valid == old.row.Valid && rule.Prefer != nil {
				prefer = rule.Prefer(c, old.input)
			}
			if !prefer {
				continue
			}
		}
		row := LayerRow{Field: f.Name, Layer: layer, Source: c.Source, OperationID: c.OperationID,
			Value: v, Evidence: c.Evidence, Rank: rank, Valid: valid}
		if !valid {
			row.Evidence = encode(struct {
				Reason   string          `json:"invalid_reason"`
				Original json.RawMessage `json:"original,omitempty"`
			}{reason, c.Evidence})
		}
		slots[source] = choice{row, c}
	}
	rows := make(Rows, 0, len(slots))
	for _, selected := range slots {
		rows = append(rows, selected.row)
	}
	sortLayerSources(rows, layer, obj.ExternalOrder)
	return rows
}

func basisReason(obj Object, c Candidate) string {
	if sameBasis(obj, c) {
		return ""
	}
	return "stale"
}

// 有快照的外部字段由具体版本对应持有，对应撤下时一并移除。
func externalBasisReason(obj Object, c Candidate) string {
	if obj.Type == Track && c.Field == "lyrics" {
		// 本地歌词没有可显示的行时，仍可使用这首曲目已有的在线歌词。
		if _, usable := prepareLyrics(Candidate{Value: obj.ScanBasis[c.Field]}); !usable {
			return ""
		}
	}
	var evidence struct {
		SnapshotID string `json:"snapshot_id"`
	}
	if json.Unmarshal(c.Evidence, &evidence) == nil && evidence.SnapshotID != "" {
		return ""
	}
	return basisReason(obj, c)
}

func sameBasis(obj Object, c Candidate) bool {
	current := obj.ScanBasis[c.Field]
	if len(c.ScanBasis) == 0 {
		return true
	}
	if len(current) == 0 {
		return false
	}
	if bytes.Equal(current, c.ScanBasis) {
		return true
	}
	var a, b any
	left, right := json.NewDecoder(bytes.NewReader(current)), json.NewDecoder(bytes.NewReader(c.ScanBasis))
	left.UseNumber()
	right.UseNumber()
	return left.Decode(&a) == nil && right.Decode(&b) == nil && reflect.DeepEqual(a, b)
}

func preferModel(a, b Candidate) bool {
	tag := func(c Candidate) bool {
		var sources []struct{ Tag string }
		if json.Unmarshal(c.Evidence, &sources) != nil {
			return false
		}
		return slices.ContainsFunc(sources, func(s struct{ Tag string }) bool { return s.Tag != "" })
	}
	if x, y := tag(a), tag(b); x != y {
		return x
	}
	return a.ValidContext.Sequence > b.ValidContext.Sequence
}
