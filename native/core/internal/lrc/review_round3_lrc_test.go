package lrc

import (
	"strings"
	"testing"
)

func TestAppendMusicOpsTextAttributionStripsInteriorSignatures(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "interior current signature before source note",
			input: "这是一张经典专辑。\n- Presented by : MusicOps\n（简介由 wikipedia 提供，MusicOps AI 译为简体中文；https://example.invalid）",
			want:  "这是一张经典专辑。\n（简介由 wikipedia 提供，MusicOps AI 译为简体中文；https://example.invalid）\n- Presented by : MusicOps",
		},
		{
			name:  "interior legacy signature and trailing signature",
			input: "第一段\n- Present by : MusicOps -\n\n（简介来源：wikipedia，https://example.invalid）\n来自:MusicOps",
			want:  "第一段\n\n（简介来源：wikipedia，https://example.invalid）\n- Presented by : MusicOps",
		},
		{
			name:  "inline mention stays intact",
			input: "正文提到 Present by MusicOps 的字样\n（简介来源：wikipedia）",
			want:  "正文提到 Present by MusicOps 的字样\n（简介来源：wikipedia）\n- Presented by : MusicOps",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AppendMusicOpsTextAttribution(tc.input)
			if got != tc.want {
				t.Fatalf("got:\n%q\nwant:\n%q", got, tc.want)
			}
			if count := strings.Count(got, TextAttributionText); count != 1 {
				t.Fatalf("expected exactly 1 attribution, got %d in %q", count, got)
			}
			if again := AppendMusicOpsTextAttribution(got); again != got {
				t.Fatalf("not idempotent:\n%q -> %q", got, again)
			}
		})
	}
}

func TestAppendMusicOpsLyricsAttributionCollapsesDuplicateTrailing(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "duplicate plain trailing signatures",
			input: "第一句\n- Presented by : MusicOps -\n- Presented by : MusicOps -",
			want:  "第一句\n- Presented by : MusicOps -",
		},
		{
			name:  "mixed legacy and current trailing signatures with blank line",
			input: "[00:01.00]第一句\n[00:02.00]- Present by : MusicOps -\n\n- Presented by : MusicOps -",
			want:  "[00:01.00]第一句\n[00:02.00]- Presented by : MusicOps -",
		},
		{
			name:  "single mid-document signature kept unchanged",
			input: "[04:13.34]- Presented by : MusicOps -\n[04:14.00]补一句",
			want:  "[04:13.34]- Presented by : MusicOps -\n[04:14.00]补一句",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AppendMusicOpsLyricsAttribution(tc.input)
			if got != tc.want {
				t.Fatalf("got:\n%q\nwant:\n%q", got, tc.want)
			}
		})
	}
}

func TestFoldOffsetPreservingLinesKeepsBilingualAndInstrumental(t *testing.T) {
	bilingual := "[ti:Song]\n[offset:+500]\n[00:01.00] Hello world\n你好世界\n[00:02.50] Goodbye\n再见\n[00:03.50]- Presented by : MusicOps -"
	got := FoldOffsetPreservingLines(bilingual)
	if strings.Contains(got, "[offset:") {
		t.Fatalf("offset tag survived: %q", got)
	}
	for _, want := range []string{"[ti:Song]", "[00:01.50] Hello world\n你好世界\n", "[00:03.00] Goodbye\n再见\n", "[00:04.00]- Presented by : MusicOps -"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}

	clamped := "[offset:-5000]\n[00:01.00] Early\n早安"
	gotClamped := FoldOffsetPreservingLines(clamped)
	if !strings.Contains(gotClamped, "[00:00.00] Early\n早安") {
		t.Fatalf("negative offset clamp failed: %q", gotClamped)
	}

	if gotInst := FoldOffsetPreservingLines(InstrumentalLyricsText); gotInst != InstrumentalLyricsText {
		t.Fatalf("instrumental text changed: %q", gotInst)
	}
}
