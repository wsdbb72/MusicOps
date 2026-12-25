package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
)

func TestLocalWorkflowQualityRankProtectsDSDFromDowngrade(t *testing.T) {
	dsd := localWorkflowTrack{Path: "/music/test.dsf", Codec: "dsf"}
	dsdRank := localWorkflowQualityRank(dsd)
	if dsdRank.qualityTier() != qualityTierHiRes || dsdRank.BitDepth < 32 {
		t.Fatalf("expected DSD to rank above 24-bit PCM, got %+v", dsdRank)
	}
	qobuz24_192 := qobuz.FileURLResult{FormatID: qobuz.FormatFLAC24_192, BitDepth: 24, SamplingRate: 192}
	if qobuzTrackUpgradeAdmits(dsd, qobuz24_192) {
		t.Fatal("Qobuz 24/192 must NOT downgrade/replace local DSD")
	}
}

func TestQobuzAndAppleMusicPriorityTieBreakAndLadder(t *testing.T) {
	q16 := candidateQualityRank{Lossless: 1, BitDepth: 16, SampleRate: 44100}
	q96 := candidateQualityRank{HiRes: 1, Lossless: 1, BitDepth: 24, SampleRate: 96000}
	am96 := candidateQualityRank{HiRes: 1, Lossless: 1, BitDepth: 24, SampleRate: 96000}
	am192 := candidateQualityRank{HiRes: 1, Lossless: 1, BitDepth: 24, SampleRate: 192000}

	// 同音质（24/96 vs 24/96）：AM 不严格高于 Qobuz -> 保留 Qobuz
	if compareCandidateSoundQuality(am96, q96) > 0 {
		t.Fatal("same-resolution AM must not beat Qobuz")
	}
	// AM 严格更高（24/192 > 24/96，24/96 > 16/44.1）：AM 胜出
	if compareCandidateSoundQuality(am192, q96) <= 0 {
		t.Fatal("AM 24/192 must beat Qobuz 24/96")
	}
	if compareCandidateSoundQuality(am96, q16) <= 0 {
		t.Fatal("AM 24/96 must beat Qobuz 16/44.1")
	}
}

func TestQobuzClientRetriesTransient5xxOnDownloadAndAPI(t *testing.T) {
	var apiCalls atomic.Int32
	var dlCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/track/search":
			if apiCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tracks":{"items":[{"id":101,"title":"Test","duration":200,"streamable":true,"performer":{"name":"Artist"},"album":{"title":"Album"}}]}}`))
		case "/audio.flac":
			if dlCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("fLaC\x00\x00\x00\x22payload"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := qobuz.NewClient(qobuz.Config{
		APIBaseURL:         server.URL,
		HTTPClient:         server.Client(),
		DownloadHTTPClient: server.Client(),
		AppID:              "123456789",
		AppSecrets:         []string{"secret"},
	})
	tracks, err := client.SearchTracks(context.Background(), "tok", "Artist Test", 5)
	if err != nil {
		t.Fatalf("SearchTracks after 502 retry failed: %v", err)
	}
	if len(tracks) != 1 || apiCalls.Load() != 2 {
		t.Fatalf("tracks=%d apiCalls=%d, want 1 track and 2 calls", len(tracks), apiCalls.Load())
	}
	data, err := client.DownloadAudio(context.Background(), server.URL+"/audio.flac", 1<<20)
	if err != nil {
		t.Fatalf("DownloadAudio after 503 retry failed: %v", err)
	}
	if string(data[:4]) != "fLaC" || dlCalls.Load() != 2 {
		t.Fatalf("dlCalls=%d, want 2 calls and valid fLaC header", dlCalls.Load())
	}
}

func TestIsTransientGamdlBusyError(t *testing.T) {
	if !isTransientGamdlBusyError(errors.New("gamdl 退出失败：HTTP 503 worker_busy")) {
		t.Fatal("expected worker_busy 503 to be classified transient")
	}
	if !isTransientGamdlBusyError(errors.New("service temporarily unavailable")) {
		t.Fatal("expected temporarily unavailable to be classified transient")
	}
	if isTransientGamdlBusyError(errors.New("HTTP 401 unauthorized")) {
		t.Fatal("auth error must not be classified transient")
	}
}
