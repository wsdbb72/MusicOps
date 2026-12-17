package fieldresolve_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	fr "github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/fieldresolve"
)

const observed = `{"tag":"扫描原文","revision":2}`

func candidate(field, layer, value string) fr.Candidate {
	result := fr.Candidate{Field: field, Layer: layer, Source: layer, Value: json.RawMessage(value)}
	if layer == fr.Model || layer == fr.External {
		result.ScanBasis = json.RawMessage(observed)
	}
	if layer == fr.Model {
		result.ValidContext = fr.ValidContext{ScopeValid: true, Sequence: 1}
	}
	return result
}

func observedObject(kind fr.ObjectType, fields ...string) fr.Object {
	obj := fr.Object{Type: kind, ScanBasis: make(map[string]json.RawMessage)}
	for _, field := range fields {
		obj.ScanBasis[field] = json.RawMessage(observed)
	}
	return obj
}

func rowsFor(rows fr.Rows, field string) fr.Rows {
	var result fr.Rows
	for _, row := range rows {
		if row.Field == field {
			result = append(result, row)
		}
	}
	return result
}

func requireDisplay(t *testing.T, rows fr.Rows, field, layer, value string) fr.LayerRow {
	t.Helper()
	row, ok := rows.Display(field)
	if value == "" {
		if ok {
			t.Errorf("%s 的显示为 %s/%s，期望无显示行", field, row.Layer, row.Value)
		}
		return row
	}
	if !ok || !row.Valid || !row.Shown || row.Layer != layer || string(row.Value) != value {
		t.Errorf("%s 的显示为 %s/%s（存在=%t，有效=%t，显示=%t），期望 %s/%s", field, row.Layer, row.Value, ok, row.Valid, row.Shown, layer, value)
	}
	return row
}

func TestResolveContractFieldLayers(t *testing.T) {
	standard := []string{fr.Manual, fr.Model, fr.Scan, fr.External, fr.Program}
	localFirst := []string{fr.Manual, fr.Scan, fr.External}
	albumName := []string{fr.Manual, fr.Program}
	media := []string{fr.Manual, fr.Model, fr.Scan}
	credits := []string{fr.Manual, fr.Model, fr.Program, fr.Scan, fr.External}
	textValues := []string{`"人工文字"`, `"模型文字"`, `"扫描文字"`, `"外部文字"`, `"程序文字"`}
	intValues := []string{`2`, `3`, `4`, `5`, `6`}
	dateValues := []string{`"2025"`, `"2024-05"`, `"2023-06-07"`, `"2022-01-02"`, `"2021"`}
	listValues := []string{`["ambient"]`, `["jazz"]`, `["rock"]`, `["pop"]`, `["folk"]`}
	artworkValues := []string{`{"ref":"manual-cover"}`, `{"ref":"local-cover"}`, `{"ref":"external-cover"}`}
	creditValues := []string{
		`[{"role":"composer","name":"人工姓名"}]`, `[{"role":"composer","name":"模型姓名"}]`,
		`[{"role":"composer","name":"程序姓名"}]`, `[{"role":"composer","name":"扫描署名"}]`,
		`[{"role":"composer","name":"外部姓名"}]`,
	}
	workValues := []string{
		`[{"title":"人工作品","credits":[]}]`, `[{"title":"模型作品","credits":[]}]`,
		`[{"title":"扫描作品","credits":[]}]`, `[{"title":"外部作品","credits":[]}]`,
		`[{"title":"程序作品","credits":[]}]`,
	}
	for _, tc := range []struct {
		kind     fr.ObjectType
		field    string
		layers   []string
		values   []string
		showOnly string
	}{
		{fr.Release, "title", standard, textValues, ""},
		{fr.Release, "album_title", albumName, []string{`"人工显示名"`, `"程序显示名"`}, ""},
		{fr.Release, "album_artist", standard, textValues, ""},
		{fr.Release, "year", standard, []string{`2026`, `2025`, `2024`, `2023`, `2022`}, ""},
		{fr.Release, "release_date", standard, dateValues, ""},
		{fr.Release, "genre", standard, listValues, ""},
		{fr.Release, "label", standard, textValues, ""},
		{fr.Release, "catalog_number", standard, []string{`"CAT-01"`, `"CAT-02"`, `"CAT-03"`, `"CAT-04"`, `"CAT-05"`}, ""},
		{fr.Release, "barcode", standard, []string{`"001234567890"`, `"002234567890"`, `"003234567890"`, `"004234567890"`, `"005234567890"`}, ""},
		{fr.Release, "edition", standard, textValues, ""},
		{fr.Release, "album_types", standard, []string{`["Album"]`, `["EP"]`, `["Single"]`, `["Other"]`, `["Broadcast"]`}, ""},
		{fr.Release, "media_type", media, []string{`"cd"`, `"web"`, `"vinyl"`}, ""},
		{fr.Release, "source_type", standard, textValues, ""},
		{fr.Release, "country", standard, []string{`"CN"`, `"US"`, `"JP"`, `"GB"`, `"DE"`}, ""},
		{fr.Release, "status", standard, textValues, ""},
		{fr.Release, "packaging", standard, textValues, ""},
		{fr.Release, "language", standard, []string{`"zho"`, `"eng"`, `"jpn"`, `"fra"`, `"deu"`}, ""},
		{fr.Release, "script", standard, []string{`"Hans"`, `"Latn"`, `"Jpan"`, `"Cyrl"`, `"Arab"`}, ""},
		{fr.Release, "release_group_title", standard, textValues, ""},
		{fr.Release, "first_release_date", standard, dateValues, ""},
		{fr.Release, "media_formats", standard, []string{`["CD","Vinyl"]`, `["CD"]`, `["Vinyl"]`, `["Cassette"]`, `["Digital Media"]`}, ""},
		{fr.Release, "disc_ids", standard, []string{`["DiscA"]`, `["DiscB"]`, `["DiscC"]`, `["DiscD"]`, `["DiscE"]`}, ""},
		{fr.Release, "artwork", localFirst, artworkValues, ""},
		{fr.Track, "title", standard, textValues, ""},
		{fr.Track, "artist", standard, textValues, ""},
		{fr.Track, "role_credits", credits, creditValues, fr.Scan},
		{fr.Track, "track_number", standard, []string{`"01"`, `"02"`, `"03"`, `"A4"`, `"A5"`}, ""},
		{fr.Track, "disc_number", standard, intValues, ""},
		{fr.Track, "duration_ms", standard, []string{`180000`, `180100`, `180200`, `180300`, `180400`}, ""},
		{fr.Track, "lyrics", localFirst, []string{`"人工歌词"`, `"[00:01.00]本地歌词"`, `"外部歌词"`}, ""},
		{fr.Track, "isrc", standard, []string{`["ZZAAA2600001"]`, `["ZZAAA2600002"]`, `["ZZAAA2600003"]`, `["ZZAAA2600004"]`, `["ZZAAA2600005"]`}, ""},
		{fr.Track, "artwork", localFirst, artworkValues, ""},
		{fr.Track, "recording_title", standard, textValues, ""},
		{fr.Track, "works", standard, workValues, ""},
	} {
		t.Run(string(tc.kind)+"/"+tc.field, func(t *testing.T) {
			obj := observedObject(tc.kind, tc.field)
			inputs := make([]fr.Candidate, 0, len(tc.layers))
			for i, layer := range tc.layers {
				inputs = append(inputs, candidate(tc.field, layer, tc.values[i]))
			}
			for first := range inputs {
				if tc.field == "role_credits" && tc.layers[first] == fr.Scan {
					// 扫描单独触发的程序拆分由 TestRoleCreditParts 验证。
					continue
				}
				t.Run("first_"+tc.layers[first], func(t *testing.T) {
					available := slices.Clone(inputs[first:])
					slices.Reverse(available)
					if tc.field == "media_type" {
						available = append(available, candidate(tc.field, fr.External, `"cassette"`))
					}
					rows := rowsFor(fr.Resolve(obj, available), tc.field)
					if len(rows) != len(tc.layers)-first {
						t.Fatalf("得到 %d 行，期望 %d 行：%+v", len(rows), len(tc.layers)-first, rows)
					}
					shown := tc.showOnly
					if shown == "" || tc.field == "role_credits" && tc.layers[first] == fr.External {
						shown = tc.layers[first]
					}
					if shown == fr.External && tc.kind == fr.Release && (tc.field == "genre" || tc.field == "edition") {
						shown = fr.Program
					}
					for i, row := range rows {
						rank := first + i + 1
						layer, value := tc.layers[rank-1], tc.values[rank-1]
						if row.Layer != layer || row.Rank != rank || !row.Valid || row.Shown != (layer == shown) || string(row.Value) != value {
							t.Errorf("第 %d 行为 %s/%s（层序=%d，有效=%t，显示=%t），期望 %s/%s（层序=%d，有效=true，显示=%t）",
								i+1, row.Layer, row.Value, row.Rank, row.Valid, row.Shown, layer, value, rank, layer == shown)
						}
					}
				})
			}
		})
	}
	t.Run("release/media_type/external_only", func(t *testing.T) {
		rows := fr.Resolve(observedObject(fr.Release, "media_type"), []fr.Candidate{candidate("media_type", fr.External, `"web"`)})
		if len(rows) != 0 {
			t.Fatalf("只有外部介质时应无行，得到 %+v", rows)
		}
	})
}

func TestResolveOriginalFieldNames(t *testing.T) {
	for _, tc := range []struct {
		kind                   fr.ObjectType
		field, layer, original string
		input, want            string
	}{
		{fr.Release, "title", fr.Model, "album", `"模型专辑名"`, `"模型专辑名"`},
		{fr.Release, "album_types", fr.Model, "album_type", `["live","ep"]`, `["EP","Live"]`},
		{fr.Release, "album_types", fr.Manual, "album_type", `["Album"]`, `["Album"]`},
		{fr.Release, "media_type", fr.Model, "medium", `"WEB_DL"`, `"web"`},
		{fr.Release, "country", fr.Model, "region", `"CN"`, `"CN"`},
		{fr.Release, "genre", fr.Scan, "genres", `["Folk"]`, `["Folk"]`},
		{fr.Track, "track_number", fr.Scan, "position", `"03"`, `"03"`},
		{fr.Track, "disc_number", fr.Scan, "media.position", `2`, `2`},
		{fr.Track, "duration_ms", fr.Scan, "duration_seconds", `175000`, `175000`},
		{fr.Track, "isrc", fr.Scan, "cue_isrc", `["ZZAAA2600001"]`, `["ZZAAA2600001"]`},
	} {
		t.Run(fmt.Sprintf("%s/%s/%s", tc.kind, tc.layer, tc.original), func(t *testing.T) {
			rows := fr.Resolve(observedObject(tc.kind, tc.field), []fr.Candidate{candidate(tc.original, tc.layer, tc.input)})
			requireDisplay(t, rows, tc.field, tc.layer, tc.want)
			requireDisplay(t, rows, tc.original, "", "")
		})
	}
}
