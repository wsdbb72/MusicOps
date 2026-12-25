package lrc

import (
	"strings"
	"testing"
)

func TestAppendAttributionEmptyAndWhitespaceUnchanged(t *testing.T) {
	for _, input := range []string{"", "   ", "\n\r\n \t"} {
		if got := AppendMusicOpsLyricsAttribution(input); got != input {
			t.Fatalf("AppendMusicOpsLyricsAttribution(%q)=%q", input, got)
		}
	}
	if got := AppendMusicOpsTextAttribution(""); got != "" {
		t.Fatalf("AppendMusicOpsTextAttribution(\"\")=%q", got)
	}
	if got := AppendMusicOpsTextAttribution(" \n\t "); got != " \n\t " {
		t.Fatalf("AppendMusicOpsTextAttribution(whitespace)=%q", got)
	}
}

func TestAppendAttributionPlainTextInput(t *testing.T) {
	got := AppendMusicOpsLyricsAttribution("第一行\n第二行")
	if got != "第一行\n第二行\n- Presented by : MusicOps -" {
		t.Fatalf("plain text got %q", got)
	}
}

func TestAppendAttributionTimedLRCAdvancesOneSecond(t *testing.T) {
	input := "[ti:Song]\n[00:10.00]第一句\n[04:12.34]最后一句"
	got := AppendMusicOpsLyricsAttribution(input)
	if got != input+"\n[04:13.34]- Presented by : MusicOps -" {
		t.Fatalf("timed LRC got %q", got)
	}
	parsed, err := Parse(got)
	if err != nil {
		t.Fatalf("attributed LRC no longer parses: %v", err)
	}
	if parsed.Meta["ti"] != "Song" {
		t.Fatalf("metadata header lost: %v", parsed.Meta)
	}
	if last := parsed.Lines[len(parsed.Lines)-1]; last.TimeMS != 253340 || last.Text != LyricsAttributionText {
		t.Fatalf("signature line = %+v", last)
	}
}

func TestAppendAttributionTimedLRCCarriesMinuteBoundary(t *testing.T) {
	got := AppendMusicOpsLyricsAttribution("[03:59.50]末句")
	if got != "[03:59.50]末句\n[04:00.50]- Presented by : MusicOps -" {
		t.Fatalf("minute rollover got %q", got)
	}
}

func TestAppendAttributionFallsBackWithoutTimelineOrAtCeiling(t *testing.T) {
	if got := AppendMusicOpsLyricsAttribution("纯文本歌词"); got != "纯文本歌词\n- Presented by : MusicOps -" {
		t.Fatalf("plain fallback got %q", got)
	}
	if got := AppendMusicOpsLyricsAttribution("[99:58.20]尾声"); got != "[99:58.20]尾声\n- Presented by : MusicOps -" {
		t.Fatalf("ceiling fallback got %q", got)
	}
	// Just under the ceiling still gets a timestamp.
	if got := AppendMusicOpsLyricsAttribution("[99:57.00]尾声"); got != "[99:57.00]尾声\n[99:58.00]- Presented by : MusicOps -" {
		t.Fatalf("near-ceiling stamp got %q", got)
	}
}

func TestAppendAttributionIsIdempotent(t *testing.T) {
	once := AppendMusicOpsLyricsAttribution("[00:01.00]开始")
	twice := AppendMusicOpsLyricsAttribution(once)
	if twice != once {
		t.Fatalf("second append changed the document: %q -> %q", once, twice)
	}
	alreadyPlain := "第一段\n- Presented by : MusicOps -"
	if got := AppendMusicOpsLyricsAttribution(alreadyPlain); got != alreadyPlain {
		t.Fatalf("plain signature duplicated: %q", got)
	}
	alreadyStamped := "[04:13.34]- Presented by : MusicOps -\n[04:14.00]补一句"
	if got := AppendMusicOpsLyricsAttribution(alreadyStamped); got != alreadyStamped {
		t.Fatalf("mid-document signature duplicated: %q", got)
	}
}

func TestAppendAttributionKeepsBilingualAndMultiTimestampLines(t *testing.T) {
	input := "[ar:Artist][00:05.00][00:12.00]Hello / 你好\n[00:20.00]World / 世界"
	got := AppendMusicOpsLyricsAttribution(input)
	if got != input+"\n[00:21.00]- Presented by : MusicOps -" {
		t.Fatalf("bilingual got %q", got)
	}
	if !ContainsAttribution(got) || ContainsAttribution(input) {
		t.Fatalf("detection wrong: before=%v after=%v", ContainsAttribution(input), ContainsAttribution(got))
	}
	parsed, err := Parse(got)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(parsed.Lines) != 4 {
		t.Fatalf("multi-timestamp line lost: %+v", parsed.Lines)
	}
}

func TestAppendAttributionPreservesCarriageReturnsAndOffset(t *testing.T) {
	input := "[offset:+500]\r\n[01:00.00]一句"
	got := AppendMusicOpsLyricsAttribution(input)
	if got != input+"\r\n[01:01.00]- Presented by : MusicOps -" {
		t.Fatalf("CRLF document got %q", got)
	}
	parsed, err := Parse(got)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if parsed.OffsetMS != 500 {
		t.Fatalf("offset lost: %d", parsed.OffsetMS)
	}
}

func TestLastTimestampMSIgnoresTagsAndInvalidBrackets(t *testing.T) {
	if _, ok := LastTimestampMS("[ti:x]\nplain"); ok {
		t.Fatal("plain text reported a timestamp")
	}
	if ms, ok := LastTimestampMS("[ti:x]\n[00:10.00]a\n[bogus]\n[02:03.456]b"); !ok || ms != 123456 {
		t.Fatalf("ms=%d ok=%v", ms, ok)
	}
}

func TestFormatRoundTripWithAttribution(t *testing.T) {
	attributed := AppendMusicOpsLyricsAttribution("[00:01.00]一句\n[00:02.00]二句")
	parsed, err := Parse(attributed)
	if err != nil {
		t.Fatal(err)
	}
	formatted := parsed.Format()
	if !strings.Contains(formatted, "[00:03.00] "+LyricsAttributionText) {
		t.Fatalf("round-trip lost the signature: %q", formatted)
	}
}

func TestTrimAttributionHandlesPlainAndStampedForms(t *testing.T) {
	timed := "[00:01.00]一句\n[00:02.00]二句"
	if got := TrimAttribution(timed + "\n[00:03.00]- Presented by : MusicOps -"); got != timed {
		t.Fatalf("stamped trim got %q", got)
	}
	plain := "第一行\n第二行"
	if got := TrimAttribution(plain + "\n- Presented by : MusicOps -"); got != plain {
		t.Fatalf("plain trim got %q", got)
	}
	if got := TrimAttribution(timed); got != timed {
		t.Fatalf("document without attribution changed: %q", got)
	}
	// 署名只认整行，歌词正文里出现署名文案不受影响。
	body := "歌词里提到 Present by MusicOps 的写法\n结尾"
	if got := TrimAttribution(body); got != body {
		t.Fatalf("mid-line mention was trimmed: %q", got)
	}
	// 旧署名同样可剥离，便于历史文档校验。
	legacyPlain := "第一行\n第二行\n来自：MusicOps"
	if got := TrimAttribution(legacyPlain); got != "第一行\n第二行" {
		t.Fatalf("legacy plain trim got %q", got)
	}
	for _, legacy := range []string{
		"第一行\n第二行\n来自:MusicOps",
		"第一行\n第二行\nPresent by MusicOps",
		"第一行\n第二行\n- Present by MusicOps -",
		"第一行\n第二行\n- Present by MusicOps",
		"第一行\n第二行\n- Present by : MusicOps -",
		"第一行\n第二行\n- Present by : MusicOps",
		"第一行\n第二行\n- Presented by : MusicOps -",
		"第一行\n第二行\n- Presented by : MusicOps",
	} {
		if got := TrimAttribution(legacy); got != "第一行\n第二行" {
			t.Fatalf("legacy trim %q got %q", legacy, got)
		}
	}
}

func TestAppendAttributionReplacesLegacySignatures(t *testing.T) {
	cases := map[string]string{
		"第一段\n来自:MusicOps":                                    "第一段\n- Presented by : MusicOps -",
		"第一段\n来自：MusicOps":                                    "第一段\n- Presented by : MusicOps -",
		"第一段\n来自:musicops":                                    "第一段\n- Presented by : MusicOps -",
		"第一段\nPresent by MusicOps":                            "第一段\n- Presented by : MusicOps -",
		"第一段\n- Present by MusicOps -":                        "第一段\n- Presented by : MusicOps -",
		"第一段\n- Present by MusicOps":                          "第一段\n- Presented by : MusicOps -",
		"第一段\n- Presented by : MusicOps -":                    "第一段\n- Presented by : MusicOps -",
		"第一段\n- Presented by : MusicOps":                      "第一段\n- Presented by : MusicOps -",
		"第一段\n- Present by : MusicOps -":                      "第一段\n- Presented by : MusicOps -",
		"第一段\n- Present by : MusicOps":                        "第一段\n- Presented by : MusicOps -",
		"[00:10.00]一句\n[00:20.00]来自:MusicOps":                 "[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -",
		"[00:10.00]一句\n[00:20.00]Present by MusicOps":         "[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -",
		"[00:10.00]一句\n[00:20.00]- Present by MusicOps -":     "[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -",
		"[00:10.00]一句\n[00:20.00]- Present by MusicOps":       "[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -",
		"[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -": "[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -",
		"[00:10.00]一句\n[00:20.00]- Presented by : MusicOps":   "[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -",
		"[00:10.00]一句\n[00:20.00]- Present by : MusicOps -":   "[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -",
		"[00:10.00]一句\n[00:20.00]- Present by : MusicOps":     "[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -",
		"[00:10.00]一句\n[00:20.00]- Present by: MusicOps -":    "[00:10.00]一句\n[00:20.00]- Presented by : MusicOps -",
	}
	for input, want := range cases {
		if got := AppendMusicOpsLyricsAttribution(input); got != want {
			t.Fatalf("legacy normalize %q got %q, want %q", input, got, want)
		}
		// 再次调用必须幂等，不叠加两条署名。
		if again := AppendMusicOpsLyricsAttribution(want); again != want {
			t.Fatalf("idempotent %q got %q", want, again)
		}
	}
	// 正文里提到旧署名文案不得改写，只规范化整行署名。
	body := "第一行提到来自:MusicOps 的写法\n第二行"
	got := AppendMusicOpsLyricsAttribution(body)
	if got != body+"\n- Presented by : MusicOps -" {
		t.Fatalf("body content rewritten: %q", got)
	}
}

func TestAppendMusicOpsTextAttributionIdempotentAndLegacyReplace(t *testing.T) {
	if got := AppendMusicOpsTextAttribution(""); got != "" {
		t.Fatalf("empty text changed: %q", got)
	}
	once := AppendMusicOpsTextAttribution("专辑简介\n（简介来源：wikipedia）")
	if once != "专辑简介\n（简介来源：wikipedia）\n- Presented by : MusicOps" {
		t.Fatalf("description attribution got %q", once)
	}
	if twice := AppendMusicOpsTextAttribution(once); twice != once {
		t.Fatalf("description attribution duplicated: %q", twice)
	}
	for _, legacy := range []string{
		"简介\n来自:MusicOps",
		"简介\n来自：MusicOps",
		"简介\n来自:musicops",
		"简介\nPresent by MusicOps",
		"简介\n- Present by MusicOps -",
		"简介\n- Present by MusicOps",
		"简介\n- Present by : MusicOps",
		"简介\n- Present by : MusicOps -",
		"简介\n- Presented by : MusicOps",
		"简介\n- Presented by : MusicOps -",
	} {
		if got := AppendMusicOpsTextAttribution(legacy); got != "简介\n- Presented by : MusicOps" {
			t.Fatalf("legacy description %q got %q", legacy, got)
		}
	}
	body := "简介里提到 Present by MusicOps 的正文"
	if got := AppendMusicOpsTextAttribution(body); got != body+"\n- Presented by : MusicOps" {
		t.Fatalf("description body rewritten: %q", got)
	}
	// 已有重复署名（新旧混合或连续两次）必须收敛为单次署名。
	for _, dup := range []string{
		"简介\n- Presented by : MusicOps\n- Presented by : MusicOps",
		"简介\n- Present by : MusicOps\n\n- Presented by : MusicOps",
		"简介\n来自:MusicOps\n- Presented by : MusicOps -",
	} {
		if got := AppendMusicOpsTextAttribution(dup); got != "简介\n- Presented by : MusicOps" {
			t.Fatalf("duplicate description %q got %q", dup, got)
		}
	}
}

func TestInstrumentalLyricsFixedTwoLinesAndPlaceholderMigration(t *testing.T) {
	want := "纯音乐,敬请欣赏\n- Presented by : MusicOps -"
	if InstrumentalLyricsText != want || InstrumentalLyricsLine != "纯音乐,敬请欣赏" {
		t.Fatalf("instrumental template = %q / %q", InstrumentalLyricsText, InstrumentalLyricsLine)
	}
	for _, title := range []string{
		"Song (Instrumental)", "纯音乐", "夜的钢琴曲（器乐版）",
		"Song (伴奏)", "Song (Off Vocal)", "曲目（純音樂）",
	} {
		if !IsInstrumentalTitle(title) {
			t.Fatalf("title %q not detected as instrumental", title)
		}
		if got := NormalizeLyricsForTrack("", title); got != want {
			t.Fatalf("empty instrumental %q got %q", title, got)
		}
		if got := NormalizeLyricsForTrack("should be replaced\nsecond line", title); got != want {
			t.Fatalf("instrumental title %q kept placeholder lyrics: %q", title, got)
		}
		if again := NormalizeLyricsForTrack(want, title); again != want {
			t.Fatalf("instrumental normalization not idempotent for %q: %q", title, again)
		}
	}
	for _, placeholder := range []string{
		"纯音乐",
		"純音樂",
		"Instrumental",
		"[00:00.00]Instrumental",
		"纯音乐,敬请欣赏",
		"纯音乐，敬请欣赏",
		"此歌曲为纯音乐，请欣赏",
		"纯音乐\n- Present by : MusicOps -",
		"纯音乐,敬请欣赏\r\n- Presented by : MusicOps -",
		want,
	} {
		if got := AppendMusicOpsLyricsAttribution(placeholder); got != want {
			t.Fatalf("placeholder %q got %q", placeholder, got)
		}
		if again := AppendMusicOpsLyricsAttribution(want); again != want {
			t.Fatalf("instrumental template not idempotent: %q", again)
		}
		if !IsInstrumentalLyrics(want) || !IsInstrumentalPlaceholderLyrics(want) {
			t.Fatalf("instrumental template classification failed for %q", placeholder)
		}
	}
	if got := NormalizeLyricsForTrack("Instrumental", "普通歌曲"); got != want {
		t.Fatalf("placeholder lyrics for normal title got %q", got)
	}
	for _, text := range []string{
		"第一行\n第二行",
		"This instrumental song has real lyrics",
		"纯音乐\n真正的第二句歌词",
	} {
		if IsInstrumentalPlaceholderLyrics(text) {
			t.Fatalf("real lyrics misclassified as placeholder: %q", text)
		}
	}
	normal := NormalizeLyricsForTrack("第一行", "普通歌曲")
	if normal != "第一行\n- Presented by : MusicOps -" {
		t.Fatalf("normal lyrics changed unexpectedly: %q", normal)
	}
}
