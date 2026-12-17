package fieldresolve_test

import (
	"encoding/json"
	"slices"
	"testing"

	fr "github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/fieldresolve"
)

func TestDisplayAndLocalFirst(t *testing.T) {
	obj := observedObject(fr.Track, "title")
	manual := candidate("title", fr.Manual, `null`)
	model := candidate("title", fr.Model, `"模型标题"`)
	scan := candidate("title", fr.Scan, `"扫描标题"`)
	external := candidate("title", fr.External, `"外部标题"`)
	program := candidate("title", fr.Program, `"程序标题"`)
	staleModel := model
	staleModel.ScanBasis = json.RawMessage(`"旧扫描依据"`)
	for _, tc := range []struct {
		name, displayLayer, displayValue, localLayer, localValue string
		inputs                                                   []fr.Candidate
	}{
		{"manual_clear", fr.Manual, `null`, fr.Manual, `null`, []fr.Candidate{external, scan, model, manual}},
		{"model_is_local", fr.Model, `"模型标题"`, fr.Model, `"模型标题"`, []fr.Candidate{external, scan, model}},
		{"invalid_model_falls_back_to_scan", fr.Scan, `"扫描标题"`, fr.Scan, `"扫描标题"`, []fr.Candidate{external, staleModel, scan}},
		{"external_is_display_only", fr.External, `"外部标题"`, "", "", []fr.Candidate{external}},
		{"program_is_display_only", fr.Program, `"程序标题"`, "", "", []fr.Candidate{program}},
		{"missing_field", "", "", "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := fr.Resolve(obj, tc.inputs)
			requireDisplay(t, rows, "title", tc.displayLayer, tc.displayValue)
			local, ok := rows.LocalFirst("title")
			if ok != (tc.localLayer != "") || local.Layer != tc.localLayer || string(local.Value) != tc.localValue || ok && !local.Valid {
				t.Errorf("本地取值为 %s/%s（存在=%t，有效=%t），期望 %s/%s", local.Layer, local.Value, ok, local.Valid, tc.localLayer, tc.localValue)
			}
		})
	}
}

func TestResolveModelCluesAreLocalOnly(t *testing.T) {
	for _, tc := range []struct {
		kind  fr.ObjectType
		field string
	}{
		{fr.Release, "alias"}, {fr.Track, "alias"},
	} {
		t.Run(string(tc.kind)+"/"+tc.field, func(t *testing.T) {
			rows := fr.Resolve(observedObject(tc.kind, tc.field), []fr.Candidate{
				candidate(tc.field, fr.External, `"外部线索"`),
				candidate(tc.field, fr.Manual, `"人工线索"`),
				candidate(tc.field, fr.Model, `"模型线索"`),
			})
			if len(rows) != 1 || rows[0].Layer != fr.Model || rows[0].Rank != 1 || !rows[0].Valid || rows[0].Shown {
				t.Errorf("期望只保留一条不显示的有效模型线索，得到 %+v", rows)
			}
			requireDisplay(t, rows, tc.field, "", "")
			row, ok := rows.LocalFirst(tc.field)
			if !ok || row.Layer != fr.Model || string(row.Value) != `"模型线索"` {
				t.Errorf("本地线索为 %s/%s（存在=%t），期望 model/模型线索", row.Layer, row.Value, ok)
			}
		})
	}
}

func TestRoleCreditParts(t *testing.T) {
	const field = "role_credits"
	const scanValue = `[{"role":"composer","name":"North & South"}]`
	obj := observedObject(fr.Track, field)
	scan := candidate(field, fr.Scan, scanValue)
	external := candidate(field, fr.External, `[{"role":"composer","name":"外部姓名"}]`)
	model := candidate(field, fr.Model, `[{"role":"composer","name":"模型拆分"}]`)
	manual := candidate(field, fr.Manual, `[{"role":"composer","name":"人工拆分"}]`)
	manualClear := candidate(field, fr.Manual, `null`)
	staleModel := model
	staleModel.ValidContext.Withdrawn = true
	for _, tc := range []struct {
		name, layer string
		inputs      []fr.Candidate
		wantNames   []string
		protect     func(string) bool
	}{
		{"manual_over_model", fr.Manual, []fr.Candidate{external, scan, model, manual}, []string{"人工拆分"}, nil},
		{"model_over_program", fr.Model, []fr.Candidate{external, scan, model}, []string{"模型拆分"}, nil},
		{"program_after_withdrawn_model", fr.Program, []fr.Candidate{external, scan, staleModel}, []string{"North", "South"}, nil},
		{"program_protects_known_name", fr.Program, []fr.Candidate{scan}, []string{"North & South"}, func(name string) bool { return name == "North & South" }},
		{"manual_clear", fr.Manual, []fr.Candidate{external, scan, model, manualClear}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := obj
			obj.ProtectedRoleName = tc.protect
			rows := fr.Resolve(obj, tc.inputs)
			requireDisplay(t, rows, field, fr.Scan, scanValue)
			row, ok := rows.RoleCreditParts()
			if !ok || row.Layer != tc.layer || !row.Valid || row.Shown {
				t.Fatalf("拆分行为 %s/%s（存在=%t，有效=%t，显示=%t），期望 %s 层中的有效非显示行", row.Layer, row.Value, ok, row.Valid, row.Shown, tc.layer)
			}
			if tc.wantNames == nil && string(row.Value) != "null" {
				t.Errorf("人工清空应保留 JSON null，得到 %s", row.Value)
			}
			if tc.layer == fr.Program && row.Source != "role_credit_split" {
				t.Errorf("程序拆分来源为 %q，期望 role_credit_split", row.Source)
			}
			var parts []fr.Credit
			if err := json.Unmarshal(row.Value, &parts); err != nil {
				t.Fatalf("署名拆分 JSON %s 无法解码：%v", row.Value, err)
			}
			var names []string
			for _, part := range parts {
				if part.Role != "composer" {
					t.Errorf("拆分后 %q 的角色为 %q，期望 composer", part.Name, part.Role)
				}
				names = append(names, part.Name)
			}
			if !slices.Equal(names, tc.wantNames) {
				t.Errorf("拆分姓名为 %q，期望 %q", names, tc.wantNames)
			}
		})
	}
	t.Run("external_relationship_without_local_text", func(t *testing.T) {
		rows := fr.Resolve(obj, []fr.Candidate{external})
		requireDisplay(t, rows, field, fr.External, string(external.Value))
		if row, ok := rows.RoleCreditParts(); ok {
			t.Errorf("只有外部关系时应无拆分，得到 %s/%s", row.Layer, row.Value)
		}
		if len(rows) != 1 || rows[0].Layer != fr.External || !rows[0].Valid || !rows[0].Shown {
			t.Errorf("应保留一条有效显示的外部关系，得到 %+v", rows)
		}
	})
}
