package fieldresolve_test

import (
	"encoding/json"
	"slices"
	"testing"

	fr "github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/fieldresolve"
)

func TestResolveReleaseExternalDisplay(t *testing.T) {
	for _, field := range []struct {
		name, scanField, external, local string
	}{
		{"genre", "genres", `["外部流派"]`, `["本地流派"]`},
		{"edition", "edition", `"外部版本"`, `"本地版本"`},
	} {
		for _, layer := range []string{fr.External, fr.Scan, fr.Manual, fr.Model, fr.Program} {
			t.Run(field.name+"/"+layer, func(t *testing.T) {
				basis := json.RawMessage(`null`)
				if layer == fr.Scan {
					basis = json.RawMessage(field.local)
				}
				obj := fr.Object{Type: fr.Release, ScanBasis: map[string]json.RawMessage{field.name: basis}}
				external := candidate(field.name, fr.External, field.external)
				external.Source, external.ScanBasis = "musicbrainz", basis
				inputs := []fr.Candidate{external}
				if layer != fr.External {
					local := candidate(field.name, layer, field.local)
					if layer == fr.Scan {
						local.Field = field.scanField
					}
					if layer == fr.Model {
						local.ScanBasis = basis
					}
					inputs = append(inputs, local)
				}

				rows := fr.Resolve(obj, inputs)
				if layer == fr.External {
					requireDisplay(t, rows, field.name, "", "")
				} else {
					requireDisplay(t, rows, field.name, layer, field.local)
				}
				fieldRows := rowsFor(rows, field.name)
				index := slices.IndexFunc(fieldRows, func(row fr.LayerRow) bool { return row.Layer == fr.External })
				if index < 0 {
					t.Fatalf("%s 缺少外部取值行，得到 %+v", field.name, fieldRows)
				}
				row := fieldRows[index]
				if !row.Valid || row.Shown || row.Source != external.Source || string(row.Value) != field.external {
					t.Errorf("%s 的外部行 = %+v，期望保留 %s 的原值 %s，有效且不显示", field.name, row, external.Source, field.external)
				}
			})
		}
	}

	t.Run("edition/derived_from_title", func(t *testing.T) {
		obj := fr.Object{Type: fr.Release, ScanBasis: map[string]json.RawMessage{"edition": json.RawMessage(`null`)}}
		external := candidate("edition", fr.External, `"外部版本"`)
		external.ScanBasis = json.RawMessage(`null`)
		title := candidate("title", fr.Scan, `"远处的灯 (Deluxe Edition)"`)
		requireDisplay(t, fr.Resolve(obj, []fr.Candidate{external, title}), "edition", fr.Program, `"Deluxe Edition"`)
	})

	for _, field := range []struct{ name, value string }{
		{"label", `"外部厂牌"`},
		{"release_date", `"2026-11-28"`},
	} {
		t.Run(field.name+"/external", func(t *testing.T) {
			obj := fr.Object{Type: fr.Release, ScanBasis: map[string]json.RawMessage{field.name: json.RawMessage(`null`)}}
			external := candidate(field.name, fr.External, field.value)
			external.Source, external.ScanBasis = "musicbrainz", json.RawMessage(`null`)
			requireDisplay(t, fr.Resolve(obj, []fr.Candidate{external}), field.name, fr.External, field.value)
		})
	}
}
