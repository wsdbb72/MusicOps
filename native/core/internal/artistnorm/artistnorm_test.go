package artistnorm

import "testing"

func TestKnownArtistAliasesShareIdentity(t *testing.T) {
	for _, alias := range []string{"周杰伦", "周傑倫", "Jay Chou", "JayChou", "jay-chou"} {
		if got := Canonical(alias); got != "周杰伦" {
			t.Fatalf("Canonical(%q)=%q", alias, got)
		}
		if Key(alias) != Key("周杰伦") || !Same(alias, "周杰伦") {
			t.Fatalf("alias %q did not share the canonical key: %q != %q", alias, Key(alias), Key("周杰伦"))
		}
	}
}

func TestUnknownNamesKeepIdentityAndTraditionalDisplayFoldsOnlyForHan(t *testing.T) {
	if got := Canonical("The Weeknd"); got != "The Weeknd" {
		t.Fatalf("unknown Latin artist changed: %q", got)
	}
	if got := Canonical("張學友"); got != "张学友" {
		t.Fatalf("Han display variant was not folded: %q", got)
	}
	if Same("Jay", "JAY-Z") {
		t.Fatal("short names or punctuation alone must not collapse unrelated artists")
	}
}

// “HoneyWorks”与“CHiCO with HoneyWorks”是不同艺人/组合，不得被别名表或归一化规则合并；
// 前者的作品也不能被后者的身份吸收。
func TestHoneyWorksAndChicoWithHoneyWorksStayDistinct(t *testing.T) {
	const honey = "HoneyWorks"
	const chico = "CHiCO with HoneyWorks"
	if Key(honey) == Key(chico) || Same(honey, chico) || Same(chico, honey) {
		t.Fatalf("different acts collapsed: %q vs %q", Key(honey), Key(chico))
	}
	if Canonical(honey) != honey || Canonical(chico) != chico {
		t.Fatalf("unexpected canonical rewrite: %q / %q", Canonical(honey), Canonical(chico))
	}
	if Key(chico) != "chicowithhoneyworks" || Key(honey) != "honeyworks" {
		t.Fatalf("unexpected keys: %q / %q", Key(chico), Key(honey))
	}
}

// 所有已审核别名组成员必须继续归一到同一 canonical 与同一个 Key。
func TestReviewedAliasGroupsStillMerge(t *testing.T) {
	for _, group := range aliasGroups {
		canonicalKey := Key(group.canonical)
		if canonicalKey == "" {
			t.Fatalf("empty canonical key for %q", group.canonical)
		}
		for _, alias := range group.aliases {
			if got := Canonical(alias); got != group.canonical {
				t.Fatalf("Canonical(%q)=%q want %q", alias, got, group.canonical)
			}
			if !Same(alias, group.canonical) || Key(alias) != canonicalKey {
				t.Fatalf("alias %q key %q != canonical %q key %q", alias, Key(alias), group.canonical, canonicalKey)
			}
		}
	}
}

func TestCanonicalUsesFullOpenCCSimplification(t *testing.T) {
	cases := map[string]string{
		"蘇打綠":    "苏打绿",
		"草東沒有派對": "草东没有派对",
		"張懸":     "张悬",
	}
	for input, want := range cases {
		if got := Canonical(input); got != want {
			t.Fatalf("Canonical(%q) = %q, want %q", input, got, want)
		}
		if !Same(input, want) {
			t.Fatalf("Same(%q, %q) = false, want true", input, want)
		}
	}
}
