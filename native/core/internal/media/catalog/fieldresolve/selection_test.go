package fieldresolve_test

import (
	"encoding/json"
	"slices"
	"testing"

	fr "github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/fieldresolve"
)

func TestResolveInvalidCandidateFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name, field, layer, value, basis, current string
		context                                   fr.ValidContext
		fallbackLayer, fallbackValue              string
	}{
		{"model_stale_basis", "title", fr.Model, `"旧模型值"`, `"旧扫描值"`, observed, fr.ValidContext{ScopeValid: true}, fr.Scan, `"新扫描值"`},
		{"external_stale_basis", "title", fr.External, `"旧外部值"`, `"旧扫描值"`, observed, fr.ValidContext{}, fr.Program, `"兜底值"`},
		{"model_missing_current_basis", "title", fr.Model, `"模型值"`, `null`, "", fr.ValidContext{ScopeValid: true}, fr.Scan, `"扫描值"`},
		{"external_missing_current_basis", "title", fr.External, `"外部值"`, `null`, "", fr.ValidContext{}, fr.Program, `"兜底值"`},
		{"model_scope_invalid", "title", fr.Model, `"模型值"`, observed, observed, fr.ValidContext{ScopeValid: false}, fr.Scan, `"扫描值"`},
		{"model_withdrawn", "title", fr.Model, `"模型值"`, observed, observed, fr.ValidContext{ScopeValid: true, Withdrawn: true}, fr.Scan, `"扫描值"`},
		{"scan_whitespace", "title", fr.Scan, `" \t　"`, "", observed, fr.ValidContext{}, fr.External, `"外部补值"`},
		{"external_whitespace", "title", fr.External, `" \t　"`, observed, observed, fr.ValidContext{}, fr.Program, `"兜底值"`},
		{"scan_empty_list", "isrc", fr.Scan, `[]`, "", observed, fr.ValidContext{}, fr.External, `["ZZAAA2600001"]`},
		{"external_empty_list", "isrc", fr.External, `[]`, observed, observed, fr.ValidContext{}, fr.Program, `["ZZAAA2600002"]`},
		{"external_null", "title", fr.External, `null`, observed, observed, fr.ValidContext{}, fr.Program, `"兜底值"`},
		{"scan_lyrics_metadata_only", "lyrics", fr.Scan, `"[ti:标题]\n[ar:艺人]"`, "", observed, fr.ValidContext{}, fr.External, `"外部歌词"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := observedObject(fr.Track)
			if tc.current != "" {
				obj.ScanBasis[tc.field] = json.RawMessage(tc.current)
			}
			rejected := candidate(tc.field, tc.layer, tc.value)
			rejected.ScanBasis, rejected.ValidContext = json.RawMessage(tc.basis), tc.context
			fallback := candidate(tc.field, tc.fallbackLayer, tc.fallbackValue)
			rows := fr.Resolve(obj, []fr.Candidate{fallback, rejected})
			if len(rows) != 2 {
				t.Fatalf("期望无效行和回落行各保留一条，得到 %+v", rows)
			}
			if row := rows[0]; row.Layer != tc.layer || row.Valid || row.Shown || string(row.Value) != tc.value {
				t.Errorf("无效候选 %s/%s 的行是 %+v，期望保留原值且有效和显示标记均为 false", tc.layer, tc.value, row)
			}
			requireDisplay(t, rows, tc.field, tc.fallbackLayer, tc.fallbackValue)
		})
	}
}

func TestResolveMatchingScanBasis(t *testing.T) {
	for _, tc := range []struct {
		name, current, saved string
	}{
		{"missing_saved_basis", observed, ""},
		{"observed_null", `null`, `null`},
		{"json_object_order_and_whitespace", observed, `{ "revision": 2, "tag": "扫描原文" }`},
	} {
		for _, layer := range []string{fr.Model, fr.External} {
			t.Run(tc.name+"/"+layer, func(t *testing.T) {
				obj := fr.Object{Type: fr.Track, ScanBasis: map[string]json.RawMessage{"title": json.RawMessage(tc.current)}}
				input := candidate("title", layer, `"补值"`)
				input.ScanBasis = json.RawMessage(tc.saved)
				requireDisplay(t, fr.Resolve(obj, []fr.Candidate{input}), "title", layer, `"补值"`)
			})
		}
	}
}

func TestResolveModelSelection(t *testing.T) {
	const path = `[{"file_id":"file-1","quote":"路径引文"}]`
	const emptyTag = `[{"tag":"","file_id":"file-1","quote":"路径引文"}]`
	const tag = `[{"file_id":"file-1","quote":"路径引文"},{"file_id":"file-1","tag":"TITLE","quote":"标签引文"}]`
	for _, tc := range []struct {
		name, firstEvidence, secondEvidence string
		firstSequence, secondSequence       int64
		secondWithdrawn                     bool
		wantSecond                          bool
	}{
		{"tag_beats_newer_path", tag, path, 1, 9, false, false},
		{"newest_tag_wins", tag, tag, 1, 9, false, true},
		{"empty_tag_uses_sequence", emptyTag, path, 1, 9, false, true},
		{"valid_path_beats_withdrawn_tag", path, tag, 1, 9, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := observedObject(fr.Track, "title")
			first := candidate("title", fr.Model, `"第一条修正"`)
			first.Source = "first-model"
			first.Evidence = json.RawMessage(tc.firstEvidence)
			first.ValidContext.Sequence = tc.firstSequence
			firstOp := "00000000-0000-4000-8000-000000000001"
			first.OperationID = &firstOp
			second := candidate("title", fr.Model, `"第二条修正"`)
			second.Source = "second-model"
			second.Evidence = json.RawMessage(tc.secondEvidence)
			second.ValidContext.Sequence = tc.secondSequence
			second.ValidContext.Withdrawn = tc.secondWithdrawn
			secondOp := "00000000-0000-4000-8000-000000000002"
			second.OperationID = &secondOp
			want := first
			if tc.wantSecond {
				want = second
			}
			for _, candidates := range [][]fr.Candidate{{first, second}, {second, first}} {
				rows := fr.Resolve(obj, candidates)
				if len(rows) != 1 {
					t.Fatalf("模型层应选出一条候选，得到 %+v", rows)
				}
				row := requireDisplay(t, rows, "title", fr.Model, string(want.Value))
				if row.Source != want.Source || string(row.Evidence) != string(want.Evidence) || row.OperationID == nil || *row.OperationID != *want.OperationID {
					t.Errorf("模型行的来源、引文、操作为 %q、%s、%v，期望 %q、%s、%s", row.Source, row.Evidence, row.OperationID, want.Source, want.Evidence, *want.OperationID)
				}
			}
		})
	}
}

func TestResolveExternalSources(t *testing.T) {
	obj := observedObject(fr.Track, "title")
	musicBrainz := candidate("title", fr.External, `"MusicBrainz 标题"`)
	musicBrainz.Source = "musicbrainz"
	stale := candidate("title", fr.External, `"已过期标题"`)
	stale.Source, stale.ScanBasis = "a-stale-source", json.RawMessage(`"旧扫描值"`)
	other := candidate("title", fr.External, `"其他标题"`)
	other.Source = "z-source"
	inputs := []fr.Candidate{other, musicBrainz, stale}
	for _, tc := range []struct {
		name, winner, source, value string
		inputs                      []fr.Candidate
	}{
		{"first_valid_source", fr.External, "musicbrainz", `"MusicBrainz 标题"`, inputs},
		{"model_hides_all_external_sources", fr.Model, fr.Model, `"模型标题"`, append(slices.Clone(inputs), candidate("title", fr.Model, `"模型标题"`))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := fr.Resolve(obj, tc.inputs)
			if len(rows) != len(tc.inputs) {
				t.Fatalf("每个外部来源都应保留一行，得到 %+v", rows)
			}
			if row := requireDisplay(t, rows, "title", tc.winner, tc.value); row.Source != tc.source {
				t.Errorf("显示来源为 %q，期望 %q", row.Source, tc.source)
			}
			for i, want := range []fr.Candidate{stale, musicBrainz, other} {
				row := rows[len(rows)-len(inputs)+i]
				if row.Source != want.Source || row.Layer != fr.External || row.Rank != 4 || string(row.Value) != string(want.Value) ||
					row.Valid != (i != 0) || row.Shown != (tc.winner == fr.External && i == 1) {
					t.Errorf("第 %d 条外部行为 %+v，期望来源 %q、层序 4、值 %s、有效=%t、显示=%t", i+1, row, want.Source, want.Value, i != 0, tc.winner == fr.External && i == 1)
				}
			}
		})
	}
}

func TestResolveScanDatePrecisionFallback(t *testing.T) {
	const day = `"2014-01-19"`
	for _, tc := range []struct {
		name, field, scan, first, second string
		firstStale                       bool
		wantLayer, wantValue, wantSource string
		wantReason                       string
	}{
		{"year_to_day", "release_date", `"2014"`, day, "", false, fr.External, day, "a-source", "less_precise"},
		{"month_to_day", "release_date", `"2014-01"`, day, "", false, fr.External, day, "a-source", "less_precise"},
		{"different_year", "release_date", `"2013"`, day, "", false, fr.Scan, `"2013"`, fr.Scan, ""},
		{"same_day", "release_date", day, day, "", false, fr.Scan, day, fr.Scan, ""},
		{"different_day", "release_date", day, `"2014-02-01"`, "", false, fr.Scan, day, fr.Scan, ""},
		{"prefix_without_hyphen", "release_date", `"2014"`, `"20140"`, "", false, fr.Scan, `"2014"`, fr.Scan, ""},
		{"first_valid_source_does_not_match", "release_date", `"2014-01"`, `"2014-02-19"`, day, false, fr.Scan, `"2014-01"`, fr.Scan, ""},
		{"skip_stale_source", "release_date", `"2014-01"`, `"2014-02-19"`, day, true, fr.External, day, "z-source", "less_precise"},
		{"first_release_date", "first_release_date", `"2014"`, day, "", false, fr.External, day, "a-source", "less_precise"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scan := candidate(tc.field, fr.Scan, tc.scan)
			scan.Evidence = json.RawMessage(`{"rule_id":"synthetic"}`)
			first := candidate(tc.field, fr.External, tc.first)
			first.Source = "a-source"
			if tc.firstStale {
				first.ScanBasis = json.RawMessage(`"旧扫描依据"`)
			}
			inputs := []fr.Candidate{scan, first}
			if tc.second != "" {
				second := candidate(tc.field, fr.External, tc.second)
				second.Source = "z-source"
				inputs = append([]fr.Candidate{second}, inputs...)
			}
			rows := fr.Resolve(observedObject(fr.Release, tc.field), inputs)
			shown := requireDisplay(t, rows, tc.field, tc.wantLayer, tc.wantValue)
			if shown.Source != tc.wantSource {
				t.Errorf("显示来源为 %q，期望 %q", shown.Source, tc.wantSource)
			}
			scanRow, ok := rows.LocalFirst(tc.field)
			if !ok || scanRow.Layer != fr.Scan || string(scanRow.Value) != tc.scan || scanRow.Shown != (tc.wantLayer == fr.Scan) {
				t.Fatalf("扫描原值应保留，得到 %+v", scanRow)
			}
			var evidence struct {
				RuleID         string `json:"rule_id"`
				FallbackReason string `json:"fallback_reason"`
			}
			if err := json.Unmarshal(scanRow.Evidence, &evidence); err != nil {
				t.Fatal(err)
			}
			if evidence.RuleID != "synthetic" || evidence.FallbackReason != tc.wantReason {
				t.Errorf("扫描出处为 %s，期望保留规则并记录回退原因 %q", scanRow.Evidence, tc.wantReason)
			}
			for _, row := range rows {
				if row.Layer != fr.External {
					continue
				}
				if tc.wantReason == "" && row.Rank <= scanRow.Rank || tc.wantReason != "" && row.Rank >= scanRow.Rank {
					t.Errorf("扫描行层序为 %d，外部行层序为 %d，回退原因为 %q", scanRow.Rank, row.Rank, tc.wantReason)
				}
				if row.Source == first.Source && row.Valid != (!tc.firstStale && tc.name != "prefix_without_hyphen") {
					t.Errorf("第一条外部行的有效性不符：%+v", row)
				}
			}
		})
	}
}

func TestResolveScanDatePrecisionKeepsOverrides(t *testing.T) {
	const field = "release_date"
	inputs := []fr.Candidate{
		candidate(field, fr.Model, `"2014-02"`),
		candidate(field, fr.Scan, `"2014"`),
		candidate(field, fr.External, `"2014-01-19"`),
	}
	obj := observedObject(fr.Release, field)
	modelRows := fr.Resolve(obj, inputs)
	requireDisplay(t, modelRows, field, fr.Model, `"2014-02"`)
	manualRows := fr.Resolve(obj, append(inputs, candidate(field, fr.Manual, `"2015"`)))
	requireDisplay(t, manualRows, field, fr.Manual, `"2015"`)
	for _, tc := range []struct {
		rows fr.Rows
		want []string
	}{
		{modelRows, []string{fr.Model, fr.External, fr.Scan}},
		{manualRows, []string{fr.Manual, fr.Model, fr.External, fr.Scan}},
	} {
		var layers []string
		for _, row := range rowsFor(tc.rows, field) {
			layers = append(layers, row.Layer)
		}
		if !slices.Equal(layers, tc.want) {
			t.Errorf("日期层序为 %v，期望 %v", layers, tc.want)
		}
	}
}
