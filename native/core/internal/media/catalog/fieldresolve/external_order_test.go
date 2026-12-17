package fieldresolve_test

import (
	"slices"
	"testing"

	fr "github.com/wsdbb72/MusicOps/native/core/internal/media/catalog/fieldresolve"
)

func TestSourceOrderResolveExternalField(t *testing.T) {
	const field = "label"
	inputs := []fr.Candidate{
		candidate(field, fr.External, `"厂牌丙"`),
		candidate(field, fr.External, `"厂牌甲"`),
		candidate(field, fr.External, `"厂牌丁"`),
		candidate(field, fr.External, `"厂牌乙"`),
	}
	for i, source := range []string{"plugin:c", "plugin:a", "plugin:d", "plugin:b"} {
		inputs[i].Source = source
	}
	for _, tc := range []struct {
		name   string
		order  []string
		sorted []string
		shown  string
	}{
		{"按配置排序，未列出项同序时按字母序", []string{"plugin:d", "plugin:b"}, []string{"plugin:d", "plugin:b", "plugin:a", "plugin:c"}, `"厂牌丁"`},
		{"调换已列出项", []string{"plugin:b", "plugin:d"}, []string{"plugin:b", "plugin:d", "plugin:a", "plugin:c"}, `"厂牌乙"`},
		{"均未列出时按字母序", nil, []string{"plugin:a", "plugin:b", "plugin:c", "plugin:d"}, `"厂牌甲"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := observedObject(fr.Release, field)
			obj.ExternalOrder = tc.order
			rows := rowsFor(fr.Resolve(obj, inputs), field)
			ids := make([]string, 0, len(rows))
			for _, row := range rows {
				ids = append(ids, row.Source)
			}
			if !slices.Equal(ids, tc.sorted) {
				t.Errorf("解析后的来源先后 = %v，期望 %v", ids, tc.sorted)
			}
			requireDisplay(t, rows, field, fr.External, tc.shown)
		})
	}
}
