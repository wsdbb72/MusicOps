package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/testutil/gamdlfake"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestReviewRound3_StreamArtistsNoDurationRejectsSuperset(t *testing.T) {
	// 无预期时长：严禁放行超集歌手（如预期“周杰伦”放行“周杰伦 / 无关合作者”）。
	planNoExpected := SearchPlan{
		ExpectedTitle:  "晴天",
		PlaylistTrack:  "晴天",
		ExpectedArtist: "周杰伦",
	}
	superset := streamSong{
		ID:       "s1",
		Source:   "applemusic",
		Name:     "晴天",
		Artist:   "周杰伦 / 无关合作者",
		Album:    "叶惠美",
		Duration: 269,
	}
	if streamArtistsMatchForCard(planNoExpected, superset) {
		t.Fatal("expected superset artist rejected when ExpectedDuration <= 0")
	}
	if _, ok := streamCandidateScore(planNoExpected, superset); ok {
		t.Fatal("streamCandidateScore must reject superset artist without ExpectedDuration")
	}

	// 候选无时长：同样严禁放行超集歌手。
	planWithExpected := SearchPlan{
		ExpectedTitle:    "晴天",
		PlaylistTrack:    "晴天",
		ExpectedArtist:   "周杰伦",
		ExpectedDuration: 269,
	}
	supersetNoDur := superset
	supersetNoDur.Duration = 0
	if streamArtistsMatchForCard(planWithExpected, supersetNoDur) {
		t.Fatal("expected superset artist rejected when song.Duration <= 0")
	}

	// 具备有效时长证据（<=3s）：允许版权目录补全合作歌手。
	if !streamArtistsMatchForCard(planWithExpected, superset) {
		t.Fatal("expected superset artist accepted when valid duration matches within 3s")
	}
	// 时长偏差超出 3 秒：拒绝。
	supersetDrift := superset
	supersetDrift.Duration = 275
	if streamArtistsMatchForCard(planWithExpected, supersetDrift) {
		t.Fatal("expected superset artist rejected when duration drift > 3s")
	}
}

func TestReviewRound3_StreamArtistsSymmetricFeatExtraction(t *testing.T) {
	// 请求侧 PlaylistTrack 含 feat.，候选侧 Artist 写全，即使无预期时长也应严格双射通过。
	planReqFeat := SearchPlan{
		ExpectedTitle:  "依然范特西",
		PlaylistTrack:  "千里之外 (feat. Fei Yu-Ching)",
		ExpectedArtist: "Jay Chou",
	}
	candFull := streamSong{
		ID:     "am-feat-1",
		Source: "applemusic",
		Name:   "千里之外",
		Artist: "周杰伦 / 费玉清",
		Album:  "依然范特西",
	}
	if !streamArtistsMatchForCard(planReqFeat, candFull) {
		t.Fatal("expected request-side feat. artist to match full candidate credit symmetrically")
	}
	if _, ok := streamCandidateScore(planReqFeat, candFull); !ok {
		t.Fatal("expected streamCandidateScore to pass for symmetric request-side feat.")
	}

	// 请求侧 ExpectedTitle（无 PlaylistTrack）含无括号 feat. / [ft. ...] 同样对称提取。
	planTitleFeat := SearchPlan{
		ExpectedTitle:  "Endless Tears feat. 中村舞子",
		ExpectedArtist: "CLIFF EDGE",
	}
	candTitleFull := streamSong{
		ID:     "am-feat-2",
		Source: "applemusic",
		Name:   "Endless Tears",
		Artist: "CLIFF EDGE / 中村舞子",
		Album:  "Best of LOVE",
	}
	if !streamArtistsMatchForCard(planTitleFeat, candTitleFull) {
		t.Fatal("expected unbracketed feat. in ExpectedTitle to participate in artist matching")
	}

	// 候选侧含 feat. 同样对称通过。
	planFull := SearchPlan{
		ExpectedTitle:  "依然范特西",
		PlaylistTrack:  "千里之外",
		ExpectedArtist: "周杰伦 / 费玉清",
	}
	candFeat := streamSong{
		ID:     "am-feat-3",
		Source: "applemusic",
		Name:   "千里之外 (feat. Fei Yu-Ching)",
		Artist: "Jay Chou",
		Album:  "依然范特西",
	}
	if !streamArtistsMatchForCard(planFull, candFeat) {
		t.Fatal("expected candidate-side feat. artist to match full request credit")
	}

	// 请求明确要求 feat. B 时，候选为其他合作者 feat. C 或无时长独唱必须拒绝。
	candWrongFeat := streamSong{
		ID:     "am-feat-wrong",
		Source: "applemusic",
		Name:   "千里之外 (feat. Other Singer)",
		Artist: "Jay Chou",
	}
	if streamArtistsMatchForCard(planReqFeat, candWrongFeat) {
		t.Fatal("expected mismatched feat. collaborator to be rejected")
	}
	candSoloNoDur := streamSong{
		ID:     "am-solo",
		Source: "applemusic",
		Name:   "千里之外",
		Artist: "Jay Chou",
	}
	if streamArtistsMatchForCard(planReqFeat, candSoloNoDur) {
		t.Fatal("expected solo candidate without duration evidence rejected when request names feat. artist")
	}
}

func TestReviewRound3_StreamArtistsReverseSubsetRequiresPrimaryArtist(t *testing.T) {
	plan := SearchPlan{
		ExpectedTitle:    "依然范特西",
		PlaylistTrack:    "千里之外",
		ExpectedArtist:   "周杰伦 / 费玉清",
		ExpectedDuration: 256,
	}
	// 仅命中次要合作者“费玉清”独唱，未命中主歌手“周杰伦”：必须拒绝。
	secondarySolo := streamSong{
		ID:       "solo-secondary",
		Source:   "applemusic",
		Name:     "千里之外",
		Artist:   "费玉清",
		Album:    "千里之外",
		Duration: 256,
	}
	if streamArtistsMatchForCard(plan, secondarySolo) {
		t.Fatal("reverse subset must reject candidate that misses primary artist want[0]")
	}
	// 命中主歌手“Jay Chou”（别名等价于 want[0]=周杰伦）且时长吻合：允许。
	primarySolo := streamSong{
		ID:       "solo-primary",
		Source:   "applemusic",
		Name:     "千里之外",
		Artist:   "Jay Chou",
		Album:    "依然范特西",
		Duration: 256,
	}
	if !streamArtistsMatchForCard(plan, primarySolo) {
		t.Fatal("reverse subset should accept candidate matching primary artist with matching duration")
	}
}

func TestReviewRound3_AppleMusic429StopsFanoutAndClassifiesRateLimited(t *testing.T) {
	if appleMusicITunesHTTPClient == nil {
		t.Fatal("expected shared appleMusicITunesHTTPClient")
	}
	tr, ok := appleMusicITunesHTTPClient.Transport.(*http.Transport)
	if !ok || tr.MaxIdleConns <= 0 || tr.MaxIdleConnsPerHost <= 0 {
		t.Fatalf("expected pooled *http.Transport on appleMusicITunesHTTPClient, got %#v", appleMusicITunesHTTPClient.Transport)
	}

	vaultKey(t)
	application := newApp(t)
	setAppleMusicTestCookieFile(t)
	enableAppleMusicTestSource(t, application)
	t.Setenv("MUSICOPS_GAMDL_BIN", fakeGamdlExecutable(t))

	var calls atomic.Int32
	itunes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
	}))
	defer itunes.Close()
	application.appleMusicBases = map[string]string{"itunes": itunes.URL}

	// 该 plan 会生成 >= 3 个查询变体（中文原名、英文别名、纯曲名等），遇到 429 必须立即中止。
	plan := SearchPlan{
		RootJobID:      "root-am-429",
		Query:          "陈奕迅 孤勇者",
		ExpectedTitle:  "孤勇者",
		PlaylistTrack:  "孤勇者 (《英雄联盟：双城之战》动画剧集中文主题曲)",
		ExpectedArtist: "陈奕迅",
	}
	if q := qobuzSearchQueries(plan); len(q) < 2 {
		t.Fatalf("test precondition failed: expected >=2 queries, got %v", q)
	}

	_, searchErr := application.appleMusicSearchCandidates(context.Background(), plan)
	if !errors.Is(searchErr, errAppleMusicRateLimited) {
		t.Fatalf("expected errAppleMusicRateLimited, got %v", searchErr)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 429 to stop query fanout immediately (calls=1), got %d", got)
	}

	calls.Store(0)
	path, note, class, handled := application.tryGamdlStream(context.Background(), plan)
	if !handled || path != "" {
		t.Fatalf("expected handled failure, got handled=%v path=%q note=%q class=%q", handled, path, note, class)
	}
	if class != downloadpolicy.ClassRateLimited {
		t.Fatalf("expected class=%q, got %q (note=%q)", downloadpolicy.ClassRateLimited, class, note)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected tryGamdlStream 429 to make exactly 1 request, got %d", got)
	}
}

func TestReviewRound3_GamdlUpgradeNotAdmittedClassifiesNoResult(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	setAppleMusicTestCookieFile(t)
	enableAppleMusicTestSource(t, application)

	fixture := filepath.Join(t.TempDir(), "cd16.flac")
	if err := os.WriteFile(fixture, append(syntheticFLACAtRate(t, 44100, 16, 44100*5), make([]byte, 4096)...), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(gamdlfake.ModeEnv, gamdlfake.ModeStage)
	t.Setenv(gamdlfake.FixtureEnv, fixture)
	t.Setenv(gamdlfake.FileEnv, "Artist/Album/01 Track.flac")
	t.Setenv("MUSICOPS_GAMDL_BIN", fakeGamdlExecutable(t))

	itunes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"trackId":77,"trackName":"Test Track","artistName":"Test Artist","collectionName":"Test Album","trackTimeMillis":5000,"trackViewUrl":"https://music.apple.com/cn/album/test/1?i=77"}]}`))
	}))
	defer itunes.Close()
	application.appleMusicBases = map[string]string{"itunes": itunes.URL}

	prevDecoder := streamAudioDecoder
	streamAudioDecoder = func([]byte) error { return nil }
	t.Cleanup(func() { streamAudioDecoder = prevDecoder })

	plan := SearchPlan{
		RootJobID:        "root-gamdl-dsd",
		Scene:            "upgrade",
		Query:            "Test Artist Test Track",
		ExpectedTitle:    "Test Track",
		ExpectedArtist:   "Test Artist",
		ExpectedDuration: 5,
		LibraryTracks:    []localWorkflowTrack{{Path: "/lib/track.dsf", Codec: "dsf"}},
	}
	path, note, class, handled := application.tryGamdlStream(context.Background(), plan)
	if !handled || path != "" {
		t.Fatalf("expected upgrade rejection, got handled=%v path=%q note=%q class=%q", handled, path, note, class)
	}
	if class != downloadpolicy.ClassNoResult {
		t.Fatalf("expected non-transient upgrade rejection class=%q, got %q (note=%q)", downloadpolicy.ClassNoResult, class, note)
	}
}

func makeMP4Box(boxType string, payload []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(8+len(payload)))
	buf.WriteString(boxType)
	buf.Write(payload)
	return buf.Bytes()
}

func makeSyntheticM4AWithALAC(bitDepth uint8, sampleRate uint32) []byte {
	// ALACSpecificConfig (24 bytes): offset 5 = bitDepth, offset 20..23 = sampleRate
	cfg := make([]byte, 24)
	cfg[5] = bitDepth
	binary.BigEndian.PutUint32(cfg[20:24], sampleRate)
	alacSubPayload := append(make([]byte, 4), cfg...) // version/flags + config
	alacSubBox := makeMP4Box("alac", alacSubPayload)

	// AudioSampleEntry body (28 bytes) + alac subbox
	entryBody := make([]byte, 28)
	binary.BigEndian.PutUint16(entryBody[18:20], uint16(bitDepth))
	entryBody = append(entryBody, alacSubBox...)
	alacEntry := makeMP4Box("alac", entryBody)

	stsdPayload := make([]byte, 8)
	binary.BigEndian.PutUint32(stsdPayload[4:8], 1)
	stsdPayload = append(stsdPayload, alacEntry...)

	stbl := makeMP4Box("stbl", makeMP4Box("stsd", stsdPayload))
	minf := makeMP4Box("minf", stbl)
	mdia := makeMP4Box("mdia", minf)
	trak := makeMP4Box("trak", mdia)
	moov := makeMP4Box("moov", trak)
	ftyp := makeMP4Box("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42"))
	return append(ftyp, moov...)
}

func makeSyntheticM4AWithAAC() []byte {
	entryBody := make([]byte, 28)
	mp4aEntry := makeMP4Box("mp4a", entryBody)
	stsdPayload := make([]byte, 8)
	binary.BigEndian.PutUint32(stsdPayload[4:8], 1)
	stsdPayload = append(stsdPayload, mp4aEntry...)
	moov := makeMP4Box("moov", makeMP4Box("trak", makeMP4Box("mdia", makeMP4Box("minf", makeMP4Box("stbl", makeMP4Box("stsd", stsdPayload))))))
	ftyp := makeMP4Box("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42"))
	return append(ftyp, moov...)
}

func TestReviewRound3_LocalWorkflowQualityRankProtectsALACM4A(t *testing.T) {
	dir := t.TempDir()
	alacPath := filepath.Join(dir, "hi-res.m4a")
	if err := os.WriteFile(alacPath, makeSyntheticM4AWithALAC(24, 192000), 0o600); err != nil {
		t.Fatal(err)
	}
	aacPath := filepath.Join(dir, "lossy.m4a")
	if err := os.WriteFile(aacPath, makeSyntheticM4AWithAAC(), 0o600); err != nil {
		t.Fatal(err)
	}

	cd16 := qobuz.FileURLResult{FormatID: qobuz.FormatFLAC16, BitDepth: 16, SamplingRate: 44.1}
	hiRes96 := qobuz.FileURLResult{FormatID: qobuz.FormatFLAC24_96, BitDepth: 24, SamplingRate: 96}
	hiRes192 := qobuz.FileURLResult{FormatID: qobuz.FormatFLAC24_192, BitDepth: 24, SamplingRate: 192}

	// 1. Codec 为空或 "m4a" 时，真实 24/192 ALAC 文件必须被识别为 24/192 Hi-Res 无损，不被 16/44.1 或 24/96/192 FLAC 降级覆盖。
	for _, codec := range []string{"", "m4a", "alac"} {
		track := localWorkflowTrack{Path: alacPath, Codec: codec}
		rank := localWorkflowQualityRank(track)
		if rank.LossySource != 0 || rank.HiRes != 1 || rank.BitDepth != 24 || rank.SampleRate != 192000 {
			t.Fatalf("codec=%q: expected 24/192 Hi-Res ALAC rank, got %+v", codec, rank)
		}
		if qobuzTrackUpgradeAdmits(track, cd16) || qobuzTrackUpgradeAdmits(track, hiRes96) || qobuzTrackUpgradeAdmits(track, hiRes192) {
			t.Fatalf("codec=%q: 24/192 ALAC must not be replaced by 16/44.1 or 24/96/192 FLAC", codec)
		}
	}

	// 2. 无法探测的未知 .m4a 或空 codec：保守不判为有损，防止 16-bit FLAC 降级覆盖。
	for _, track := range []localWorkflowTrack{
		{Path: filepath.Join(dir, "missing.m4a"), Codec: "m4a"},
		{Path: filepath.Join(dir, "missing.m4a"), Codec: ""},
		{Path: "", Codec: ""},
	} {
		rank := localWorkflowQualityRank(track)
		if rank.qualityTier() == qualityTierLossy {
			t.Fatalf("unknown track %+v must not be classified as lossy", track)
		}
		if qobuzTrackUpgradeAdmits(track, cd16) {
			t.Fatalf("unknown track %+v must not be downgraded by 16-bit FLAC", track)
		}
	}

	// 3. 真实 AAC .m4a 探测为有损，允许 16-bit FLAC 升级。
	aacTrack := localWorkflowTrack{Path: aacPath, Codec: "m4a"}
	if rank := localWorkflowQualityRank(aacTrack); rank.qualityTier() != qualityTierLossy {
		t.Fatalf("expected AAC .m4a classified as lossy, got %+v", rank)
	}
	if !qobuzTrackUpgradeAdmits(aacTrack, cd16) {
		t.Fatal("AAC .m4a should be upgradable to 16-bit lossless FLAC")
	}
}

func TestReviewRound3_CancelCleansUpStagedFLACInQobuzAndEngineAndFallback(t *testing.T) {
	prevDecoder := streamAudioDecoder
	streamAudioDecoder = func([]byte) error { return nil }
	t.Cleanup(func() { streamAudioDecoder = prevDecoder })

	// 1. tryQobuzStream：第 1 个候选暂存 16-bit 后，探测第 2 个 Hi-Res 候选前取消 ctx，
	//    绝不能把取消当成功返回，且 incoming/ 中不得残留临时 FLAC。
	t.Run("qobuz_cancel_cleans_bestPath", func(t *testing.T) {
		vaultKey(t)
		a := newApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		cdBytes := append(syntheticFLACAtRate(t, 44100, 16, 44100*5), make([]byte, 4096)...)
		var fileURLCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api.json/0.2/track/search":
				_, _ = w.Write([]byte(`{"tracks":{"items":[
					{"id":101,"title":"Test Song","duration":5,"streamable":true,"maximum_bit_depth":24,"maximum_sampling_rate":96,"hires_streamable":true,"performer":{"name":"Test Artist"},"album":{"title":"Test Album"}},
					{"id":102,"title":"Test Song","duration":5,"streamable":true,"maximum_bit_depth":24,"maximum_sampling_rate":192,"hires_streamable":true,"performer":{"name":"Test Artist"},"album":{"title":"Test Album"}}
				]}}`))
			case "/api.json/0.2/track/getFileUrl":
				n := fileURLCalls.Add(1)
				if n == 1 {
					_, _ = w.Write([]byte(`{"url":"http://` + r.Host + `/audio1.flac","format_id":6,"bit_depth":16,"sampling_rate":44.1}`))
					return
				}
				cancel()
				w.WriteHeader(http.StatusServiceUnavailable)
			case "/audio1.flac":
				w.Header().Set("Content-Type", "audio/flac")
				_, _ = w.Write(cdBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a.qobuzClient = qobuz.NewClient(qobuz.Config{
			WebBaseURL: srv.URL,
			APIBaseURL: srv.URL + "/api.json/0.2",
			HTTPClient: srv.Client(),
			AppID:      "798273057",
			AppSecrets: []string{"test-qobuz-secret-123456"},
			Now:        func() time.Time { return time.Unix(1796400000, 0) },
		})
		rec := postCode(t, a, "/v1/settings/streaming/qobuz", map[string]any{
			"enabled":         true,
			"user_auth_token": "qobuz-valid-token",
			"user_id":         "16136588",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("save qobuz failed: %d %s", rec.Code, rec.Body.String())
		}
		path, _, class, handled := a.tryQobuzStream(ctx, SearchPlan{
			RootJobID: "cancel-qobuz", ExpectedTitle: "Test Song", ExpectedArtist: "Test Artist", ExpectedDuration: 5,
		})
		if !handled || path != "" || class == downloadpolicy.ClassDownload {
			t.Fatalf("cancelled tryQobuzStream must not return success: handled=%v path=%q class=%q", handled, path, class)
		}
		if fileURLCalls.Load() < 2 {
			t.Fatalf("expected second candidate probe to trigger cancel, fileURLCalls=%d", fileURLCalls.Load())
		}
		matches, _ := filepath.Glob(filepath.Join(a.workPath("incoming"), "stream-cancel-qobuz-*.flac"))
		if len(matches) != 0 {
			t.Fatalf("expected staged FLAC cleaned on cancel, found %v", matches)
		}
	})

	// 2. tryConfiguredStreamSong：第 1 个候选暂存后，第 2 个更高音质候选请求时取消 ctx，
	//    绝不能返回成功，且清理暂存文件。
	t.Run("streamengine_cancel_cleans_bestPath", func(t *testing.T) {
		vaultKey(t)
		a := newApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		cdBytes := streamTestFLAC(t, "Test Artist", "Test Song", "Test Album", 5)
		var dlCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/search":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"songs":[
					{"id":"1","source":"tidal","name":"Test Song","artist":"Test Artist","album":"Test Album","duration":5,"quality":"hires","bit_depth":24,"sample_rate":96000},
					{"id":"2","source":"tidal","name":"Test Song","artist":"Test Artist","album":"Test Album","duration":5,"quality":"hires","bit_depth":24,"sample_rate":48000}
				]}`))
			case "/download":
				dlCalls.Add(1)
				if r.URL.Query().Get("id") == "1" {
					w.Header().Set("Content-Type", "audio/flac")
					_, _ = w.Write(cdBytes)
					return
				}
				cancel()
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		t.Setenv("MUSICOPS_ENGINE_URL", srv.URL)

		path, _, class := a.tryConfiguredStream(ctx, "tidal", SearchPlan{
			RootJobID: "cancel-engine", ExpectedTitle: "Test Song", ExpectedArtist: "Test Artist", ExpectedDuration: 5,
		})
		if path != "" || class == downloadpolicy.ClassDownload {
			t.Fatalf("cancelled tryConfiguredStream must not return success: path=%q class=%q", path, class)
		}
		if dlCalls.Load() < 2 {
			t.Fatalf("expected second candidate download to trigger cancel, dlCalls=%d", dlCalls.Load())
		}
		matches, _ := filepath.Glob(filepath.Join(a.workPath("incoming"), "stream-cancel-engine-*.flac"))
		if len(matches) != 0 {
			t.Fatalf("expected staged FLAC cleaned on cancel, found %v", matches)
		}
	})

	// 3. acquireFallback：入口取消时清理 plan.QobuzStagedPath，不遗留临时 FLAC。
	t.Run("acquireFallback_cancel_cleans_staged", func(t *testing.T) {
		vaultKey(t)
		a := newApp(t)
		if err := os.MkdirAll(a.workPath("incoming"), 0o700); err != nil {
			t.Fatal(err)
		}
		staged := filepath.Join(a.workPath("incoming"), "stream-cancel-fb-qobuz.flac")
		if err := os.WriteFile(staged, []byte("fake-flac-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := a.acquireFallback(ctx, nil, taskrepo.Token{}, workflow.Job{RootID: "cancel-fb"}, SearchPlan{
			RootJobID: "cancel-fb", QobuzStagedPath: staged, ExpectedTitle: "Song", ExpectedArtist: "Artist",
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if _, statErr := os.Stat(staged); !os.IsNotExist(statErr) {
			t.Fatalf("expected staged file removed on cancel, statErr=%v", statErr)
		}
	})
}
