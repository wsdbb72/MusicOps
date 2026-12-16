package app

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
)

func syntheticFLACAtRate(t *testing.T, rate uint32, bits int, samples uint64) []byte {
	t.Helper()
	raw := append([]byte(nil), syntheticFLAC(t, false)...)
	packed := uint64(rate)<<44 | uint64(1)<<41 | uint64(bits-1)<<36 | samples
	binary.BigEndian.PutUint64(raw[18:26], packed)
	return raw
}

func TestNeteaseHiResRejectsFakeSpectrumAndFallsBackTo44100(t *testing.T) {
	vaultKey(t)
	app := newApp(t)
	saveNeteaseTestCookie(t, app)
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
				url = srv.URL + "/fake-hires.flac"
			} else if level == "lossless" {
				url = srv.URL + "/real-44.flac"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{{"id": 9, "url": url, "type": "flac", "code": 200, "level": level}}})
		case "/fake-hires.flac":
			_, _ = w.Write(fakeHiRes)
		case "/real-44.flac":
			_, _ = w.Write(real44)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	app.neteaseBases = map[string]string{"api": srv.URL}

	prevAnalyzer := neteaseSpectrumAnalyzer
	neteaseSpectrumAnalyzer = func(context.Context, []byte) (neteaseSpectrumReport, error) {
		return neteaseSpectrumReport{Analyzed: true, SampleRate: 96000, FakeHiRes: true, Reason: "Hi-Res 频谱为升频填充"}, nil
	}
	t.Cleanup(func() { neteaseSpectrumAnalyzer = prevAnalyzer })

	song := &neteaseSong{ID: 9, Name: "Song", Artists: []string{"Artist"}, Album: "Album", CatalogVerified: true}
	path, note, class, handled := app.stageNeteaseSong(context.Background(), SearchPlan{RootJobID: "hi-res-fallback", ExpectedTitle: "Song", ExpectedArtist: "Artist"}, song)
	if !handled || class != downloadpolicy.ClassDownload || path == "" {
		t.Fatalf("handled=%v class=%q note=%q path=%q", handled, class, note, path)
	}
	if !strings.Contains(note, "44.1kHz") || !strings.Contains(note, "跳过") {
		t.Fatalf("fallback note missing: %q", note)
	}
	if len(levels) < 2 || levels[0] != "hires" || levels[1] != "lossless" {
		t.Fatalf("expected hires then lossless requests, got %v", levels)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(body[:4]) != "fLaC" {
		t.Fatal("fallback file is not FLAC")
	}
}

func TestNeteaseGenuineHiResIsKeptWithoutFallingBack(t *testing.T) {
	vaultKey(t)
	app := newApp(t)
	saveNeteaseTestCookie(t, app)
	hiRes := append(syntheticFLACAtRate(t, 96000, 24, 96000*5), make([]byte, 4096)...)
	levels := []string{}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hires.flac":
			_, _ = w.Write(hiRes)
		case "/api/song/enhance/player/url/v1":
			level := r.URL.Query().Get("level")
			levels = append(levels, level)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{{"id": 10, "url": srv.URL + "/hires.flac", "type": "flac", "code": 200, "level": level}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	app.neteaseBases = map[string]string{"api": srv.URL}

	prevAnalyzer := neteaseSpectrumAnalyzer
	neteaseSpectrumAnalyzer = func(context.Context, []byte) (neteaseSpectrumReport, error) {
		return neteaseSpectrumReport{Analyzed: true, SampleRate: 96000, Above22kDB: -35, FakeHiRes: false}, nil
	}
	t.Cleanup(func() { neteaseSpectrumAnalyzer = prevAnalyzer })

	song := &neteaseSong{ID: 10, Name: "HiRes Song", Artists: []string{"Artist"}, Album: "Album", CatalogVerified: true}
	path, note, class, handled := app.stageNeteaseSong(context.Background(), SearchPlan{RootJobID: "hi-res-keep", ExpectedTitle: "HiRes Song", ExpectedArtist: "Artist"}, song)
	if !handled || class != downloadpolicy.ClassDownload || path == "" {
		t.Fatalf("handled=%v class=%q note=%q", handled, class, note)
	}
	if !strings.Contains(note, "Hi-Res") {
		t.Fatalf("expected Hi-Res note, got %q", note)
	}
	if len(levels) != 1 || levels[0] != "hires" {
		t.Fatalf("genuine Hi-Res should not query fallback tiers, got %v", levels)
	}
}

func TestFLACHighBandRelativeDBDetectsBandLimitedAndRealHighFreq(t *testing.T) {
	const rate = 96000
	const seconds = 0.5
	n := int(rate * seconds)
	makePCM := func(freqs ...float64) []byte {
		out := make([]byte, n*2)
		for i := 0; i < n; i++ {
			v := 0.0
			for _, f := range freqs {
				v += 0.25 * math.Sin(2*math.Pi*f*float64(i)/rate)
			}
			binary.LittleEndian.PutUint16(out[i*2:], uint16(int16(v*32767)))
		}
		return out
	}
	fakeDB, err := flacHighBandRelativeDB(makePCM(1000, 10000), rate)
	if err != nil {
		t.Fatal(err)
	}
	if fakeDB > -65 {
		t.Fatalf("band-limited upscale should be below threshold, got %.1f dB", fakeDB)
	}
	realDB, err := flacHighBandRelativeDB(makePCM(1000, 10000, 28000), rate)
	if err != nil {
		t.Fatal(err)
	}
	if realDB <= -65 {
		t.Fatalf("genuine high-frequency content should pass threshold, got %.1f dB", realDB)
	}
}

func TestNeteaseUnverifiedHiResFallsBackToLossless(t *testing.T) {
	vaultKey(t)
	app := newApp(t)
	saveNeteaseTestCookie(t, app)
	hiRes := append(syntheticFLACAtRate(t, 96000, 24, 96000*5), make([]byte, 4096)...)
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
				url = srv.URL + "/hires.flac"
			} else if level == "lossless" {
				url = srv.URL + "/real-44.flac"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{{"id": 11, "url": url, "type": "flac", "code": 200, "level": level}}})
		case "/hires.flac":
			_, _ = w.Write(hiRes)
		case "/real-44.flac":
			_, _ = w.Write(real44)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	app.neteaseBases = map[string]string{"api": srv.URL}
	prevAnalyzer := neteaseSpectrumAnalyzer
	neteaseSpectrumAnalyzer = func(context.Context, []byte) (neteaseSpectrumReport, error) {
		return neteaseSpectrumReport{SampleRate: 96000}, os.ErrDeadlineExceeded
	}
	t.Cleanup(func() { neteaseSpectrumAnalyzer = prevAnalyzer })

	song := &neteaseSong{ID: 11, Name: "Unverified Song", Artists: []string{"Artist"}, Album: "Album", CatalogVerified: true}
	path, note, class, handled := app.stageNeteaseSong(context.Background(), SearchPlan{RootJobID: "hi-res-unverified", ExpectedTitle: "Unverified Song", ExpectedArtist: "Artist"}, song)
	if !handled || class != downloadpolicy.ClassDownload || path == "" {
		t.Fatalf("handled=%v class=%q note=%q path=%q", handled, class, note, path)
	}
	if !strings.Contains(note, "跳过") || !strings.Contains(note, "44.1kHz") {
		t.Fatalf("expected fallback note for unverified hi-res, got %q", note)
	}
	if len(levels) < 2 || levels[0] != "hires" || levels[1] != "lossless" {
		t.Fatalf("expected hires then lossless, got %v", levels)
	}
}

func TestNeteaseHiResDownloadFailureContinuesToLossless(t *testing.T) {
	vaultKey(t)
	app := newApp(t)
	saveNeteaseTestCookie(t, app)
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
				url = srv.URL + "/hires-broken.flac"
			} else if level == "lossless" {
				url = srv.URL + "/real-44.flac"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{{"id": 12, "url": url, "type": "flac", "code": 200, "level": level}}})
		case "/hires-broken.flac":
			http.Error(w, "bad gateway", http.StatusBadGateway)
		case "/real-44.flac":
			_, _ = w.Write(real44)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	app.neteaseBases = map[string]string{"api": srv.URL}

	song := &neteaseSong{ID: 12, Name: "Layer Retry", Artists: []string{"Artist"}, Album: "Album", CatalogVerified: true}
	path, note, class, handled := app.stageNeteaseSong(context.Background(), SearchPlan{RootJobID: "hi-res-layer-retry", ExpectedTitle: "Layer Retry", ExpectedArtist: "Artist"}, song)
	if !handled || class != downloadpolicy.ClassDownload || path == "" {
		t.Fatalf("handled=%v class=%q note=%q path=%q", handled, class, note, path)
	}
	if len(levels) < 2 || levels[0] != "hires" || levels[1] != "lossless" {
		t.Fatalf("expected download failure on hires to continue to lossless, got %v", levels)
	}
}

func TestNeteaseCorruptHiResFallsBackToLossless(t *testing.T) {
	vaultKey(t)
	app := newApp(t)
	saveNeteaseTestCookie(t, app)
	corrupt := append([]byte("fLaC\x00\x00\x00\x00"), make([]byte, 4096)...)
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
				url = srv.URL + "/corrupt.flac"
			} else if level == "lossless" {
				url = srv.URL + "/real-44.flac"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{{"id": 13, "url": url, "type": "flac", "code": 200, "level": level}}})
		case "/corrupt.flac":
			_, _ = w.Write(corrupt)
		case "/real-44.flac":
			_, _ = w.Write(real44)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	app.neteaseBases = map[string]string{"api": srv.URL}
	song := &neteaseSong{ID: 13, Name: "Corrupt HiRes", Artists: []string{"Artist"}, Album: "Album", CatalogVerified: true}
	path, note, class, handled := app.stageNeteaseSong(context.Background(), SearchPlan{RootJobID: "hi-res-corrupt", ExpectedTitle: "Corrupt HiRes", ExpectedArtist: "Artist"}, song)
	if !handled || class != downloadpolicy.ClassDownload || path == "" {
		t.Fatalf("handled=%v class=%q note=%q path=%q", handled, class, note, path)
	}
	if len(levels) < 2 || levels[0] != "hires" || levels[1] != "lossless" {
		t.Fatalf("expected corrupt hires to fall back to lossless, got %v", levels)
	}
}
