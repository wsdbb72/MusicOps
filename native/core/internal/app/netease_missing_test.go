package app

import "testing"

// neteaseIDs keeps only ids a playlist detail response can actually mean: a
// positive number below the wide-id bound, from a bare number or an object.
func TestNeteaseIDsFiltersUnusableEntries(t *testing.T) {
	ids := neteaseIDs([]any{
		float64(11),
		map[string]any{"id": float64(22)},
		map[string]any{"id": "33"},
		float64(0),
		float64(-4),
		float64(1e13),
		"44",
		map[string]any{"id": true},
	})
	want := []int{11, 22, 33}
	if len(ids) != len(want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids = %v, want %v", ids, want)
		}
	}
}
