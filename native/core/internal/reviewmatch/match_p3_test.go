package reviewmatch

import "testing"

func TestCompareSourceEmptyAlbumBaseDoesNotWildcardAlias(t *testing.T) {
	// 期望标题仅包含版本括号信息时 albumBase 为空，不得把同样 albumBase 为空的无关别名当通配命中。
	hit := Hit{
		Title:   "Different Album",
		Artists: []string{"Artist"},
		Aliases: []string{"(Deluxe)"},
	}
	res := CompareSource("red", "(Deluxe Edition)", "Artist", hit)
	if res.Pass {
		t.Fatalf("expected empty albumBase alias not to pass, got %+v", res)
	}
}
