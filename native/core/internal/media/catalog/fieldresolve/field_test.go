package fieldresolve_test

import (
	"bytes"
	"encoding/json"
	"testing"

	fr "github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/fieldresolve"
)

func TestFieldEqual(t *testing.T) {
	registry := fr.NewRegistry()
	for _, tc := range []struct {
		name  string
		kind  fr.ObjectType
		field string
		a, b  string
		equal bool
	}{
		{"name_case", fr.Release, "title", `"Blue Hour"`, `"blue hour"`, true},
		{"name_width", fr.Release, "title", `"ＡＢＣ１２"`, `"ABC12"`, true},
		{"name_whitespace", fr.Track, "artist", `"New　 Dawn"`, `"New\tDawn"`, true},
		{"name_punctuation", fr.Release, "album_artist", `"Jane O’Neil"`, `"Jane ONeil"`, true},
		{"name_diacritics", fr.Track, "artist", `"Beyoncé"`, `"Beyonce"`, true},
		{"name_preserves_parenthetical_words", fr.Release, "title", `"Blue Hour (Live)"`, `"Blue Hour"`, false},
		{"identifier_spaces_and_hyphens", fr.Release, "catalog_number", `"ZN－00 – 42"`, `"ZN0042"`, true},
		{"identifier_keeps_leading_zeroes", fr.Release, "barcode", `"00-421"`, `"421"`, false},
		{"date_year_precision", fr.Release, "release_date", `"2025"`, `"2025-06-09"`, true},
		{"date_month_precision", fr.Release, "first_release_date", `"2025-06"`, `"2025-06-09"`, true},
		{"date_different_month", fr.Release, "release_date", `"2025-06"`, `"2025-07-09"`, false},
		{"date_different_day", fr.Release, "release_date", `"2025-06-08"`, `"2025-06-09"`, false},
		{"date_invalid_calendar_day", fr.Release, "release_date", `"2025-02"`, `"2025-02-29"`, false},
		{"media_alias", fr.Release, "media_type", `"WEB_DL"`, `"web"`, true},
		{"media_distinct", fr.Release, "media_type", `"cd"`, `"web"`, false},
		{"unordered_words", fr.Release, "genre", `["ＤＲＥＡＭ　ＰＯＰ","Rock","ROCK"]`, `["rock","dream pop"]`, true},
		{"different_word_set", fr.Release, "album_types", `["Album","Live"]`, `["Album"]`, false},
		{"isrc_unordered_identifiers", fr.Track, "isrc", `["ZZ-AAA-26-00001","ZZAAA2600002"]`, `["ZZAAA2600002","zz aaa 26 00001"]`, true},
		{"media_formats_keep_order", fr.Release, "media_formats", `["CD","Vinyl"]`, `["Vinyl","CD"]`, false},
		{"media_formats_fold_word_spelling", fr.Release, "media_formats", `[" ＣＤ ","VINYL"]`, `["cd","Vinyl"]`, true},
		{"media_formats_keep_duplicates", fr.Release, "media_formats", `["CD","CD"]`, `["CD"]`, false},
		{"credits_ignore_one_sided_mbid", fr.Track, "role_credits",
			`[{"role":"composer","name":"Jane O’Neil"},{"role":"lyricist","name":"Noah"}]`,
			`[{"role":"lyricist","name":"Noah"},{"role":"composer","name":"jane oneil","mbid":"10000000-0000-4000-8000-000000000001"}]`, true},
		{"credits_distinguish_roles", fr.Track, "role_credits",
			`[{"role":"composer","name":"Noah"}]`, `[{"role":"lyricist","name":"Noah"}]`, false},
		{"lyrics_normalize_line_endings", fr.Track, "lyrics", `"one  two\r\nthree"`, `"one  two\nthree"`, true},
		{"lyrics_keep_internal_spaces", fr.Track, "lyrics", `"one  two\nthree"`, `"one two\nthree"`, false},
		{"lyrics_keep_internal_tabs", fr.Track, "lyrics", `"one\ttwo"`, `"one two"`, false},
		{"lyrics_keep_case_and_punctuation", fr.Track, "lyrics", `"First line!"`, `"first line"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			field, ok := registry.Field(tc.kind, tc.field)
			if !ok {
				t.Fatalf("字段未声明：%s/%s", tc.kind, tc.field)
			}
			for _, order := range [][2]string{{tc.a, tc.b}, {tc.b, tc.a}} {
				if got := field.Equal(json.RawMessage(order[0]), json.RawMessage(order[1])); got != tc.equal {
					t.Errorf("比较 %s 和 %s 得到 %t，期望 %t", order[0], order[1], got, tc.equal)
				}
			}
		})
	}
}

func TestRegistryExtensionAndLayerReorder(t *testing.T) {
	const community = "community"
	const newField = "liner_note"
	registry := fr.NewRegistry()
	registry.RegisterLayer(community, fr.LayerRule{
		Valid:    func(_ fr.Object, input fr.Candidate) bool { return input.Source == "reviewed-community" },
		BySource: true,
	})
	layers := []string{fr.Manual, fr.Model, community, fr.Scan, fr.External, fr.Program}
	registry.RegisterField(fr.Field{
		Object: fr.Track, Name: newField, Kind: fr.Text, Comparison: fr.Name,
		Displayable: true, Editable: true, Layers: layers,
	})
	title, ok := registry.Field(fr.Track, "title")
	if !ok {
		t.Fatal("默认声明缺少曲名字段")
	}
	title.Layers = layers
	registry.RegisterField(title)
	obj := observedObject(fr.Track, "title", newField)
	note := candidate(newField, community, `"社区简介"`)
	note.Source = "reviewed-community"
	unchecked := candidate(newField, community, `"未复核简介"`)
	unchecked.Source = "a-unreviewed"
	communityTitle := candidate("title", community, `"社区标题"`)
	communityTitle.Source = "reviewed-community"
	inputs := []fr.Candidate{
		candidate("title", fr.Model, `"模型标题"`),
		communityTitle,
		candidate("title", fr.Scan, `"扫描标题"`),
		candidate(newField, fr.Scan, `"扫描简介"`),
		unchecked, note,
	}
	snapshot, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}

	rows := registry.Resolve(obj, inputs)
	requireDisplay(t, rows, "title", fr.Model, `"模型标题"`)
	requireDisplay(t, rows, newField, community, `"社区简介"`)
	requireDisplay(t, registry.Resolve(obj, inputs[1:]), "title", community, `"社区标题"`)
	noteRows := rowsFor(rows, newField)
	if len(noteRows) != 3 || noteRows[0].Source != unchecked.Source || noteRows[0].Valid || noteRows[0].Shown || noteRows[1].Rank != 3 || noteRows[2].Rank != 4 {
		t.Errorf("扩展字段应保留未审核行、层序 3 的社区行与层序 4 的扫描行，得到 %+v", noteRows)
	}

	title.Layers = []string{fr.Manual, fr.Scan, fr.Model, community, fr.External, fr.Program}
	registry.RegisterField(title)
	reordered := registry.Resolve(obj, inputs)
	requireDisplay(t, reordered, "title", fr.Scan, `"扫描标题"`)
	requireDisplay(t, reordered, newField, community, `"社区简介"`)
	if updated, err := json.Marshal(inputs); err != nil || !bytes.Equal(snapshot, updated) {
		t.Errorf("重算改动了候选输入，重算前后为 %s 与 %s（错误=%v）", snapshot, updated, err)
	}

	for _, resolve := range []struct {
		name string
		run  func(fr.Object, []fr.Candidate) fr.Rows
	}{
		{"package_default", fr.Resolve},
		{"fresh_registry", fr.NewRegistry().Resolve},
	} {
		t.Run(resolve.name, func(t *testing.T) {
			rows := resolve.run(obj, inputs)
			requireDisplay(t, rows, "title", fr.Model, `"模型标题"`)
			if len(rows) != 2 {
				t.Errorf("独立注册表应只产生默认的模型行和扫描行，得到 %+v", rows)
			}
			requireDisplay(t, resolve.run(obj, inputs[1:]), "title", fr.Scan, `"扫描标题"`)
		})
	}
}
