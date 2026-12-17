package parser

import (
	"slices"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/library/parser/parsertest"
)

func TestM4APublisherAtomLabelAndRawTag(t *testing.T) {
	const publisher = "Polydor"
	item := repairM4AAtom("\xa9pub", repairM4AData(1, []byte(publisher)))
	observation := readRawTagFixture(t, "track.m4a", lyricsM4A("mp4a", item))
	if observation.Label != publisher {
		t.Errorf("厂牌 = %q，期望 %q", observation.Label, publisher)
	}
	want := RawTag{Key: "©pub", Value: publisher}
	if !slices.Contains(observation.RawTags, want) {
		t.Errorf("原始标签 = %+v，期望包含 %+v", observation.RawTags, want)
	}
}

func TestM4ALabelMatchesFLACLabelPrecedence(t *testing.T) {
	flac := parsertest.FLACWithComments(t, []string{"LABEL=甲", "PUBLISHER=乙"})
	flacLabel := parseLyricsFixture(t, "track.flac", flac).Label
	if flacLabel != "甲" {
		t.Fatalf("FLAC 厂牌 = %q，期望 %q", flacLabel, "甲")
	}

	items := repairM4AFreeform("LABEL", "甲")
	items = append(items, repairM4AAtom("\xa9pub", repairM4AData(1, []byte("乙")))...)
	if got := parseLyricsFixture(t, "track.m4a", lyricsM4A("mp4a", items)).Label; got != flacLabel {
		t.Errorf("M4A 厂牌 = %q，期望与 FLAC 的 %q 一致", got, flacLabel)
	}
}

func TestM4AFreeformLabelAliases(t *testing.T) {
	const label = "测试厂牌"
	for _, name := range []string{"PUBLISHER", "ORGANIZATION"} {
		t.Run(name, func(t *testing.T) {
			item := repairM4AFreeform(name, label)
			if got := parseLyricsFixture(t, "track.m4a", lyricsM4A("mp4a", item)).Label; got != label {
				t.Errorf("厂牌 = %q，期望 %q", got, label)
			}
		})
	}
}
