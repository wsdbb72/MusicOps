package app

import (
	"slices"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
	"github.com/wsdbb72/MusicOps/native/core/internal/reviewmatch"
	"github.com/wsdbb72/MusicOps/native/core/internal/songversion"
)

func TestStreamingResilience_QobuzArtistAndAlbumArtistNoFalseRejection(t *testing.T) {
	// 1. 本名 performer + 艺名 AlbumArtist（Tim Bergling / Avicii）不再因拼接双射被误杀
	plan := SearchPlan{
		ExpectedTitle:    "Wake Me Up",
		PlaylistTrack:    "Wake Me Up",
		ExpectedArtist:   "Avicii",
		ExpectedDuration: 247,
	}
	ranked := rankQobuzTracks(plan, []qobuz.Track{
		{
			ID:              "q1",
			Title:           "Wake Me Up",
			Artist:          "Tim Bergling",
			AlbumArtist:     "Avicii",
			Album:           "True",
			Duration:        247,
			Streamable:      true,
			MaxBitDepth:     24,
			MaxSamplingRate: 96,
			HiresStreamable: true,
		},
	})
	if len(ranked) != 1 || ranked[0].ID != "q1" {
		t.Fatalf("expected Avicii/Tim Bergling track matched, got %+v", ranked)
	}

	// 2. 曲目落在 Various Artists OST 下时不再因拼接 Various Artists 误杀
	ostPlan := SearchPlan{
		ExpectedTitle:    "孤勇者 (《英雄联盟：双城之战》动画剧集中文主题曲)",
		PlaylistTrack:    "孤勇者 (《英雄联盟：双城之战》动画剧集中文主题曲)",
		ExpectedArtist:   "陈奕迅",
		ExpectedDuration: 256,
	}
	ostRanked := rankQobuzTracks(ostPlan, []qobuz.Track{
		{
			ID:              "q2",
			Title:           "孤勇者",
			Artist:          "Eason Chan",
			AlbumArtist:     "Various Artists",
			Album:           "Arcane League of Legends",
			Duration:        256,
			Streamable:      true,
			MaxBitDepth:     24,
			MaxSamplingRate: 48,
			HiresStreamable: true,
		},
	})
	if len(ostRanked) != 1 || ostRanked[0].ID != "q2" {
		t.Fatalf("expected OST track matched despite promo bracket and Various Artists, got %+v", ostRanked)
	}
}

func TestStreamingResilience_SearchQueriesCleanPromoAndAddLatinAlias(t *testing.T) {
	plan := SearchPlan{
		Query:          "某错误合辑名",
		ExpectedTitle:  "某错误合辑名",
		PlaylistTrack:  "孤勇者 (《英雄联盟：双城之战》动画剧集中文主题曲)",
		ExpectedArtist: "陈奕迅",
	}
	queries := qobuzSearchQueries(plan)
	if len(queries) < 3 {
		t.Fatalf("expected >= 3 queries, got %v", queries)
	}
	if queries[0] != "陈奕迅 孤勇者" {
		t.Fatalf("expected first query to use clean title without promo bracket, got %q (all=%v)", queries[0], queries)
	}
	if !slices.Contains(queries, "Eason Chan 孤勇者") {
		t.Fatalf("expected Latin alias query 'Eason Chan 孤勇者', got %v", queries)
	}
}

func TestStreamingResilience_RemasterAllowedButRealVersionsStrictlyBlocked(t *testing.T) {
	// Remaster 豁免
	if songversion.ConflictForStreaming("Hotel California", "Hotel California (2013 Remaster)") {
		t.Fatal("expected Remaster not to conflict in streaming")
	}
	// 网易云宣传括号不触发冲突
	if songversion.ConflictForStreaming("大鱼 (动画电影《大鱼海棠》印象曲)", "大鱼") {
		t.Fatal("expected promo OST bracket not to conflict")
	}
	// 真实版本护栏必须严格保留
	blocked := [][2]string{
		{"海阔天空", "海阔天空 (Live)"},
		{"晴天", "晴天 (伴奏)"},
		{"晴天", "晴天 (Instrumental)"},
		{"NIGHT DANCER", "NIGHT DANCER (粤语版)"},
		{"红莲华", "红莲华 (TV Size)"},
		{"青花瓷", "青花瓷 (翻唱)"},
		{"Shape of You", "Shape of You (Acoustic)"},
	}
	for _, pair := range blocked {
		if !songversion.ConflictForStreaming(pair[0], pair[1]) {
			t.Fatalf("expected real version conflict between %q and %q", pair[0], pair[1])
		}
	}
}

func TestStreamingResilience_CollaboratorsAndTraditionalChinese(t *testing.T) {
	// 1. 合作歌手落在曲名 (feat. ...) + 英文逗号多歌手
	plan := SearchPlan{
		ExpectedTitle:    "千里之外",
		PlaylistTrack:    "千里之外",
		ExpectedArtist:   "周杰伦 / 费玉清",
		ExpectedDuration: 256,
	}
	featCard := streamSong{
		ID:       "am1",
		Source:   "applemusic",
		Name:     "千里之外 (feat. Fei Yu-Ching)",
		Artist:   "Jay Chou",
		Album:    "依然范特西",
		Duration: 256,
	}
	if _, ok := streamCandidateScore(plan, featCard); !ok {
		t.Fatal("expected feat-in-title + Latin alias candidate to match")
	}
	commaCard := streamSong{
		ID:       "q3",
		Source:   "qobuz",
		Name:     "千里之外",
		Artist:   "Jay Chou, Fei Yu-Ching",
		Album:    "依然范特西",
		Duration: 256,
	}
	if _, ok := streamCandidateScore(plan, commaCard); !ok {
		t.Fatal("expected comma-separated Latin alias collaborators to match")
	}

	// 2. 完整 OpenCC 繁简（軌跡 vs 轨迹）
	tradPlan := SearchPlan{
		ExpectedTitle:    "轨迹",
		PlaylistTrack:    "轨迹",
		ExpectedArtist:   "周杰伦",
		ExpectedDuration: 325,
	}
	tradCard := streamSong{
		ID:       "q4",
		Source:   "qobuz",
		Name:     "軌跡",
		Artist:   "周傑倫",
		Album:    "尋找周杰倫",
		Duration: 325,
	}
	if _, ok := streamCandidateScore(tradPlan, tradCard); !ok {
		t.Fatal("expected Traditional Chinese title '軌跡' to match Simplified '轨迹'")
	}
}

func TestStreamingResilience_ReviewMatchPTFixes(t *testing.T) {
	// 1. 多歌手中英文别名在四站 PT 匹配通过
	res := reviewmatch.CompareSource("redacted", "依然范特西", "周杰伦 / 费玉清", reviewmatch.Hit{
		Title:   "依然范特西",
		Artists: []string{"Jay Chou", "Fei Yu-Ching"},
	})
	if !res.Pass {
		t.Fatalf("expected multi-artist bilingual alias match in reviewmatch, got %+v", res)
	}

	// 2. 繁简专辑名匹配通过（十一月的蕭邦 vs 十一月的萧邦）
	resTrad := reviewmatch.CompareSource("open.cd", "十一月的萧邦", "周杰伦", reviewmatch.Hit{
		Title:   "[2005] 周傑倫 - 十一月的蕭邦 FLAC",
		Artists: []string{"周傑倫"},
	})
	if !resTrad.Pass {
		t.Fatalf("expected open.cd Traditional + leading year to match, got %+v", resTrad)
	}
}
