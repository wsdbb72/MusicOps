package fieldresolve_test

import (
	"encoding/json"
	"testing"

	fr "github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/fieldresolve"
)

func TestResolveAlbumTitlePrecedence(t *testing.T) {
	obj := observedObject(fr.Release, "album_title", "group")
	inputs := []fr.Candidate{
		candidate("album_title", fr.Manual, `"人工显示名 (Deluxe Edition)"`),
		candidate("title", fr.Manual, `"人工完整名 - Single"`),
		candidate("group_title", fr.Model, `"模型入口标题 - EP"`),
		candidate("group", fr.Model, `"旧目录归组键"`),
		candidate("album_title", fr.Model, `"旧入口标题"`),
		candidate("title", fr.Scan, `"远处的灯 (Deluxe Edition) - Single"`),
	}
	for i, tc := range []struct{ name, layer, value string }{
		{"manual_album_title", fr.Manual, `"人工显示名 (Deluxe Edition)"`},
		{"manual_full_title", fr.Manual, `"人工完整名 - Single"`},
		{"legacy_group_title_ignored", fr.Program, `"远处的灯"`},
		{"program_strips_suffixes", fr.Program, `"远处的灯"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := fr.Resolve(obj, inputs[i:])
			row := requireDisplay(t, rows, "album_title", tc.layer, tc.value)
			if tc.layer == fr.Program && row.Source != "album_display" {
				t.Errorf("程序显示名的来源为 %q，期望 album_display", row.Source)
			}
			if len(rowsFor(rows, "group")) != 0 {
				t.Fatal("旧归组字段进入了专辑取值")
			}
		})
	}
}

func TestResolveAlbumTitleFallback(t *testing.T) {
	for _, layer := range []string{fr.Scan, fr.External, fr.Model, fr.Manual} {
		original := candidate("title", layer, `"夜曲"`)
		original.Source = "合成来源"
		rows := fr.Resolve(observedObject(fr.Release, "title"), []fr.Candidate{original})
		shown := requireDisplay(t, rows, "album_title", layer, string(original.Value))
		var evidence struct{ Description string }
		if len(rowsFor(rows, "album_title")) != 1 || shown.Source != original.Source ||
			json.Unmarshal(shown.Evidence, &evidence) != nil || evidence.Description != "与完整原名相同" {
			t.Errorf("%s 原名的来源或依据不符：%+v", layer, shown)
		}
	}
	for _, tc := range []struct {
		name, title, display, albumTypes, edition string
	}{
		{"deluxe_edition", `"远处的灯 (Deluxe Edition)"`, `"远处的灯"`, "", `"Deluxe Edition"`},
		{"single", `"风的颜色 - Single"`, `"风的颜色"`, `["Single"]`, ""},
		{"ep", `"天亮以后 - EP"`, `"天亮以后"`, `["EP"]`, ""},
		{"season_title", `"13 Reasons Why (Season 3)"`, `"13 Reasons Why (Season 3)"`, "", ""},
		{"mini_ep", `"Mini-EP"`, `"Mini-EP"`, "", ""},
		{"edition_and_single", `"远处的灯 (Deluxe Edition) - Single"`, `"远处的灯"`, `["Single"]`, `"Deluxe Edition"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := observedObject(fr.Release)
			inputs := []fr.Candidate{candidate("title", fr.Scan, tc.title)}
			rows := fr.Resolve(obj, inputs)
			requireDisplay(t, rows, "title", fr.Scan, tc.title)
			layer := fr.Program
			if tc.display == tc.title {
				layer = fr.Scan
			}
			requireDisplay(t, rows, "album_title", layer, tc.display)
			requireDisplay(t, rows, "album_types", fr.Program, tc.albumTypes)
			requireDisplay(t, rows, "edition", fr.Program, tc.edition)

			obj.CompletedScope = true
			rows = fr.Resolve(obj, inputs)
			requireDisplay(t, rows, "title", fr.Scan, tc.title)
			requireDisplay(t, rows, "album_title", fr.Scan, tc.title)
			requireDisplay(t, rows, "album_types", "", "")
			requireDisplay(t, rows, "edition", "", "")
		})
	}
}

func TestResolveAlbumTitleUsesDisplayedTypeAndEdition(t *testing.T) {
	const title = `"远处的灯 (Deluxe Edition) - Single"`
	for _, tc := range []struct {
		name, albumTypes, edition, display string
		completedScope                     bool
	}{
		{"explicit_values_with_completed_scope", `["Single"]`, `"Deluxe Edition"`, `"远处的灯"`, true},
		{"different_edition_is_kept_in_title", `["Single"]`, `"Studio Edition"`, `"远处的灯 (Deluxe Edition)"`, true},
		{"manual_edition_clear_stops_fallback", `["Single"]`, `null`, `"远处的灯 (Deluxe Edition)"`, false},
		{"manual_type_clear_stops_fallback", `null`, `"Deluxe Edition"`, title, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := fr.Object{Type: fr.Release, CompletedScope: tc.completedScope}
			rows := fr.Resolve(obj, []fr.Candidate{
				candidate("title", fr.Scan, title),
				candidate("album_types", fr.Manual, tc.albumTypes),
				candidate("edition", fr.Manual, tc.edition),
			})
			layer := fr.Program
			if tc.display == title {
				layer = fr.Scan
			}
			requireDisplay(t, rows, "album_title", layer, tc.display)
			requireDisplay(t, rows, "album_types", fr.Manual, tc.albumTypes)
			requireDisplay(t, rows, "edition", fr.Manual, tc.edition)
		})
	}
}
