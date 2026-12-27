package reviewmatch

import "testing"

func TestVersionQualifiersBeyondLegacyEditionList(t *testing.T) {
	cases := []struct {
		name     string
		expected string
		hit      Hit
		want     bool
	}{
		{"acoustic conflict", "Song", Hit{Title: "Song", Edition: "Acoustic"}, false},
		{"both acoustic", "Song (Acoustic)", Hit{Title: "Song (Acoustic)"}, true},
		{"instrumental chinese", "Song", Hit{Title: "Song (伴奏)"}, false},
		{"alive is not live", "Alive", Hit{Title: "Alive"}, true},
		{"remaster still normalized", "Album", Hit{Title: "Album", Edition: "Remastered"}, true},
		{"sped up conflict", "Song", Hit{Title: "Song (Sped Up)"}, false},
	}
	for _, tc := range cases {
		if got := Compare(tc.expected, "", tc.hit).Pass; got != tc.want {
			t.Fatalf("%s: Pass=%v want %v", tc.name, got, tc.want)
		}
	}
}

func TestEditionKeyStripsPromoAnnotationsAndProtectsRealVersions(t *testing.T) {
	if got, want := editionKey("孤勇者 (《英雄联盟：双城之战》动画剧集中文主题曲)", ""), editionKey("孤勇者", ""); got != want {
		t.Fatalf("promo bracket polluted editionKey: got %q want %q", got, want)
	}
	if got := editionKey("某曲 (电影《xxx》器乐主题曲)", ""); got == "" {
		t.Fatal("expected instrumental qualifier inside promo bracket to stay in editionKey")
	}
	if Compare("某曲", "歌手", Hit{Title: "某曲 (电影《xxx》器乐主题曲)", Artists: []string{"歌手"}}).Pass {
		t.Fatal("instrumental promo candidate must not match studio expectation")
	}
}

func TestCreditAliasMatchesIsSymmetric(t *testing.T) {
	if !Compare("极恶都市", "夏日入侵企画 (Summer Warz)", Hit{Title: "极恶都市", Artists: []string{"夏日入侵企画"}}).Pass {
		t.Fatal("expected bilingual expected artist to match Han observed artist")
	}
	if !Compare("极恶都市", "夏日入侵企画 (Summer Warz)", Hit{Title: "极恶都市", Artists: []string{"Summer Warz"}}).Pass {
		t.Fatal("expected bilingual expected artist to match Latin observed artist")
	}
	if !Compare("丑奴儿 (The Servile)", "草东没有派对", Hit{Title: "丑奴儿", Artists: []string{"草东没有派对"}}).Pass {
		t.Fatal("expected bilingual expected title to match Han observed title")
	}
	if Compare("极恶都市", "夏日入侵企画 (其他歌手)", Hit{Title: "极恶都市", Artists: []string{"夏日入侵企画"}}).Pass {
		t.Fatal("non-bilingual parenthesized expected artist must not match")
	}
}
