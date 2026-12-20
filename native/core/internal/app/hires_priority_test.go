package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
	"github.com/wsdbb72/MusicOps/native/core/internal/reviewmatch"
	"github.com/wsdbb72/MusicOps/native/core/internal/trackersearch"
)

func TestHiresPriorityRankingStrictlyOrdersHiresLosslessLossy(t *testing.T) {
	plan := SearchPlan{Budget: 2}
	hiResCandidate := trackersearch.Candidate{
		CandidateID: "open.cd:1", Title: "Album [24bit 96kHz FLAC]",
		Media:     map[string]any{"format": "FLAC", "encoding": "24bit Lossless"},
		Seeders:   intPointer(1),
		SiteFlags: map[string]any{},
	}
	cdCandidate := trackersearch.Candidate{
		CandidateID: "dicmusic:2", Title: "Album [FLAC]",
		Media:     map[string]any{"format": "FLAC", "encoding": "Lossless"},
		Seeders:   intPointer(50),
		SiteFlags: map[string]any{"canUseToken": true, "isPersonalFreeleech": true},
	}
	lossyCandidate := trackersearch.Candidate{
		CandidateID: "open.cd:3", Title: "Album [MP3 320]",
		Media:   map[string]any{"format": "MP3", "encoding": "320"},
		Seeders: intPointer(99),
	}
	hiRank, hiOK := candidateQuality(plan, "open.cd", hiResCandidate)
	cdRank, cdOK := candidateQuality(plan, "dicmusic", cdCandidate)
	lossyRank, lossyOK := candidateQuality(plan, "open.cd", lossyCandidate)
	if !hiOK || !cdOK || !lossyOK {
		t.Fatalf("availability hi=%v cd=%v lossy=%v", hiOK, cdOK, lossyOK)
	}
	if compareCandidateQuality(hiRank, cdRank) <= 0 || compareCandidateQuality(cdRank, hiRank) >= 0 {
		t.Fatalf("Hi-Res must strictly outrank CD lossless: hi=%+v cd=%+v", hiRank, cdRank)
	}
	if compareCandidateQuality(cdRank, lossyRank) <= 0 || compareCandidateQuality(lossyRank, cdRank) >= 0 {
		t.Fatalf("lossless must strictly outrank lossy: cd=%+v lossy=%+v", cdRank, lossyRank)
	}
	if compareCandidateQuality(hiRank, lossyRank) <= 0 {
		t.Fatalf("Hi-Res must outrank lossy: hi=%+v lossy=%+v", hiRank, lossyRank)
	}

	// 显式 Hi-Res 标记即使缺少位深/采样率也归入 Hi-Res；>44.1kHz 同样按 Hi-Res 处理。
	marker := trackersearch.Candidate{
		CandidateID: "open.cd:4", Title: "Album [Hi-Res FLAC]",
		Media: map[string]any{"format": "FLAC", "encoding": "Lossless"}, Seeders: intPointer(2),
	}
	markerRank, ok := candidateQuality(plan, "open.cd", marker)
	if !ok || markerRank.qualityTier() != qualityTierHiRes {
		t.Fatalf("explicit Hi-Res marker not classified as Hi-Res: %+v ok=%v", markerRank, ok)
	}
	if compareCandidateQuality(markerRank, cdRank) <= 0 {
		t.Fatalf("explicit Hi-Res marker must outrank CD: %+v vs %+v", markerRank, cdRank)
	}
	highRate := trackersearch.Candidate{
		CandidateID: "open.cd:5", Title: "Album [48kHz FLAC]",
		Media: map[string]any{"format": "FLAC", "encoding": "Lossless"}, Seeders: intPointer(2),
	}
	highRateRank, ok := candidateQuality(plan, "open.cd", highRate)
	if !ok || highRateRank.qualityTier() != qualityTierHiRes || compareCandidateQuality(highRateRank, cdRank) <= 0 {
		t.Fatalf("48kHz lossless must be Hi-Res tier: %+v ok=%v", highRateRank, ok)
	}

	// 带 -lossy 来源标记的 FLAC 容器永远排在任何无损候选之后。
	lossyTagged := candidateQualityRank{Lossless: 1, BitDepth: 24, SampleRate: 96000, LossySource: 1}
	plainLossless := candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100}
	if compareCandidateQuality(lossyTagged, plainLossless) >= 0 || compareCandidateQuality(plainLossless, lossyTagged) <= 0 {
		t.Fatalf("lossy-tagged candidate must rank below plain lossless: tagged=%+v plain=%+v", lossyTagged, plainLossless)
	}
	engineLossy := streamCandidateQualityRank("tidal", "MusicOps source=tidal-lossy")
	engineLossless := streamCandidateQualityRank("qobuz", "FLAC 16-bit/44.1 kHz")
	if compareCandidateQuality(engineLossy, engineLossless) >= 0 || engineLossy.qualityTier() != qualityTierLossy {
		t.Fatalf("engine -lossy tag must rank below lossless: lossy=%+v lossless=%+v", engineLossy, engineLossless)
	}
}

func TestHiresPriorityWithinSourceRanking(t *testing.T) {
	plan := SearchPlan{ExpectedTitle: "Album", ExpectedArtist: "Artist", PlaylistTrack: "Song", ExpectedDuration: 200}
	qobuzRanked := rankQobuzTracks(plan, []qobuz.Track{
		{ID: "cd", Title: "Song", Artist: "Artist", Album: "Album", Duration: 200, Streamable: true, MaxBitDepth: 16, MaxSamplingRate: 44.1},
		{ID: "hires", Title: "Song", Artist: "Artist", Album: "Album", Duration: 200, Streamable: true, HiresStreamable: true, MaxBitDepth: 24, MaxSamplingRate: 96},
	})
	if len(qobuzRanked) != 2 || qobuzRanked[0].ID != "hires" || qobuzRanked[1].ID != "cd" {
		t.Fatalf("qobuz ranked = %+v, want Hi-Res first", qobuzRanked)
	}
	engineRanked := rankStreamCandidates(plan, "tidal", []streamSong{
		{ID: "cd", Source: "tidal", Name: "Song", Artist: "Artist", Album: "Album", Duration: 200, Quality: "FLAC 16-bit/44.1 kHz"},
		{ID: "lossy", Source: "tidal", Name: "Song", Artist: "Artist", Album: "Album", Duration: 200, Quality: "MP3 320 kbps"},
		{ID: "hires", Source: "tidal", Name: "Song", Artist: "Artist", Album: "Album", Duration: 200, Quality: "FLAC 24-bit/96 kHz"},
	})
	if len(engineRanked) != 3 || engineRanked[0].ID != "hires" || engineRanked[1].ID != "cd" || engineRanked[2].ID != "lossy" {
		t.Fatalf("engine ranked = %+v, want Hi-Res > lossless > lossy", engineRanked)
	}
}

func TestQobuzFileQualityRankInfersHiResFromFormatID(t *testing.T) {
	format27 := qobuzFileQualityRank(qobuz.FileURLResult{FormatID: qobuz.FormatFLAC24_192})
	format16 := qobuzFileQualityRank(qobuz.FileURLResult{FormatID: qobuz.FormatFLAC16, BitDepth: 16, SamplingRate: 44.1})
	if format27.qualityTier() != qualityTierHiRes || format16.qualityTier() != qualityTierLossless {
		t.Fatalf("qobuz format ranks wrong: 27=%+v 6=%+v", format27, format16)
	}
	if !streamCandidateImproves(format16, format27) || streamCandidateImproves(format27, format16) {
		t.Fatal("16-bit Qobuz stream must be replaced by 24-bit Hi-Res, never the reverse")
	}
}

func TestHiresPriorityDeterministicTieBreakers(t *testing.T) {
	songs := []streamSong{
		{ID: "b", Source: "qobuz", Name: "Song B", Quality: "FLAC 16-bit/44.1 kHz"},
		{ID: "a", Source: "tidal", Name: "Song A", Quality: "FLAC 16-bit/44.1 kHz"},
		{ID: "a", Source: "qobuz", Name: "Song A", Quality: "FLAC 16-bit/44.1 kHz"},
		{ID: "z", Source: "applemusic", Name: "Song Z", Quality: "FLAC 16-bit/44.1 kHz"},
	}
	orderOf := func(input []streamSong) []string {
		copySongs := append([]streamSong(nil), input...)
		sort.SliceStable(copySongs, func(i, j int) bool {
			return compareCandidateQuality(streamSongQualityRank(copySongs[i]), streamSongQualityRank(copySongs[j])) > 0
		})
		out := make([]string, 0, len(copySongs))
		for _, song := range copySongs {
			out = append(out, song.Source+":"+song.ID)
		}
		return out
	}
	first := orderOf(songs)
	second := orderOf([]streamSong{songs[3], songs[1], songs[0], songs[2]})
	if strings.Join(first, ",") != strings.Join(second, ",") {
		t.Fatalf("tie-break order depends on input order: %v vs %v", first, second)
	}
	want := []string{"tidal:a", "qobuz:a", "qobuz:b", "applemusic:z"}
	if strings.Join(first, ",") != strings.Join(want, ",") {
		t.Fatalf("tie-break order = %v, want %v", first, want)
	}
	if streamSourcePriority("tidal") <= streamSourcePriority("qobuz") || streamSourcePriority("qobuz") <= streamSourcePriority("playlist") {
		t.Fatal("canonical source priority order is not normalized as expected")
	}

	// 完全相同音质/来源/标题下按归一化标识稳定裁决，镜像参数符号相反。
	left := candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100, SourceOrder: 8, Title: "song", ID: "a"}
	right := candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100, SourceOrder: 8, Title: "song", ID: "b"}
	if compareCandidateQuality(left, right) <= 0 || compareCandidateQuality(right, left) >= 0 {
		t.Fatalf("id tie-break not deterministic: left=%d right=%d", compareCandidateQuality(left, right), compareCandidateQuality(right, left))
	}
	if compareCandidateQuality(left, left) != 0 {
		t.Fatal("identical ranks must compare equal")
	}
}

func TestStreamFallbackTieBreaksAndHiResProbing(t *testing.T) {
	// 有损候选先取得时，仍应接受后续严格更高音质的 Hi-Res；反向则绝不降级。
	lossy := candidateQualityRank{LossySource: 1}
	lossless := candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100}
	hiRes := candidateQualityRank{Lossless: 1, BitDepth: 24, SampleRate: 96000, HiRes: 1}
	if !streamCandidateImproves(lossy, lossless) || !streamCandidateImproves(lossless, hiRes) || !streamCandidateImproves(lossy, hiRes) {
		t.Fatal("higher sound quality must improve over lossy/lossless")
	}
	if streamCandidateImproves(hiRes, lossy) || streamCandidateImproves(hiRes, lossless) || streamCandidateImproves(lossless, lossless) {
		t.Fatal("equal or lower quality must not replace the existing fallback")
	}

	steps := []downloadpolicy.Step{{Name: "tidal"}, {Name: "qobuz"}, {Name: "applemusic"}, {Name: "migu"}, {Name: "qianqian"}, {Name: "joox"}, {Name: "playlist"}}
	if !laterStreamStepMayOfferHiResForTest(steps) {
		t.Fatal("fallback chain with tidal/applemusic should still have Hi-Res-capable steps")
	}
	if streamSourceHiResCapable("migu") || streamSourceHiResCapable("qianqian") || streamSourceHiResCapable("joox") || streamSourceHiResCapable("playlist") {
		t.Fatal("lossy-only/playlist sources must not trigger Hi-Res probe budget")
	}
	if !streamSourceHiResCapable("tidal") || !streamSourceHiResCapable("qobuz") || !streamSourceHiResCapable("applemusic") || !streamSourceHiResCapable("netease") {
		t.Fatal("known Hi-Res-capable sources were misclassified")
	}
}

func laterStreamStepMayOfferHiResForTest(steps []downloadpolicy.Step) bool {
	for _, step := range steps {
		if streamSourceHiResCapable(step.Name) {
			return true
		}
	}
	return false
}

func TestAcquireCandidateOrderSortsTailByQuality(t *testing.T) {
	plan := SearchPlan{
		SelectedSite:        "open.cd",
		SelectedCandidateID: "open.cd:1",
		AcquireCandidates: []AcquireCandidate{
			{Site: "open.cd", CandidateID: "open.cd:1", Title: "Album", Quality: "FLAC 无损 16-bit/44.1 kHz"},
			{Site: "open.cd", CandidateID: "open.cd:2", Title: "Album", Quality: "MP3 320 kbps"},
			{Site: "dicmusic", CandidateID: "dicmusic:9", Title: "Album", Quality: "FLAC 无损 24-bit/96 kHz"},
			{Site: "open.cd", CandidateID: "open.cd:3", Title: "Album", Quality: "FLAC 无损 16-bit/44.1 kHz"},
		},
	}
	got := acquireCandidateOrder(plan)
	ids := make([]string, 0, len(got))
	for _, candidate := range got {
		ids = append(ids, candidate.CandidateID)
	}
	want := "open.cd:1,dicmusic:9,open.cd:3,open.cd:2"
	if strings.Join(ids, ",") != want {
		t.Fatalf("acquire order = %v, want %s", ids, want)
	}
	// 反向输入也应得到相同尾部顺序。
	plan.AcquireCandidates = []AcquireCandidate{
		{Site: "dicmusic", CandidateID: "dicmusic:9", Title: "Album", Quality: "FLAC 无损 24-bit/96 kHz"},
		{Site: "open.cd", CandidateID: "open.cd:3", Title: "Album", Quality: "FLAC 无损 16-bit/44.1 kHz"},
		{Site: "open.cd", CandidateID: "open.cd:2", Title: "Album", Quality: "MP3 320 kbps"},
		{Site: "open.cd", CandidateID: "open.cd:1", Title: "Album", Quality: "FLAC 无损 16-bit/44.1 kHz"},
	}
	again := acquireCandidateOrder(plan)
	gotIDs := make([]string, 0, len(again))
	for _, candidate := range again {
		gotIDs = append(gotIDs, candidate.CandidateID)
	}
	if strings.Join(gotIDs, ",") != want {
		t.Fatalf("reordered acquire order = %v, want %s", gotIDs, want)
	}
}

func TestStagedAudioQualityRankDetectsLossyMarkerAndHiRes(t *testing.T) {
	dir := t.TempDir()
	lossyRaw, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{
		Title: "Song", Raw: map[string][]string{"COMMENT": {"MusicOps source=tidal-lossy"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	lossyPath := filepath.Join(dir, "lossy.flac")
	if err := os.WriteFile(lossyPath, lossyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	hiResRaw, err := flactags.WriteBytes(append(syntheticFLACAtRate(t, 96000, 24, 96000*2), make([]byte, 2048)...), flactags.Tags{Title: "Song"})
	if err != nil {
		t.Fatal(err)
	}
	hiResPath := filepath.Join(dir, "hires.flac")
	if err := os.WriteFile(hiResPath, hiResRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	lossyRank := stagedAudioQualityRank(lossyPath)
	hiResRank := stagedAudioQualityRank(hiResPath)
	if lossyRank.qualityTier() != qualityTierLossy {
		t.Fatalf("-lossy staged FLAC must be lossy tier: %+v", lossyRank)
	}
	if hiResRank.qualityTier() != qualityTierHiRes {
		t.Fatalf("24bit/96kHz staged FLAC must be Hi-Res tier: %+v", hiResRank)
	}
	if compareCandidateQuality(lossyRank, hiResRank) >= 0 || compareCandidateQuality(hiResRank, lossyRank) <= 0 {
		t.Fatalf("hi-res must outrank lossy staged candidate: hires=%+v lossy=%+v", hiResRank, lossyRank)
	}
}

func TestQobuzUpgradeAdmissionRules(t *testing.T) {
	dir := t.TempDir()
	cdPath := filepath.Join(dir, "cd.flac")
	cdRaw, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{Title: "Song"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cdPath, cdRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	lossyPath := filepath.Join(dir, "lossy.flac")
	lossyRaw, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{
		Title: "Song", Raw: map[string][]string{"COMMENT": {"MusicOps source=netease-lossy"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lossyPath, lossyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	cd16 := qobuz.FileURLResult{FormatID: qobuz.FormatFLAC16, BitDepth: 16, SamplingRate: 44.1}
	hiRes24 := qobuz.FileURLResult{FormatID: qobuz.FormatFLAC24_96, BitDepth: 24, SamplingRate: 96}
	hiResFormatOnly := qobuz.FileURLResult{FormatID: qobuz.FormatFLAC24_192}

	if !qobuzTrackUpgradeAdmits(localWorkflowTrack{Codec: "mp3"}, cd16) {
		t.Fatal("lossy local file must be upgradable to Qobuz 16-bit lossless")
	}
	if !qobuzTrackUpgradeAdmits(localWorkflowTrack{Codec: "m4a", Path: "/lib/01.m4a"}, hiRes24) {
		t.Fatal("lossy m4a must be upgradable to Qobuz Hi-Res")
	}
	if !qobuzTrackUpgradeAdmits(localWorkflowTrack{Codec: "flac-lossy", Path: lossyPath}, cd16) {
		t.Fatal("lossy-provenance FLAC must be upgradable to 16-bit lossless")
	}
	localCD := localWorkflowTrack{Codec: "flac", Path: cdPath}
	if qobuzTrackUpgradeAdmits(localCD, cd16) {
		t.Fatal("16-bit local FLAC must not be replaced by same-spec Qobuz FLAC")
	}
	if !qobuzTrackUpgradeAdmits(localCD, hiRes24) {
		t.Fatal("16-bit local FLAC must be upgradable to Qobuz 24-bit Hi-Res")
	}
	if !qobuzTrackUpgradeAdmits(localCD, hiResFormatOnly) {
		t.Fatal("format_id 27 without bit_depth metadata must be inferred as Hi-Res")
	}

	flacPlan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{localCD}}
	if !qobuzUpgradeAdmitsWithRule(flacPlan, hiRes24, true) {
		t.Fatal("FLAC 16 -> 24 upgrade must be admitted when upgrade_hires is enabled")
	}
	if qobuzUpgradeAdmitsWithRule(flacPlan, hiRes24, false) {
		t.Fatal("FLAC 16 -> 24 upgrade must be skipped when upgrade_hires is disabled")
	}
	lossyPlan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{{Codec: "mp3", Path: "/lib/01.mp3"}}}
	if !qobuzUpgradeAdmitsWithRule(lossyPlan, cd16, false) {
		t.Fatal("lossy -> lossless must stay admitted even when Hi-Res upgrade is disabled")
	}
	transcodePlan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{{Codec: "flac-lossy", Path: lossyPath}}}
	if !qobuzUpgradeAdmitsWithRule(transcodePlan, cd16, false) {
		t.Fatal("transcoded FLAC -> lossless must stay admitted even when Hi-Res upgrade is disabled")
	}
	mixedPlan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{localCD, {Codec: "mp3"}}}
	if qobuzUpgradeAdmitsWithRule(mixedPlan, hiRes24, false) || !qobuzUpgradeAdmitsWithRule(mixedPlan, hiRes24, true) {
		t.Fatal("mixed album upgrade must require every lossless track to satisfy the Hi-Res setting")
	}
}

func TestTrackerUpgradeAdmissionRules(t *testing.T) {
	dir := t.TempDir()
	cdPath := filepath.Join(dir, "cd.flac")
	cdRaw, err := flactags.WriteBytes(syntheticFLAC(t, false), flactags.Tags{Title: "Song"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cdPath, cdRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	disabled, enabled := false, true
	lossless16 := candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100}
	hiRes24 := candidateQualityRank{Lossless: 1, BitDepth: 24, SampleRate: 96000, HiRes: 1}
	lossy := candidateQualityRank{BitRate: 320000}

	lossyPlan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{{Codec: "mp3"}}}
	if !upgradeCandidateAdmits(lossyPlan, reviewmatch.Hit{Format: "FLAC"}, lossless16) {
		t.Fatal("lossy -> lossless must be admitted")
	}
	if !upgradeCandidateAdmits(lossyPlan, reviewmatch.Hit{Format: "ALAC"}, lossless16) {
		t.Fatal("lossy -> any lossless format must be admitted")
	}
	if upgradeCandidateAdmits(lossyPlan, reviewmatch.Hit{Format: "FLAC"}, lossy) {
		t.Fatal("lossy candidate must not be admitted as an upgrade")
	}

	cl := localWorkflowTrack{Codec: "flac", Path: cdPath}
	cdPlan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{cl}}
	if upgradeCandidateAdmits(cdPlan, reviewmatch.Hit{Format: "FLAC"}, lossless16) {
		t.Fatal("16-bit FLAC -> 16-bit FLAC must not be admitted")
	}
	if !upgradeCandidateAdmits(cdPlan, reviewmatch.Hit{Format: "FLAC"}, hiRes24) {
		t.Fatal("16-bit FLAC -> 24-bit Hi-Res must be admitted by default")
	}
	cdPlan.UpgradeHiRes = &disabled
	if upgradeCandidateAdmits(cdPlan, reviewmatch.Hit{Format: "FLAC"}, hiRes24) {
		t.Fatal("16-bit FLAC -> 24-bit Hi-Res must be rejected when upgrade_hires is disabled")
	}
	cdPlan.UpgradeHiRes = &enabled
	if !upgradeCandidateAdmits(cdPlan, reviewmatch.Hit{Format: "FLAC"}, hiRes24) {
		t.Fatal("16-bit FLAC -> 24-bit Hi-Res must be admitted when upgrade_hires is enabled")
	}

	transcodePlan := SearchPlan{Scene: "upgrade", LibraryTracks: []localWorkflowTrack{{Codec: "flac-lossy"}}, UpgradeHiRes: &disabled}
	if !upgradeCandidateAdmits(transcodePlan, reviewmatch.Hit{Format: "FLAC"}, lossless16) {
		t.Fatal("transcode -> lossless must be admitted regardless of the Hi-Res setting")
	}
	if !upgradeCandidateAdmits(SearchPlan{Scene: "playlist"}, reviewmatch.Hit{Format: "MP3"}, lossy) {
		t.Fatal("non-upgrade scenes must not be filtered by upgrade admission rules")
	}
}

func TestNeteaseQualityLadderHiResFirstThenLosslessThenLossy(t *testing.T) {
	prevAnalyzer := neteaseSpectrumAnalyzer
	t.Cleanup(func() { neteaseSpectrumAnalyzer = prevAnalyzer })

	t.Run("genuine hires returns immediately", func(t *testing.T) {
		neteaseSpectrumAnalyzer = func(context.Context, []byte) (neteaseSpectrumReport, error) {
			return neteaseSpectrumReport{Analyzed: true, SampleRate: 96000, Above22kDB: -30, FakeHiRes: false}, nil
		}
		hiRes := append(syntheticFLACAtRate(t, 96000, 24, 96000*5), make([]byte, 4096)...)
		levels := []string{}
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/song/enhance/player/url/v1":
				level := r.URL.Query().Get("level")
				levels = append(levels, level)
				url := ""
				if level == "hires" {
					url = srv.URL + "/hires.flac"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{{"id": 1, "url": url, "type": "flac", "code": 200, "level": level}}})
			case "/hires.flac":
				_, _ = w.Write(hiRes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		app := &App{neteaseBases: map[string]string{"api": srv.URL}}
		body, note, failure := app.fetchNeteaseBestAudio(context.Background(), &neteaseSong{ID: 1, CatalogVerified: true})
		if failure != nil || len(body) != len(hiRes) || !strings.Contains(note, "Hi-Res") {
			t.Fatalf("body=%d note=%q failure=%+v", len(body), note, failure)
		}
		if len(levels) != 1 || levels[0] != "hires" {
			t.Fatalf("genuine Hi-Res must stop at hires, got %v", levels)
		}
	})

	t.Run("fake hires falls back to 44.1 lossless", func(t *testing.T) {
		neteaseSpectrumAnalyzer = func(context.Context, []byte) (neteaseSpectrumReport, error) {
			return neteaseSpectrumReport{Analyzed: true, SampleRate: 96000, FakeHiRes: true, Reason: "Hi-Res 频谱为升频填充"}, nil
		}
		fakeHiRes := append(syntheticFLACAtRate(t, 96000, 24, 96000*5), make([]byte, 4096)...)
		real44 := append(syntheticFLAC(t, false), make([]byte, 4096)...)
		levels := []string{}
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/song/enhance/player/url/v1":
				level := r.URL.Query().Get("level")
				levels = append(levels, level)
				url := ""
				if level == "hires" {
					url = srv.URL + "/fake.flac"
				} else if level == "lossless" {
					url = srv.URL + "/real44.flac"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{{"id": 2, "url": url, "type": "flac", "code": 200, "level": level}}})
			case "/fake.flac":
				_, _ = w.Write(fakeHiRes)
			case "/real44.flac":
				_, _ = w.Write(real44)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		app := &App{neteaseBases: map[string]string{"api": srv.URL}}
		body, note, failure := app.fetchNeteaseBestAudio(context.Background(), &neteaseSong{ID: 2, CatalogVerified: true})
		if failure != nil || len(body) != len(real44) || !strings.Contains(note, "44.1kHz") || !strings.Contains(note, "跳过") {
			t.Fatalf("body=%d note=%q failure=%+v", len(body), note, failure)
		}
		if len(levels) != 2 || levels[0] != "hires" || levels[1] != "lossless" {
			t.Fatalf("fake Hi-Res must fall back to lossless level, got %v", levels)
		}
	})

	t.Run("downgraded hires still probes lossless tier before accepting", func(t *testing.T) {
		downgraded := append(syntheticFLAC(t, false), make([]byte, 4096)...)
		levels := []string{}
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/song/enhance/player/url/v1":
				level := r.URL.Query().Get("level")
				levels = append(levels, level)
				data := []map[string]any{}
				if level == "hires" {
					data = append(data, map[string]any{"id": 3, "url": srv.URL + "/downgraded.flac", "type": "flac", "code": 200, "level": "lossless"})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": data})
			case "/downgraded.flac":
				_, _ = w.Write(downgraded)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		app := &App{neteaseBases: map[string]string{"api": srv.URL}}
		body, note, failure := app.fetchNeteaseBestAudio(context.Background(), &neteaseSong{ID: 3, CatalogVerified: true})
		if failure != nil || len(body) != len(downgraded) || !strings.Contains(note, "44.1kHz") {
			t.Fatalf("body=%d note=%q failure=%+v", len(body), note, failure)
		}
		if len(levels) != 2 || levels[0] != "hires" || levels[1] != "lossless" {
			t.Fatalf("downgraded hires must still query lossless tier, got %v", levels)
		}
	})

	t.Run("lossless unavailable falls to lossy ladder in order", func(t *testing.T) {
		neteaseSpectrumAnalyzer = func(context.Context, []byte) (neteaseSpectrumReport, error) {
			return neteaseSpectrumReport{Analyzed: false}, nil
		}
		mp3 := append([]byte("ID3"), make([]byte, 2048)...)
		type request struct{ path, level string }
		requests := []request{}
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			switch r.URL.Path {
			case "/api/song/enhance/player/url/v1":
				requests = append(requests, request{path: r.URL.Path, level: query.Get("level")})
				data := []map[string]any{}
				if query.Get("level") == "exhigh" {
					data = append(data, map[string]any{"id": 4, "url": srv.URL + "/track.mp3", "type": "mp3", "code": 200, "level": "exhigh", "br": 320000})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": data})
			case "/track.mp3":
				_, _ = w.Write(mp3)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		app := &App{neteaseBases: map[string]string{"api": srv.URL}}
		body, note, failure := app.fetchNeteaseBestAudio(context.Background(), &neteaseSong{ID: 4, CatalogVerified: true})
		if failure != nil || len(body) != len(mp3) || !strings.Contains(note, "仅提供有损音源") {
			t.Fatalf("body=%d note=%q failure=%+v", len(body), note, failure)
		}
		if len(requests) < 3 || requests[0].level != "hires" || requests[1].level != "lossless" {
			t.Fatalf("lossless ladder not tried first: %+v", requests)
		}
		if requests[2].path != "/api/song/enhance/player/url/v1" || requests[2].level != "exhigh" {
			t.Fatalf("lossy ladder must start with exhigh: %+v", requests)
		}
	})
}
