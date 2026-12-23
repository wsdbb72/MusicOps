package fillverify

import (
	"strings"
	"testing"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
)

func encodeLegacy(t *testing.T, enc encoding.Encoding, value string) string {
	t.Helper()
	raw, err := enc.NewEncoder().Bytes([]byte(value))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestLegacyEncodingRestoresGBKBig5ShiftJIS(t *testing.T) {
	cases := []struct {
		name     string
		enc      encoding.Encoding
		encoding string
		value    string
	}{
		{"GBK", simplifiedchinese.GBK, "GBK", "王菲"},
		{"Big5", traditionalchinese.Big5, "Big5", "音樂"},
		{"Shift-JIS", japanese.ShiftJIS, "Shift-JIS", "音楽"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := encodeLegacy(t, tc.enc, tc.value)
			candidates := LegacyEncoding(raw)
			found := false
			for _, candidate := range candidates {
				if candidate.Encoding == tc.encoding && candidate.Value == tc.value {
					found = true
					if candidate.Confidence <= 0 || candidate.Confidence > 1 {
						t.Fatalf("invalid confidence: %+v", candidate)
					}
				}
			}
			if !found {
				t.Fatalf("LegacyEncoding(%q) = %+v, want %s/%s", raw, candidates, tc.encoding, tc.value)
			}
			// 已是 UTF-8 的 Latin-1 显示形式也应还原。
			latin := make([]rune, 0, len(raw))
			for _, b := range []byte(raw) {
				latin = append(latin, rune(b))
			}
			candidates = LegacyEncoding(string(latin))
			found = false
			for _, candidate := range candidates {
				if candidate.Encoding == tc.encoding && candidate.Value == tc.value {
					found = true
				}
			}
			if !found {
				t.Fatalf("Latin-1 display form not restored: %+v", candidates)
			}
		})
	}
	if got := LegacyEncoding("Don’t Stop"); len(got) != 0 {
		t.Fatalf("western text should not be treated as legacy mojibake: %+v", got)
	}
}

func TestVerifyProposalRequiresVerifiableSource(t *testing.T) {
	ok := VerifyProposal(Proposal{
		Field: "title", Value: "王菲", Quote: "王菲",
		OriginalTags: map[string][]string{"TITLE": {"王菲"}},
	})
	if !ok.OK || !ok.Verified || ok.NeedsReview {
		t.Fatalf("valid tag proposal rejected: %+v", ok)
	}

	legacyRaw := encodeLegacy(t, simplifiedchinese.GBK, "王菲")
	restored := VerifyProposal(Proposal{
		Field: "artist", Value: "王菲",
		OriginalTags: map[string][]string{"ARTIST": {legacyRaw}},
	})
	if !restored.OK || restored.Source != "legacy_encoding" || restored.Encoding != "GBK" {
		t.Fatalf("legacy decoded proposal not accepted: %+v", restored)
	}

	fromPath := VerifyProposal(Proposal{
		Field: "artist", Value: "Artist Name", Path: "Artist Name/Album/01.flac",
	})
	if !fromPath.OK || fromPath.Source != "path" {
		t.Fatalf("path-sourced proposal rejected: %+v", fromPath)
	}

	noSource := VerifyProposal(Proposal{Field: "title", Value: "Invented Title", Quote: "Invented Title"})
	if noSource.OK || !noSource.NeedsReview || noSource.Reason == "" {
		t.Fatalf("source-less proposal must need review: %+v", noSource)
	}

	wrongQuote := VerifyProposal(Proposal{
		Field: "title", Value: "Invented Title", Quote: "not in tags",
		OriginalTags: map[string][]string{"TITLE": {"原标签"}},
	})
	if wrongQuote.OK || !wrongQuote.NeedsReview || wrongQuote.Reason == "" {
		t.Fatalf("quote absent from sources must need review: %+v", wrongQuote)
	}

	spoofedSource := VerifyProposal(Proposal{
		Field: "title", Value: "Invented Title", Quote: "Invented Title", Source: "Invented Title",
		OriginalTags: map[string][]string{"TITLE": {"原标签"}},
	})
	if spoofedSource.OK || !spoofedSource.NeedsReview || spoofedSource.Reason == "" {
		t.Fatalf("caller-declared source must not bypass verification: %+v", spoofedSource)
	}

	unsupported := VerifyProposal(Proposal{
		Field: "album", Value: "Other Album", Quote: "Other Album",
		OriginalTags: map[string][]string{"ALBUM": {"Real Album"}},
	})
	if unsupported.OK || !unsupported.NeedsReview || unsupported.Reason == "" {
		t.Fatalf("value missing from original tags must need review: %+v", unsupported)
	}
}

func TestVerifyProposalGuardsVersionKeywords(t *testing.T) {
	addLive := VerifyProposal(Proposal{
		Field: "title", Value: "Song (Live)", Quote: "Song",
		Before: "Song", OriginalTags: map[string][]string{"TITLE": {"Song"}},
	})
	if addLive.OK || !addLive.NeedsReview || !addLive.VersionConflict || addLive.Reason == "" {
		t.Fatalf("adding Live must be blocked as version conflict: %+v", addLive)
	}

	dropLive := VerifyProposal(Proposal{
		Field: "title", Value: "Song", Quote: "Song",
		Before: "Song (Live)", OriginalTags: map[string][]string{"TITLE": {"Song (Live)"}},
	})
	if dropLive.OK || !dropLive.NeedsReview || !dropLive.VersionConflict {
		t.Fatalf("dropping Live must be blocked as version conflict: %+v", dropLive)
	}

	dropCJKInstrumental := VerifyProposal(Proposal{
		Field: "title", Value: "月光", Quote: "月光",
		Before: "月光（伴奏）", OriginalTags: map[string][]string{"TITLE": {"月光（伴奏）"}},
	})
	if dropCJKInstrumental.OK || !dropCJKInstrumental.NeedsReview || !dropCJKInstrumental.VersionConflict {
		t.Fatalf("dropping 伴奏 must be blocked: %+v", dropCJKInstrumental)
	}

	preserved := VerifyProposal(Proposal{
		Field: "title", Value: "Song (Live)", Quote: "Song (Live)",
		Before: "Song (Live)", OriginalTags: map[string][]string{"TITLE": {"Song (Live)"}},
	})
	if !preserved.OK || preserved.VersionConflict {
		t.Fatalf("preserving version keyword rejected: %+v", preserved)
	}
	for _, keyword := range []string{"Remix", "Acoustic", "Instrumental", "Cover", "DJ", "Demo", "Remaster", "现场", "伴奏"} {
		original := "Track"
		proposal := "Track (" + keyword + ")"
		result := VerifyProposal(Proposal{
			Field: "title", Value: proposal, Quote: proposal,
			Before: original, OriginalTags: map[string][]string{"TITLE": {original}},
		})
		if !result.NeedsReview || !result.VersionConflict {
			t.Fatalf("keyword %q added without review: %+v", keyword, result)
		}
	}
}

func TestLegacyEncodingDoesNotAutoDecodeShortAccentedWesternWords(t *testing.T) {
	for _, word := range []string{"éà", "ÅÄ", "éàé"} {
		for _, candidate := range LegacyEncoding(word) {
			if !candidate.NeedsReview || candidate.Confidence > 0.3 {
				t.Fatalf("short accented western word %q produced auto-usable candidate: %+v", word, candidate)
			}
		}
		if got, encoding, ok := DecodeLegacy(word); ok {
			t.Fatalf("short accented western word %q auto-decoded to %q/%s", word, got, encoding)
		}
	}
	raw := encodeLegacy(t, simplifiedchinese.GBK, "王菲")
	latin := make([]rune, 0, len(raw))
	for _, b := range []byte(raw) {
		latin = append(latin, rune(b))
	}
	found := false
	for _, candidate := range LegacyEncoding(string(latin)) {
		if candidate.Encoding == "GBK" && candidate.Value == "王菲" && !candidate.NeedsReview {
			found = true
		}
	}
	if !found {
		t.Fatalf("legacy latin display form no longer auto-decoded: %+v", LegacyEncoding(string(latin)))
	}
	if _, _, ok := DecodeLegacy(string(latin)); !ok {
		t.Fatal("legacy latin display form should still have an auto-usable candidate")
	}
}

func TestVerifyProposalVersionBaselineIsolatedByField(t *testing.T) {
	path := "/music/Live Forever (Cover Demo Remix).flac"
	for _, proposal := range []Proposal{
		{Field: "year", Value: "2011", Before: "2011", Path: path, OriginalTags: map[string][]string{"DATE": {"2011"}, "TITLE": {"Live Forever"}}},
		{Field: "artist", Value: "Oasis", Before: "Oasis", Path: path, OriginalTags: map[string][]string{"ARTIST": {"Oasis"}, "TITLE": {"Live Forever"}}},
		{Field: "track_number", Value: "3", Before: "03", Path: path, OriginalTags: map[string][]string{"TRACKNUMBER": {"03"}, "TITLE": {"Live Forever"}}},
	} {
		result := VerifyProposal(proposal)
		if result.VersionConflict || !result.OK || !result.Verified {
			t.Fatalf("non-version field %q was affected by path version words: %+v", proposal.Field, result)
		}
	}
	// 标题字段已有明确基线时忽略文件名中的 Live。
	titleWithTag := VerifyProposal(Proposal{
		Field: "title", Value: "Song", Quote: "Song", Before: "Song",
		OriginalTags: map[string][]string{"TITLE": {"Song"}}, Path: "/music/Song (Live).flac",
	})
	if titleWithTag.VersionConflict || !titleWithTag.OK {
		t.Fatalf("title tag baseline should not be polluted by filename: %+v", titleWithTag)
	}
	// 标题缺少标签/Before 基线时才允许用文件名兜底。
	titleFromPath := VerifyProposal(Proposal{
		Field: "title", Value: "Live Forever (Remaster)", Quote: "Live Forever",
		Path: "/music/Live Forever.flac",
	})
	if !titleFromPath.NeedsReview || !titleFromPath.VersionConflict {
		t.Fatalf("title fallback basename should still guard version words: %+v", titleFromPath)
	}
}

func TestVerifyProposalNormalizesTraditionalJapaneseAndFullwidthVersions(t *testing.T) {
	pairs := [][2]string{
		{"现场版", "現場版"}, {"演唱会", "演唱會"}, {"纯音乐", "純音樂"}, {"母带", "母帶"},
		{"重制", "重製"}, {"不插电", "不插電"}, {"小样", "小樣"},
	}
	for _, pair := range pairs {
		left := strings.Join(VersionTags(pair[0]), ",")
		right := strings.Join(VersionTags(pair[1]), ",")
		if left == "" || left != right {
			t.Fatalf("traditional equivalent %q/%q not normalized: left=%q right=%q", pair[0], pair[1], left, right)
		}
		result := VerifyProposal(Proposal{
			Field: "title", Value: pair[1], Path: "/music/" + pair[1] + ".flac", Before: pair[0],
			OriginalTags: map[string][]string{"TITLE": {pair[0]}},
		})
		if result.VersionConflict || !result.OK || !result.Verified {
			t.Fatalf("simplified-to-traditional conversion blocked for %q: %+v", pair[1], result)
		}
	}
	for _, keyword := range []string{
		"現場", "純音樂", "演唱會", "母帶", "重製", "不插電", "小樣", "伴奏",
		"ライブ", "リミックス", "インスト", "アコースティック", "カバー", "デモ", "リマスター",
		"ＬＩＶＥ", "Ｒｅｍｉｘ",
	} {
		original := "Track"
		proposal := "Track (" + keyword + ")"
		result := VerifyProposal(Proposal{
			Field: "title", Value: proposal, Quote: proposal, Before: original,
			OriginalTags: map[string][]string{"TITLE": {original}},
		})
		if !result.NeedsReview || !result.VersionConflict {
			t.Fatalf("version keyword %q added without conflict: %+v", keyword, result)
		}
	}
}

// MusicOps 给每份歌词末尾统一署名「- Presented by : MusicOps -」。署名不是刮削内容：
// 校验时先剥掉再逐字比对，带署名的歌词提案仍然可以对照原始标签通过。
func TestVerifyProposalAcceptsAttributedLyrics(t *testing.T) {
	original := "[00:01.00]第一句\n[00:02.00]第二句"
	attributed := "[00:01.00]第一句\n[00:02.00]第二句\n[00:03.00]- Presented by : MusicOps -"
	plainAttributed := original + "\n- Presented by : MusicOps -"
	for _, value := range []string{attributed, plainAttributed} {
		result := VerifyProposal(Proposal{
			Field: "lyrics", Value: value,
			OriginalTags: map[string][]string{"LYRICS": {original}},
		})
		if !result.OK || !result.Verified || result.NeedsReview {
			t.Fatalf("attributed lyrics rejected: %+v", result)
		}
	}
	// 真正被篡改的歌词内容仍然要拦下来。
	tampered := VerifyProposal(Proposal{
		Field: "lyrics", Value: original + "\n[00:03.00]编造的句子\n- Presented by : MusicOps -",
		OriginalTags: map[string][]string{"LYRICS": {original}},
	})
	if tampered.OK || !tampered.NeedsReview {
		t.Fatalf("tampered lyrics accepted: %+v", tampered)
	}
}
