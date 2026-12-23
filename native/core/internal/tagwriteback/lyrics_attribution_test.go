package tagwriteback

import (
	"strings"
	"testing"
)

// 标签写回路径必须为歌词统一追加署名，且重复写回保持幂等。
func TestTagWritebackAppendsLyricsAttribution(t *testing.T) {
	backend := newFakeBackend(map[string]map[string][]string{
		"/library/song.flac": {"TITLE": {"song"}},
	})
	service := New(openTestEngine(t), backend)
	run, err := service.Apply([]ChangeInput{
		{Path: "/library/song.flac", Tags: map[string][]string{"LYRICS": {"[00:01.00]第一行\n[00:02.00]第二行"}}},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusApplied {
		t.Fatalf("apply status = %+v", run)
	}
	got := backend.tags("/library/song.flac")["LYRICS"]
	if len(got) != 1 || !strings.HasSuffix(got[0], "[00:03.00]- Presented by : MusicOps -") {
		t.Fatalf("lyrics = %v", got)
	}
	// 再次写回同一歌词（已含署名）不得重复追加。
	run2, err := service.Apply([]ChangeInput{
		{Path: "/library/song.flac", Tags: map[string][]string{"LYRICS": {got[0]}}},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if run2.Status != StatusApplied {
		t.Fatalf("second apply = %+v", run2)
	}
	again := backend.tags("/library/song.flac")["LYRICS"]
	if len(again) != 1 || strings.Count(again[0], "- Presented by : MusicOps -") != 1 {
		t.Fatalf("attribution duplicated: %v", again)
	}
}
