package fieldresolve

import (
	"cmp"
	"slices"
	"strings"
)

func sortLayerSources(rows Rows, layer string, externalOrder []string) {
	slices.SortFunc(rows, func(a, b LayerRow) int {
		if layer == External {
			ar, br := externalSourceRank(externalOrder, a.Source), externalSourceRank(externalOrder, b.Source)
			if ar != br {
				return cmp.Compare(ar, br)
			}
		}
		return strings.Compare(a.Source, b.Source)
	})
}

func externalSourceRank(order []string, source string) int {
	if rank := slices.Index(order, source); rank >= 0 {
		return rank
	}
	return len(order)
}
